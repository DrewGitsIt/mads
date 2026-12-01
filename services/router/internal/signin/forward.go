package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// The callback forward, viewer side (docs/SIGNIN-ANYWHERE-DESIGN.md): a
// remote session's CLI listens on its host's loopback, and its URL sends the
// browser to http://localhost:<port><path> — here. For one sign-in this
// Router listens on that port, takes the browser's one request, and hands
// it to the host's runner through the session-routed callback route.

// Relay makes one request to this Router's own routes, session-routed as
// the UI's are (a remote session's go to its host), as this device's user.
// It answers the status and at most 1 MiB of the body.
type Relay func(ctx context.Context, method, path string, body any) (int, []byte, error)

// ErrPortInUse is a forward whose port something on this device already
// holds: the dialog falls back to pasting the code.
var ErrPortInUse = errors.New("the sign-in's port is in use on this device")

// NoLoopbackError is a forward the sign-in doesn't call for.
type NoLoopbackError struct{ Reason string }

func (e *NoLoopbackError) Error() string { return e.Reason }

// ForwardRequest is POST /sign-in-forwards.
type ForwardRequest struct {
	SessionID string `json:"session_id"`
	SignInID  string `json:"sign_in_id"`
	Port      int    `json:"port"`
	Path      string `json:"path"`
}

// Forward is an open forward.
type Forward struct {
	Port      int       `json:"port"`
	ExpiresAt time.Time `json:"expires_at"`
}

// forwardPortShift moves where a forward listens, off the port it forwards
// for: only a mesh_loopback test build sets it, so two stacks on one machine
// (the e2e suite) don't contend for the one port.
var forwardPortShift int

var (
	sessionIDRe = regexp.MustCompile(`^ses_[A-Za-z0-9]+$`)
	signInIDRe  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	cbPathRe    = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
)

// Forwards are this Router's open forwards.
type Forwards struct {
	relay    Relay
	deadline time.Duration
	mu       sync.Mutex
	open     map[int]*forward // by listening port
}

// NewForwards returns Forwards that reach sign-ins through relay, each open
// for at most deadline (DefaultDeadline when zero).
func NewForwards(relay Relay, deadline time.Duration) *Forwards {
	if deadline <= 0 {
		deadline = DefaultDeadline
	}
	return &Forwards{relay: relay, deadline: deadline, open: map[int]*forward{}}
}

type forward struct {
	req     ForwardRequest
	srv     *http.Server
	lns     []net.Listener
	used    atomic.Bool
	stop    context.CancelFunc
	once    sync.Once
	onClose func()
}

func (f *forward) close() {
	f.once.Do(func() {
		f.stop()
		// Shutdown, not Close: a reply being written is finished first.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = f.srv.Shutdown(ctx)
		cancel()
		_ = f.srv.Close()
		for _, ln := range f.lns {
			_ = ln.Close()
		}
		f.onClose()
	})
}

// Open checks the sign-in names this loopback and is waiting, then listens
// on 127.0.0.1 and ::1 at its port. ErrPortInUse when either is taken.
func (fs *Forwards) Open(ctx context.Context, req ForwardRequest) (Forward, error) {
	if !sessionIDRe.MatchString(req.SessionID) || !signInIDRe.MatchString(req.SignInID) ||
		req.Port < 1 || req.Port > 65535 || len(req.Path) > 256 || !cbPathRe.MatchString(req.Path) {
		return Forward{}, &NoLoopbackError{"not a sign-in's loopback"}
	}
	base := "/sessions/" + req.SessionID + "/auth/sign-in/" + req.SignInID
	status, body, err := fs.relay(ctx, http.MethodGet, base+"?after=0", nil)
	if err != nil {
		return Forward{}, err
	}
	if status != http.StatusOK {
		return Forward{}, &NoLoopbackError{fmt.Sprintf("the sign-in answered %d", status)}
	}
	var v View
	if err := json.Unmarshal(body, &v); err != nil {
		return Forward{}, err
	}
	if v.State != Waiting || !hasLoopback(v.Prompts, req.Port, req.Path) {
		return Forward{}, &NoLoopbackError{"the sign-in isn't waiting on that loopback"}
	}

	port := req.Port + forwardPortShift
	var lns []net.Listener
	for _, addr := range []struct{ network, host string }{{"tcp4", "127.0.0.1"}, {"tcp6", "::1"}} {
		ln, err := net.Listen(addr.network, net.JoinHostPort(addr.host, strconv.Itoa(port)))
		if err != nil {
			if errors.Is(err, syscall.EADDRINUSE) || addr.network == "tcp4" {
				for _, l := range lns {
					_ = l.Close()
				}
				if errors.Is(err, syscall.EADDRINUSE) {
					return Forward{}, ErrPortInUse
				}
				return Forward{}, err
			}
			// No IPv6 loopback on this machine: a browser can't try it either.
			log.Printf("signin: forward: no [::1]:%d (%v); 127.0.0.1 only", port, err)
			continue
		}
		lns = append(lns, ln)
	}

	watchCtx, stop := context.WithTimeout(context.Background(), fs.deadline)
	f := &forward{req: req, lns: lns, stop: stop}
	f.onClose = func() {
		fs.mu.Lock()
		if fs.open[port] == f {
			delete(fs.open, port)
		}
		fs.mu.Unlock()
	}
	f.srv = &http.Server{
		Handler:           fs.handler(f, base, port),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	fs.mu.Lock()
	fs.open[port] = f
	fs.mu.Unlock()
	for _, ln := range lns {
		go func() { _ = f.srv.Serve(ln) }()
	}
	// Closed when the sign-in ends, or at the deadline.
	go func() {
		defer f.close()
		after := v.Version
		for watchCtx.Err() == nil {
			status, body, err := fs.relay(watchCtx, http.MethodGet, base+"?after="+strconv.FormatInt(after, 10), nil)
			if err != nil || status != http.StatusOK {
				return
			}
			var next View
			if json.Unmarshal(body, &next) != nil || next.State.Ended() {
				return
			}
			after = next.Version
		}
	}()
	return Forward{Port: port, ExpiresAt: time.Now().Add(fs.deadline)}, nil
}

func hasLoopback(prompts []provider.Prompt, port int, path string) bool {
	for _, p := range prompts {
		if p.Kind == provider.PromptOpenURL && p.Loopback != nil && p.Loopback.Port == port && p.Loopback.Path == path {
			return true
		}
	}
	return false
}

// handler takes exactly one GET of the forward's path carrying a state and
// a code, or a state and an OAuth error (a denial, which ends the CLI at
// once), from a page on this device's loopback, and answers it with the
// host CLI's answer, made safe to serve from localhost. Anything else is 404
// and changes nothing.
func (fs *Forwards) handler(f *forward, base string, port int) http.Handler {
	hosts := map[string]bool{
		"localhost:" + strconv.Itoa(port): true, "127.0.0.1:" + strconv.Itoa(port): true, "[::1]:" + strconv.Itoa(port): true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != f.req.Path || !hosts[r.Host] ||
			len(r.URL.RawQuery) > MaxCallbackQuery || q.Get("state") == "" || (q.Get("code") == "" && q.Get("error") == "") ||
			!f.used.CompareAndSwap(false, true) {
			http.NotFound(w, r)
			return
		}
		// After this answer is written: closing gracefully lets it finish.
		defer func() { go f.close() }()
		status, body, err := fs.relay(r.Context(), http.MethodPost, base+"/callback", map[string]any{
			"port": f.req.Port, "path": f.req.Path, "query": r.URL.RawQuery,
		})
		var ans CallbackAnswer
		if err == nil && status == http.StatusOK {
			err = json.Unmarshal(body, &ans)
		} else if err == nil {
			err = fmt.Errorf("the host answered %d", status)
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		// Whatever the host's CLI answered is served from this device's
		// localhost: as inert text, never as a page that could script it.
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Content-Security-Policy", "sandbox")
		h.Set("X-Content-Type-Options", "nosniff")
		if err != nil || ans.Status < 100 || ans.Status > 599 {
			log.Printf("signin: forward to %s: %v", f.req.SessionID, err)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "mads couldn't hand this sign-in to the device it runs on. Go back to mads and paste the code instead.\n")
			return
		}
		if ans.Status >= 300 && ans.Status < 400 && ans.Location != "" {
			h.Set("Location", ans.Location)
		}
		w.WriteHeader(ans.Status)
		_, _ = io.WriteString(w, ans.Body)
	})
}

// Close closes every open forward.
func (fs *Forwards) Close() {
	fs.mu.Lock()
	open := make([]*forward, 0, len(fs.open))
	for _, f := range fs.open {
		open = append(open, f)
	}
	fs.mu.Unlock()
	for _, f := range open {
		f.close()
	}
}
