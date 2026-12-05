// Package oneclickupdate is the end-to-end of the one-click update's backend
// (docs/RELEASES-DESIGN.md decisions 27 to 32, "As built (one-click
// mechanism)"): two real builds, a real headless `mads up` in a temp
// MADS_HOME on free ports, a signed test release served over HTTP. It
// follows an update from the check to the switch the way the window would:
//
//	check -> background download (no stage call) -> apply (when idle)
//	  -> [countdown, answered like the window] -> switch -> recorded
//	  -> the old shell's quit -> the event is still in the log, once
//
// and prints the timings. Only the programs are built differently from a
// release: -tags updatetest makes the Update Service also trust the test key.
// Nothing here touches ~/.mads, ~/.config/mads-ui, ports 17373 to 17380, or a
// running mads: every home is t.TempDir(), HOME is redirected, and the
// manifest is served from 127.0.0.1.
package oneclickupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

const (
	oldVersion = "v9.1.0"
	newVersion = "v9.1.1"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file))) // scripts/oneclickupdate/ -> repo root
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// buildDist builds the seven programs stamped version into dir/bin, and a stub
// ui, with -tags updatetest.
func buildDist(t *testing.T, dir, version string) {
	t.Helper()
	pkgs := map[string]string{"mads": "./cmd/mads", "data": "./services/data", "router": "./services/router",
		"session": "./services/session", "pipeline": "./services/pipeline", "mesh": "./services/mesh", "update": "./services/update"}
	var wg sync.WaitGroup
	errs := make(chan string, len(pkgs))
	for name, pkg := range pkgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command("go", "build", "-tags", "updatetest",
				"-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version="+version,
				"-o", filepath.Join(dir, "bin", name), pkg)
			cmd.Dir = repoRoot(t)
			if b, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Sprintf("build %s: %v\n%s", name, err, b)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if err := os.MkdirAll(filepath.Join(dir, "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ui", "index.html"), []byte("<html>ui</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// servicesTarball packs a built dist the way a release's services tarball is.
func servicesTarball(t *testing.T, dist, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, mode int64, b []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(b))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"bin/", "ui/"} {
		if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range installdir.Programs {
		b, err := os.ReadFile(filepath.Join(dist, "bin", p))
		if err != nil {
			t.Fatal(err)
		}
		add("bin/"+p, 0o755, b)
	}
	add("ui/index.html", 0o644, []byte("<html>ui</html>"))
	add("VERSION.json", 0o644, []byte(`{"version":"`+version+`"}`))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// release serves a signed manifest for newVersion (services, and an AppImage
// package when withApp) and returns its URL and the PEM file trusting its key.
func release(t *testing.T, tarball []byte, withApp bool) (manifestURL, keyFile string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(tarball)
	m := update.Manifest{Version: newVersion, PublishedAt: time.Now().UTC(), Notes: "one-click e2e", ShellAPI: 1}
	m.Artifacts = append(m.Artifacts, update.Artifact{
		Kind: update.KindServices, OS: runtime.GOOS, Arch: runtime.GOARCH, Name: "mads-services.tar.gz",
		URL: srv.URL + "/mads-services.tar.gz", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(tarball)),
	})
	mux.HandleFunc("/mads-services.tar.gz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tarball) })
	if withApp {
		name := "mads-app_" + newVersion + "_" + runtime.GOOS + "_" + runtime.GOARCH + update.AppExt(upctl.AppAppImage)
		app := bytes.Repeat([]byte("fake appimage of "+newVersion+"\n"), 1000)
		asum := sha256.Sum256(app)
		m.Artifacts = append(m.Artifacts, update.Artifact{
			Kind: update.KindApp, OS: runtime.GOOS, Arch: runtime.GOARCH, Name: name,
			URL: srv.URL + "/" + name, SHA256: hex.EncodeToString(asum[:]), Size: int64(len(app)),
		})
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(app) })
	}
	body, _ := json.Marshal(m)
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(ed25519.Sign(priv, body)) })
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	keyFile = filepath.Join(t.TempDir(), "test-release-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv.URL + "/manifest.json", keyFile
}

// upProc is a running `mads up`, as the app's child: its stdin is the lifeline.
type upProc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	ready chan struct{}
	done  chan struct{}
	errB  *bytes.Buffer
	mu    sync.Mutex
}

func (p *upProc) log() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.errB.String()
}

type syncBuf struct {
	p *upProc
}

func (s syncBuf) Write(b []byte) (int, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return s.p.errB.Write(b)
}

func startUp(t *testing.T, home string, env []string) *upProc {
	t.Helper()
	cmd := exec.Command(filepath.Join(home, "current", "bin", "mads"), "up", "--exit-on-stdin-close")
	cmd.Env = append(os.Environ(), append([]string{"MADS_HOME=" + home, "HOME=" + home}, env...)...)
	p := &upProc{cmd: cmd, ready: make(chan struct{}), done: make(chan struct{}), errB: &bytes.Buffer{}}
	var err error
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = syncBuf{p}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		var once sync.Once
		buf := make([]byte, 4096)
		var acc string
		for {
			n, err := out.Read(buf)
			acc += string(buf[:n])
			if strings.Contains(acc, "mads up: ready") {
				once.Do(func() { close(p.ready) })
			}
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = p.stdin.Close()
		select {
		case <-p.done:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	return p
}

func (p *upProc) waitReady(t *testing.T) {
	t.Helper()
	select {
	case <-p.ready:
	case <-p.done:
		t.Fatalf("mads up exited before it was ready:\n%s", p.log())
	case <-time.After(90 * time.Second):
		t.Fatalf("mads up not ready in 90s:\n%s", p.log())
	}
}

// quit is the app closing: stdin EOF, as the shell's quit does.
func (p *upProc) quit(t *testing.T) {
	t.Helper()
	_ = p.stdin.Close()
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("mads up did not stop:\n%s", p.log())
	}
}

type api struct {
	t      *testing.T
	router string
	token  string
}

func (a api) do(method, path string, body any) (int, []byte) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://"+a.router+path, rd)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	localauth.SetBearer(req, a.token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

type status struct {
	CurrentVersion string `json:"current_version"`
	Stage          struct {
		Phase   string `json:"phase"`
		Version string `json:"version"`
	} `json:"stage"`
	Supervisor struct {
		Present bool               `json:"present"`
		Switch  *upctl.SwitchState `json:"switch"`
	} `json:"supervisor"`
	App *struct {
		Action        string `json:"action"`
		StagedVersion string `json:"staged_version"`
	} `json:"app"`
}

func (a api) status() status {
	a.t.Helper()
	code, b := a.do(http.MethodGet, "/update/status", nil)
	if code != http.StatusOK {
		a.t.Fatalf("GET /update/status = %d %s", code, b)
	}
	var s status
	if err := json.Unmarshal(b, &s); err != nil {
		a.t.Fatal(err)
	}
	return s
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for !ok() {
		if time.Since(start) > within {
			t.Fatalf("%s: not within %s", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(start)
}

// TestOneClickUpdate runs the flow twice: headless (no shell: no countdown)
// and with a shell attached (the AppImage's package is staged too, and the
// switch counts down until the window answers).
func TestOneClickUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the seven programs twice")
	}
	if runtime.GOOS != "linux" {
		t.Skip("Linux")
	}
	dists := map[string]string{}
	for _, v := range []string{oldVersion, newVersion} {
		dists[v] = t.TempDir()
		buildDist(t, dists[v], v)
	}
	tarball := servicesTarball(t, dists[newVersion], newVersion)

	for _, withShell := range []bool{false, true} {
		name := map[bool]string{false: "headless", true: "with a shell"}[withShell]
		t.Run(name, func(t *testing.T) { oneClick(t, dists, tarball, withShell) })
	}
}

func oneClick(t *testing.T, dists map[string]string, tarball []byte, withShell bool) {
	home := t.TempDir()
	if !strings.HasPrefix(home, os.TempDir()) {
		t.Fatalf("home %s is not under the temp dir", home)
	}
	manifestURL, keyFile := release(t, tarball, withShell)

	st := installdir.New(home)
	res, err := st.Install(dists[oldVersion], installdir.InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Switch(res.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := localauth.LoadOrCreate(home); err != nil {
		t.Fatal(err)
	}
	tok, err := localauth.ClientToken(home)
	if err != nil {
		t.Fatal(err)
	}

	dataAddr, routerAddr, updateAddr := freeAddr(t), freeAddr(t), freeAddr(t)
	env := []string{
		"MADS_DATA_ADDR=" + dataAddr, "MADS_ROUTER_ADDR=" + routerAddr, "MADS_UPDATE_ADDR=" + updateAddr,
		"MADS_APP_LOG_DIR=" + t.TempDir(), "MADS_UPDATE_TEST_KEYS=" + keyFile,
		// The start-up check must not reach GitHub before the test sets the feed URL.
		"HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost",
	}
	if withShell {
		appPath := filepath.Join(t.TempDir(), "mads.AppImage")
		if err := os.WriteFile(appPath, []byte("old app"), 0o755); err != nil {
			t.Fatal(err)
		}
		env = append(env, upctl.AppEnv(&upctl.AppInfo{Kind: upctl.AppAppImage, Version: "9.1.0", ShellAPI: 1, Path: appPath})...)
	}
	p := startUp(t, home, env)
	p.waitReady(t)
	a := api{t: t, router: routerAddr, token: tok}

	// Point the Update Service at the test release (developer flag, as the
	// release test does). The default URL is never reached.
	code, b := a.do(http.MethodGet, "/config", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /config = %d", code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	flags, _ := cfg["feature_flags"].(map[string]any)
	if flags == nil {
		flags = map[string]any{}
	}
	flags["developer"] = true
	cfg["feature_flags"], cfg["update_feed_url"] = flags, manifestURL
	if code, b = a.do(http.MethodPut, "/config", cfg); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %s", code, b)
	}

	// 1. A check; the download follows with no stage call.
	t0 := time.Now()
	if code, b = a.do(http.MethodPost, "/update/check", nil); code != http.StatusOK || !strings.Contains(string(b), `"update_available":true`) {
		t.Fatalf("POST /update/check = %d %s", code, b)
	}
	tCheck := time.Since(t0)
	tDownload := waitFor(t, "background download", 60*time.Second, func() bool {
		s := a.status()
		if s.Stage.Phase != "staged" {
			return false
		}
		return !withShell || (s.App != nil && s.App.StagedVersion == newVersion)
	})
	if _, err := os.Stat(st.Dir(newVersion)); err != nil {
		t.Fatalf("services not staged under versions/: %v", err)
	}
	// Nothing downloaded twice, and still nothing asked for: no requested event yet.
	d := dataclient.New("http://"+dataAddr, "e2e", dataclient.WithToken(tok))
	types := func() []string {
		evs, err := d.Events(context.Background(), 0, "", []string{"update.*"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range evs {
			out = append(out, string(e.Type))
		}
		return out
	}
	if got := types(); strings.Join(got, ",") != string(contracts.UpdateStaged) {
		t.Errorf("events after the download = %v, want [update.staged]", got)
	}

	// 2. Apply: when idle only ("now" is refused).
	if code, _ = a.do(http.MethodPost, "/update/apply", map[string]string{"mode": "now"}); code != http.StatusBadRequest {
		t.Errorf(`apply with "now" = %d, want 400`, code)
	}
	tGo := time.Now()
	if code, b = a.do(http.MethodPost, "/update/apply", map[string]string{"mode": "when_idle"}); code != http.StatusOK {
		t.Fatalf("POST /update/apply = %d %s", code, b)
	}
	// Pick-up: the first moment `mads up` shows it has the request (any switch
	// phase in up.json). It used to be up to 2 s of poll.
	var tPickup time.Duration
	for tPickup == 0 && time.Since(tGo) < 30*time.Second {
		if s, _ := upctl.ReadState(home); s != nil && s.Switch != nil && s.Switch.Phase != "" {
			tPickup = time.Since(tGo)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tPickup == 0 {
		t.Fatal("mads up never picked the request up")
	}
	var tCountdown time.Duration
	if withShell {
		// The window's countdown: shown for 3 s, then answered.
		waitFor(t, "the countdown", 30*time.Second, func() bool {
			s := a.status()
			return s.Supervisor.Switch != nil && s.Supervisor.Switch.Phase == upctl.PhaseCountdown
		})
		sw := a.status().Supervisor.Switch
		if sw == nil || sw.CountdownSeconds != 3 || sw.Deadline.IsZero() {
			t.Fatalf("countdown state = %+v", sw)
		}
		time.Sleep(time.Duration(sw.CountdownSeconds) * time.Second)
		if code, b = a.do(http.MethodPost, "/update/countdown", map[string]string{"action": "proceed"}); code != http.StatusOK {
			t.Fatalf("POST /update/countdown = %d %s", code, b)
		}
		tCountdown = time.Since(tGo)
	}

	// 3. The switch, and the mark a relaunching shell waits for.
	readState := func() *upctl.State { s, _ := upctl.ReadState(home); return s }
	waitFor(t, "the switch to be done", 90*time.Second, func() bool {
		s := readState()
		return s != nil && s.Switch != nil && s.Switch.Phase == upctl.PhaseDone
	})
	tDone := time.Since(tGo)
	waitFor(t, "the outcome to be recorded", 30*time.Second, func() bool {
		s := readState()
		return s != nil && s.Switch != nil && s.Switch.Phase == upctl.PhaseDone && s.Switch.Recorded
	})
	tRecorded := time.Since(tGo)
	if s := a.status(); s.CurrentVersion != newVersion {
		t.Errorf("services run %s, want %s", s.CurrentVersion, newVersion)
	}

	// 4. The shell quits at once, as the relaunch does: up.json is cleared at
	// exit, which is what lost the event when the relaunch followed "done".
	t1 := time.Now()
	p.quit(t)
	if s := readState(); s != nil {
		t.Errorf("up.json left after quit: %+v", s)
	}
	tQuit := time.Since(t1)

	// 5. The relaunched shell's mads up: the event is in the log, once.
	t2 := time.Now()
	p2 := startUp(t, home, env)
	p2.waitReady(t)
	tBack := time.Since(t2)
	want := []string{"update.staged", "update.requested", "update.switched"}
	if got := types(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("events = %v, want %v, each once", got, want)
	}

	r := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
	t.Logf("TIMING (%s): check %s | background download %s after the check | go -> picked up by mads up %s | go -> countdown answered %s | go -> done %s | go -> recorded (safe to relaunch) %s | quit %s | relaunched mads up ready %s",
		map[bool]string{false: "headless", true: "with a shell"}[withShell],
		r(tCheck), r(tDownload), r(tPickup), r(tCountdown), r(tDone), r(tRecorded), r(tQuit), r(tBack))
}
