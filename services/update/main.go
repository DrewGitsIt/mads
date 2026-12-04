// Command update is the Update Service: the self-update flow's check, stage,
// status, apply and cancel (docs/RELEASES-DESIGN.md R4), run as its own
// long-lived process so the Router doesn't link the release-trust code. The
// Router keeps the public /update/* routes and reverse-proxies them here;
// this service listens on loopback behind the install token like Data and
// the Router.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/localguard"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// DefaultAddr is the Update Service's loopback address.
const DefaultAddr = "localhost:17376"

func newHandler(srv *api.Server, door func(mux *http.ServeMux) *localauth.Door) http.Handler {
	mux := srv.Handler(handleHealth)
	// No browser page calls this service (the Router proxies for it).
	guard := localguard.New("update", "", nil)
	return guard.Wrap(door(mux).Wrap(mux))
}

// handleHealth is open to all; the version is for the install token's holder
// (the Router's own rule, which `mads up` reads).
func handleHealth(w http.ResponseWriter, r *http.Request) {
	body := map[string]string{"service": "update", "status": "ok"}
	if localauth.FromContext(r.Context()).Kind == localauth.Install {
		body["version"] = buildinfo.Version()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// routerBusy asks the Router for the busy count: only it knows which
// session and pipeline children are live. Failing to know is an error, never
// "idle" (a switch must not happen under a working agent).
func routerBusy(routerURL string, tokens func() string) func(context.Context) (upctl.Busy, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	return func(ctx context.Context) (upctl.Busy, error) {
		var b upctl.Busy
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(routerURL, "/")+"/update/internal/busy", nil)
		if err != nil {
			return b, err
		}
		localauth.SetBearer(req, tokens())
		resp, err := client.Do(req)
		if err != nil {
			return b, fmt.Errorf("asking the Router what is busy: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return b, fmt.Errorf("the Router's busy count: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		}
		if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
			return b, fmt.Errorf("the Router's busy count: %w", err)
		}
		return b, nil
	}
}

func main() {
	localauth.TakeChildEnv()
	addr := flag.String("addr", DefaultAddr, "listen address (loopback)")
	dataURL := flag.String("data-url", "http://localhost:17374", "Data Service base URL (the Settings update feed URL)")
	routerURL := flag.String("router-url", "http://localhost:17373", "Router base URL (the busy count)")
	madsHome := flag.String("mads-home", localauth.DefaultHome(), "local state root: the install token and versions/ (env MADS_HOME)")
	manifestURL := flag.String("manifest-url", "", "release manifest URL, when Settings has none (default: the stable channel's latest)")
	insecureNoAuth := flag.Bool("insecure-no-auth", false, "serve without the install token; refused unless this is a go test build")
	flag.Parse()

	if host, _, err := net.SplitHostPort(*addr); err != nil || !isLoopback(host) {
		log.Fatalf("update: -addr %s: must be a loopback address", *addr)
	}
	door := func(*http.ServeMux) *localauth.Door { return localauth.Insecure() }
	var tokenFn = func() string { return "" }
	var tokens *localauth.Store
	if *insecureNoAuth {
		if !localauth.InsecureAllowed() {
			log.Fatal("update: -insecure-no-auth is refused: only go test builds may serve without the install token")
		}
	} else {
		var err error
		if tokens, err = localauth.LoadOrCreate(*madsHome); err != nil {
			log.Fatalf("update: install token: %v", err)
		}
		tokenFn = tokens.Token
		door = func(mux *http.ServeMux) *localauth.Door {
			return localauth.NewDoor(localauth.DoorOptions{
				Name:     "update",
				Store:    tokens,
				Classify: func(r *http.Request) string { _, p := mux.Handler(r); return p },
				Exempt:   []string{"GET /health"},
			})
		}
	}
	var dopts []dataclient.Option
	if tokens != nil {
		dopts = append(dopts, dataclient.WithTokenSource(tokens.Token))
	}
	data := dataclient.New(*dataURL, "update", dopts...)

	srv := api.New(api.Options{
		Data:    data,
		Home:    filepath.Clean(*madsHome),
		Version: buildinfo.Version(),
		Busy:    routerBusy(*routerURL, tokenFn),
		Update:  api.UpdateOptions{ManifestURL: *manifestURL},
	})
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("update: listen %s: %v", *addr, err)
	}
	log.Printf("update: version %s, listening on %s", buildinfo.Version(), ln.Addr())
	hs := &http.Server{Handler: newHandler(srv, door)}
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	// The switch's own milestones, written once after the restart.
	go srv.Watch(watchCtx)
	// The check at start and about daily after (decision 15).
	go srv.AutoCheck(watchCtx)
	serveErr := make(chan error, 1)
	go func() { serveErr <- hs.Serve(ln) }()

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("update: serve: %v", err)
		}
	case <-sigs:
	}
	log.Printf("update: shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(ctx)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
