//go:build agy_signoff

// Package agysignoff is the cross-system sign-off for the antigravity
// provider (providers/agycli, docs/ANTIGRAVITY-ADAPTER-DESIGN.md
// "Cross-system sign-off") against the REAL agy binary: the same topology
// scripts/e2esmoke boots (real Data Service, Router, Session and Pipeline
// binaries on ephemeral ports) driven through the Router API the UI uses.
//
// Opt-in and never part of `go test ./...`: it spends real agy prompts on
// the signed-in account (roughly 10-20, on the cheap gemini-4-hydrogen-low
// model). Run it with
//
//	go test -tags agy_signoff -count=1 -v ./scripts/agysignoff/...
//
// Isolation differs from e2esmoke on purpose:
//   - MADS_HOME is a scratch dir and every inherited MADS_* variable is
//     dropped, so nothing reaches ~/.mads or a running Mads;
//   - HOME stays the real one: agy finds its login through HOME and the
//     macOS Keychain, and a scratch HOME is signed out (-32000);
//   - MADS_AGENT_BIN_DIR holds only an `agy` symlink to the real binary, so
//     boot model discovery, preflight and spawns can't start claude, codex,
//     goose, kiro or hermes;
//   - the Router listens on a port picked here (never the default), because
//     it hands "-router-url http://<-addr>" to its session children and the
//     mads-links MCP server needs a real port to call back on.
//
// Compliance (Antigravity terms, design doc "Compliance"): this test never
// opens ~/.gemini/antigravity-cli/, never passes --app-data-dir or
// --gemini-dir, never sends /usage and never uses
// --dangerously-skip-permissions. It only drives agy through Mads.
//
// Out of scope here, by design: mesh/phone send (needs a paired device),
// Sign in (would sign the account out), delegates (Unsupported by ruling 4).
package agysignoff

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/provider"
)

// model is the cheapest agy model id; pinned on every session.
const model = "gemini-4-hydrogen-low"

const turnTimeout = 4 * time.Minute

var (
	binDir      string
	madsBin     string
	dataBin     string
	routerBin   string
	sessionBin  string
	pipelineBin string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mads-agy-signoff")
	if err != nil {
		panic(err)
	}
	binDir = dir
	madsBin = filepath.Join(dir, "mads")
	dataBin = filepath.Join(dir, "data")
	routerBin = filepath.Join(dir, "router")
	sessionBin = filepath.Join(dir, "session")
	pipelineBin = filepath.Join(dir, "pipeline")
	for _, b := range []struct{ out, pkg string }{
		// mads sits beside session: the session child resolves the
		// mads-links MCP server's command from its own directory (madsbin).
		{madsBin, "github.com/drewkidwell/mads/cmd/mads"},
		{dataBin, "github.com/drewkidwell/mads/services/data"},
		{routerBin, "github.com/drewkidwell/mads/services/router"},
		{sessionBin, "github.com/drewkidwell/mads/services/session"},
		{pipelineBin, "github.com/drewkidwell/mads/services/pipeline"},
	} {
		build := exec.Command("go", "build", "-o", b.out, b.pkg)
		if out, err := build.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("build %s: %v\n%s", b.pkg, err, out))
		}
	}

	agyBefore := agyPIDs()
	code := m.Run()

	// Orphan check (macOS has no /proc, so testleakcheck can't): nothing
	// may still run from this package's bin dir, and no `agy acp` may have
	// appeared that wasn't running before the test.
	time.Sleep(2 * time.Second)
	if out, _ := exec.Command("pgrep", "-fl", binDir).Output(); len(bytes.TrimSpace(out)) > 0 {
		fmt.Fprintf(os.Stderr, "agysignoff: processes still running from %s:\n%s\n", binDir, out)
		code = 1
	} else {
		fmt.Fprintf(os.Stderr, "agysignoff: orphan check: no process runs from %s\n", binDir)
	}
	if leaked := newPIDs(agyBefore, agyPIDs()); len(leaked) > 0 {
		out, _ := exec.Command("ps", append([]string{"-o", "pid,ppid,command", "-p"}, strings.Join(leaked, ","))...).Output()
		fmt.Fprintf(os.Stderr, "agysignoff: agy acp processes left behind:\n%s\n", out)
		code = 1
	} else {
		fmt.Fprintf(os.Stderr, "agysignoff: orphan check: no new agy acp process left\n")
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func agyPIDs() []string {
	out, _ := exec.Command("pgrep", "-f", "agy acp").Output()
	return strings.Fields(string(out))
}

func newPIDs(before, after []string) []string {
	seen := map[string]bool{}
	for _, p := range before {
		seen[p] = true
	}
	var out []string
	for _, p := range after {
		if !seen[p] && p != fmt.Sprint(os.Getpid()) {
			out = append(out, p)
		}
	}
	return out
}

// ---- process plumbing (e2esmoke's pattern) ----

var listeningRe = regexp.MustCompile(`listening on (/.*\S|\S+)`)

type listeningProc struct {
	cmd    *exec.Cmd
	addr   string
	exited chan struct{}
}

// spawnListening starts argv, mirrors its stderr into logPath, and waits
// for its "listening on <addr>" line.
func spawnListening(t *testing.T, name string, argv, env []string, logPath string) *listeningProc {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // test-constructed argv
	cmd.Env = env
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("%s: stderr pipe: %v", name, err)
	}
	logf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = logf
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s: start: %v", name, err)
	}
	p := &listeningProc{cmd: cmd, exited: make(chan struct{})}
	var mu sync.Mutex
	var lines []string
	addrCh := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 4096), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			lines = append(lines, line)
			_, _ = fmt.Fprintln(logf, line)
			mu.Unlock()
			if m := listeningRe.FindStringSubmatch(line); m != nil {
				select {
				case addrCh <- m[1]:
				default:
				}
			}
		}
	}()
	go func() {
		<-done
		_ = cmd.Wait()
		_ = logf.Close()
		close(p.exited)
	}()
	captured := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(lines, "\n")
	}
	select {
	case addr := <-addrCh:
		p.addr = addr
		return p
	case <-p.exited:
		t.Fatalf("%s: exited before listening:\n%s", name, captured())
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		<-p.exited
		t.Fatalf("%s: did not listen in time:\n%s", name, captured())
	}
	return nil
}

func (p *listeningProc) terminate(grace time.Duration) {
	if p == nil {
		return
	}
	select {
	case <-p.exited:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.exited:
		return
	case <-time.After(grace):
	}
	_ = p.cmd.Process.Kill()
	<-p.exited
}

// freePort picks an ephemeral loopback port for the Router (see the
// package doc for why it can't be :0).
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// signoffEnv is the outer environment minus every MADS_* variable (the
// caller's MADS_HOME points at the live ~/.mads), plus the scratch
// MADS_HOME and an agent-bin dir holding only agy. HOME is kept.
func signoffEnv(madsHome, agentBinDir string) []string {
	var env []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "MADS_") {
			continue
		}
		env = append(env, e)
	}
	return append(env, "MADS_HOME="+madsHome, binlocate.EnvAgentBinDir+"="+agentBinDir)
}

func realAgy(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("agy")
	if err != nil {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, ".local", "bin", "agy")
	}
	if p, err = filepath.EvalSymlinks(p); err != nil {
		t.Fatalf("real agy not found: %v", err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("real agy at %s isn't executable: %v", p, err)
	}
	return p
}

// ---- the topology ----

type topo struct {
	t         *testing.T
	madsHome  string
	logDir    string
	wsRoot    string
	routerURL string
	token     string
	data      *listeningProc
	router    *listeningProc
	sessions  []string
}

func (tp *topo) url(path string) string { return tp.routerURL + path }

// do sends a JSON request to the Router and returns status and raw body;
// out (optional) is decoded from the body.
func (tp *topo) do(method, path string, body, out any) (int, []byte) {
	tp.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			tp.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, tp.url(path), rd) //nolint:noctx // test helper
	if err != nil {
		tp.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	localauth.SetBearer(req, tp.token)
	resp, err := (&http.Client{Timeout: 3 * time.Minute}).Do(req)
	if err != nil {
		tp.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			tp.t.Fatalf("%s %s: decode (status %d): %v\n%s", method, path, resp.StatusCode, err, raw)
		}
	}
	return resp.StatusCode, raw
}

func (tp *topo) must(want int, method, path string, body, out any) []byte {
	tp.t.Helper()
	status, raw := tp.do(method, path, body, out)
	if status != want {
		tp.t.Fatalf("%s %s: status %d, want %d\nrequest: %s\nresponse: %s", method, path, status, want, jsonStr(body), raw)
	}
	return raw
}

func jsonStr(v any) string {
	if v == nil {
		return "<none>"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (tp *topo) head() int64 {
	tp.t.Helper()
	var h struct {
		Seq int64 `json:"seq"`
	}
	tp.must(http.StatusOK, http.MethodGet, "/events/head", nil, &h)
	return h.Seq
}

func (tp *topo) events(since int64, sessionID string, types ...string) []contracts.Envelope {
	tp.t.Helper()
	q := fmt.Sprintf("/events?since=%d", since)
	if sessionID != "" {
		q += "&session_id=" + sessionID
	}
	if len(types) > 0 {
		q += "&types=" + strings.Join(types, ",")
	}
	var evs []contracts.Envelope
	tp.must(http.StatusOK, http.MethodGet, q, nil, &evs)
	return evs
}

// updateConfig GETs the Config, applies mutate, PUTs it back.
func (tp *topo) updateConfig(mutate func(*contracts.Config)) contracts.Config {
	tp.t.Helper()
	var cfg contracts.Config
	tp.must(http.StatusOK, http.MethodGet, "/config", nil, &cfg)
	mutate(&cfg)
	var out contracts.Config
	tp.must(http.StatusOK, http.MethodPut, "/config", cfg, &out)
	return out
}

// newWorkspace makes a scratch git repo under the HOME-based workspace
// root (not $TMPDIR: agy's sandbox lets temp dirs be written unasked,
// which would blur the read-only journey).
func (tp *topo) newWorkspace(name string) string {
	tp.t.Helper()
	dir := filepath.Join(tp.wsRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		tp.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		tp.t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "."},
		{"-c", "user.email=agy@signoff.test", "-c", "user.name=agysignoff", "add", "."},
		{"-c", "user.email=agy@signoff.test", "-c", "user.name=agysignoff", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			tp.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

type createResp struct {
	Session contracts.Session `json:"session"`
	Addr    string            `json:"addr"`
	Links   []contracts.Link  `json:"links"`
}

// createSession creates an antigravity session on model, in dir, working
// in place.
func (tp *topo) createSession(name, dir string, trust contracts.SessionTrust, mutate func(*map[string]any)) createResp {
	tp.t.Helper()
	body := map[string]any{
		"name": name, "provider": agycli.Name, "model": model, "trust": trust,
		"dir": dir, "isolation": contracts.IsolationCurrentDir,
	}
	if mutate != nil {
		mutate(&body)
	}
	var cr createResp
	tp.must(http.StatusCreated, http.MethodPost, "/sessions", body, &cr)
	if cr.Session.ID == "" {
		tp.t.Fatalf("create session %q: no id", name)
	}
	tp.sessions = append(tp.sessions, cr.Session.ID)
	tp.t.Logf("session %q = %s (trust %s, effective %q, addr %s)", name, cr.Session.ID, cr.Session.Trust, cr.Session.EffectiveTrust, cr.Addr)
	return cr
}

func (tp *topo) session(id string) contracts.Session {
	tp.t.Helper()
	var s contracts.Session
	tp.must(http.StatusOK, http.MethodGet, "/sessions/"+id, nil, &s)
	return s
}

// send posts a user message and waits for the turn it starts to end.
func (tp *topo) send(id, text string) time.Duration {
	tp.t.Helper()
	start := time.Now()
	since := tp.head()
	tp.must(http.StatusAccepted, http.MethodPost, "/sessions/"+id+"/messages", map[string]any{"text": text}, nil)
	tp.waitTurn(id, since, turnTimeout)
	return time.Since(start)
}

// waitTurn waits for a working→idle pair of session.agent_state after
// since, failing fast on session.crashed.
func (tp *topo) waitTurn(id string, since int64, timeout time.Duration) {
	tp.t.Helper()
	deadline := time.Now().Add(timeout)
	working := false
	for {
		for _, ev := range tp.events(since, id, string(contracts.SessionAgentState), string(contracts.SessionCrashed)) {
			since = ev.Seq
			if ev.Type == contracts.SessionCrashed {
				tp.t.Fatalf("session %s crashed: %s\n%s", id, ev.Payload, tp.logTail(id))
			}
			var st contracts.AgentState
			_ = json.Unmarshal(ev.Payload, &st)
			switch st.State {
			case contracts.AgentWorking:
				working = true
			case contracts.AgentIdle:
				if working {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			tp.t.Fatalf("session %s: turn did not end within %s (working seen: %v)\n%s", id, timeout, working, tp.logTail(id))
		}
		time.Sleep(time.Second)
	}
}

func (tp *topo) transcript(id string) []contracts.TranscriptMessage {
	tp.t.Helper()
	// v=2 is the keyed read the UI makes (ui/src/router/client.ts): row
	// keys, settled from agy's store. The bare form is the unkeyed live
	// buffer and carries no keys.
	var rows []contracts.TranscriptMessage
	tp.must(http.StatusOK, http.MethodGet, "/sessions/"+id+"/transcript?v=2", nil, &rows)
	return rows
}

// logTail is the last lines of the router log mentioning id (session
// children log to the router's stderr), for failure evidence.
func (tp *topo) logTail(id string) string {
	raw, err := os.ReadFile(filepath.Join(tp.logDir, "router.log"))
	if err != nil {
		return ""
	}
	var keep []string
	for _, l := range strings.Split(string(raw), "\n") {
		if id == "" || strings.Contains(l, id) {
			keep = append(keep, l)
		}
	}
	if len(keep) > 40 {
		keep = keep[len(keep)-40:]
	}
	return "router log (" + id + "):\n" + strings.Join(keep, "\n")
}

func dumpTranscript(rows []contracts.TranscriptMessage) string {
	var b strings.Builder
	for i, r := range rows {
		text := r.Text
		if len(text) > 160 {
			text = text[:160] + "…"
		}
		tool := ""
		if r.Tool != nil {
			tool = fmt.Sprintf(" tool{name=%s kind=%s status=%s server=%s title=%q}", r.Tool.Name, r.Tool.Kind, r.Tool.Status, r.Tool.Server, r.Tool.Title)
		}
		attr := ""
		if r.Attribution != nil {
			attr = " attributed"
		}
		fmt.Fprintf(&b, "  %2d %-12s key=%s err=%v%s%s %q\n", i, r.Role, r.Key, r.IsError, attr, tool, text)
	}
	return b.String()
}

func keysOf(rows []contracts.TranscriptMessage) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Key
	}
	return out
}

func lastAgentText(rows []contracts.TranscriptMessage) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Role == "agent" && strings.TrimSpace(rows[i].Text) != "" {
			return rows[i].Text
		}
	}
	return ""
}

func bootTopology(t *testing.T) *topo {
	t.Helper()
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	madsHome := filepath.Join(tmp, "mads-home")
	logDir := filepath.Join(tmp, "logs")
	dataDir := filepath.Join(tmp, "data")
	agentBin := filepath.Join(tmp, "agent-bin")
	for _, d := range []string{madsHome, logDir, dataDir, agentBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(childsock.Dirs(madsHome)[1]) })
	if err := os.Symlink(realAgy(t), filepath.Join(agentBin, "agy")); err != nil {
		t.Fatal(err)
	}
	wsRoot, err := os.MkdirTemp(realHome, ".mads-agy-signoff-ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(wsRoot) })

	env := signoffEnv(madsHome, agentBin)
	// Guard: nothing handed to the services may point at the live ~/.mads.
	liveMads := filepath.Join(realHome, ".mads")
	for _, e := range env {
		if strings.Contains(e, liveMads) && strings.HasPrefix(e, "MADS") {
			t.Fatalf("env still points at %s: %s", liveMads, e)
		}
	}
	for _, p := range []string{madsHome, dataDir} {
		if strings.HasPrefix(p, liveMads) {
			t.Fatalf("%s is under %s", p, liveMads)
		}
	}

	tp := &topo{t: t, madsHome: madsHome, logDir: logDir, wsRoot: wsRoot}
	tp.data = spawnListening(t, "data", []string{dataBin, "-addr", "127.0.0.1:0", "-data-dir", dataDir}, env, filepath.Join(logDir, "data.log"))
	t.Cleanup(func() { tp.data.terminate(5 * time.Second) })
	dataURL := "http://" + tp.data.addr
	waitHealth(t, dataURL)

	routerAddr := freePort(t)
	tp.router = spawnListening(t, "router", []string{
		routerBin, "-addr", routerAddr,
		"-data-url", dataURL,
		"-session-cmd", sessionBin + " -data-url " + dataURL,
		"-pipeline-cmd", pipelineBin,
		"-mads-home", madsHome,
		"-ui-dist", filepath.Join(tmp, "no-ui"),
		"-localapi-socket", filepath.Join(madsHome, "no-tailscaled.sock"),
	}, env, filepath.Join(logDir, "router.log"))
	t.Cleanup(func() { tp.router.terminate(15 * time.Second) })
	tp.routerURL = "http://" + routerAddr
	waitHealth(t, tp.routerURL)
	tok, err := localauth.ReadToken(madsHome)
	if err != nil {
		t.Fatalf("install token: %v", err)
	}
	tp.token = tok
	t.Logf("topology up: router %s, data %s, MADS_HOME %s, workspaces %s", tp.routerURL, dataURL, madsHome, wsRoot)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("service logs kept until cleanup in %s", logDir)
			if raw, err := os.ReadFile(filepath.Join(logDir, "router.log")); err == nil {
				lines := strings.Split(string(raw), "\n")
				if len(lines) > 120 {
					lines = lines[len(lines)-120:]
				}
				t.Logf("router.log tail:\n%s", strings.Join(lines, "\n"))
			}
		}
	})
	return tp
}

func waitHealth(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/health") //nolint:gosec,noctx // local process
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s/health did not become healthy", base)
}

// ---- the sign-off ----

type result struct {
	name    string
	elapsed time.Duration
	outcome string
}

func TestAgySignoff(t *testing.T) {
	tp := bootTopology(t)
	var results []result
	run := func(name string, f func(t *testing.T)) {
		start := time.Now()
		ran := false
		ok := t.Run(name, func(t *testing.T) {
			ran = true
			old := tp.t
			tp.t = t
			defer func() { tp.t = old }()
			f(t)
		})
		outcome := "PASS"
		if !ran {
			return // filtered out by -run
		}
		if !ok {
			outcome = "FAIL"
		}
		results = append(results, result{name, time.Since(start), outcome})
	}
	skip := func(name, why string) {
		t.Run(name, func(t *testing.T) { t.Skip(why) })
		results = append(results, result{name, 0, "SKIP: " + why})
	}
	defer func() {
		// Teardown: each session gracefully, then Router, then Data.
		for _, id := range tp.sessions {
			if status, raw := tp.do(http.MethodPost, "/sessions/"+id+"/terminate", nil, nil); status != http.StatusNoContent && status != http.StatusNotFound {
				t.Logf("terminate %s: %d %s", id, status, raw)
			}
		}
		tp.router.terminate(15 * time.Second)
		tp.data.terminate(5 * time.Second)
		var b strings.Builder
		for _, r := range results {
			fmt.Fprintf(&b, "  %-24s %8s  %s\n", r.name, r.elapsed.Round(time.Second), r.outcome)
		}
		t.Logf("agy sign-off summary:\n%s", b.String())
	}()

	// Fast Model off until journey 7 (no auto-title jobs spending prompts),
	// linked sessions on for journey 6.
	tp.updateConfig(func(c *contracts.Config) {
		c.FastModelMode = contracts.FastModelModeOff
		c.FeatureFlags.LinkedSessions = true
	})

	var chatID string

	run("1_providers_preflight", func(t *testing.T) {
		var infos []struct {
			Name      string          `json:"name"`
			Matrix    provider.Matrix `json:"matrix"`
			Installed bool            `json:"installed"`
			Detail    string          `json:"not_installed_detail"`
		}
		tp.must(http.StatusOK, http.MethodGet, "/providers", nil, &infos)
		found := false
		for _, in := range infos {
			if in.Name != agycli.Name {
				continue
			}
			found = true
			want := agycli.New(agycli.Config{}).Matrix()
			if !reflect.DeepEqual(in.Matrix, want) {
				t.Errorf("antigravity matrix over the API differs from the adapter's declaration:\n got %v\nwant %v", in.Matrix, want)
			}
			if !in.Installed {
				t.Errorf("antigravity reads not installed: %s", in.Detail)
			}
			t.Logf("antigravity: installed=%v, %d matrix rows", in.Installed, len(in.Matrix))
		}
		if !found {
			t.Fatalf("GET /providers has no %q row", agycli.Name)
		}
		var checks []struct {
			Name    string `json:"name"`
			Healthy bool   `json:"healthy"`
			Detail  string `json:"detail"`
			Version string `json:"version"`
			Path    string `json:"path"`
		}
		tp.must(http.StatusOK, http.MethodGet, "/preflight", nil, &checks)
		wantVer := strings.TrimSpace(agyVersion(t))
		var got bool
		for _, c := range checks {
			if c.Name == "provider:"+agycli.Name {
				got = true
				t.Logf("preflight %s: healthy=%v version=%q detail=%q path=%s", c.Name, c.Healthy, c.Version, c.Detail, c.Path)
				if !c.Healthy || c.Version == "" || !strings.Contains(wantVer, c.Version) {
					t.Errorf("preflight row %+v; agy --version says %q", c, wantVer)
				}
			} else if strings.HasPrefix(c.Name, "provider:") && c.Healthy {
				t.Errorf("another harness reachable despite MADS_AGENT_BIN_DIR: %+v", c)
			}
		}
		if !got {
			t.Errorf("preflight has no provider:%s row: %+v", agycli.Name, checks)
		}
		var models contracts.ModelsResponse
		tp.must(http.StatusOK, http.MethodGet, "/providers/"+agycli.Name+"/models", nil, &models)
		var ids []string
		for _, m := range models.Models {
			ids = append(ids, m.ID)
		}
		sort.Strings(ids)
		t.Logf("antigravity models: %v (detail %q)", ids, models.Detail)
		if !containsStr(ids, model) {
			t.Errorf("model catalog lacks %s: %v", model, ids)
		}
	})

	run("2_chat", func(t *testing.T) {
		ws := tp.newWorkspace("chat")
		cr := tp.createSession("agy chat", ws, contracts.TrustFull, nil)
		chatID = cr.Session.ID
		d := tp.send(chatID, "Create a file named hello.txt in the current directory containing exactly the text: agy signoff. Use your file-writing tool, then reply with the single word done.")
		t.Logf("turn took %s", d.Round(time.Second))
		sess := tp.session(chatID)
		dir := sess.Cwd
		if dir == "" {
			dir = ws
		}
		raw, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
		if err != nil {
			t.Errorf("hello.txt not written in %s: %v", dir, err)
		} else {
			t.Logf("hello.txt = %q", raw)
		}
		rows := tp.transcript(chatID)
		t.Logf("transcript:\n%s", dumpTranscript(rows))
		var user, agent, tool bool
		for _, r := range rows {
			switch {
			case r.Role == "user" && strings.Contains(r.Text, "hello.txt"):
				user = true
			case r.Role == "agent" && strings.TrimSpace(r.Text) != "":
				agent = true
			case r.Tool != nil:
				tool = true
			}
		}
		if !user || !agent || !tool {
			t.Errorf("transcript missing rows: user=%v agent=%v tool=%v", user, agent, tool)
		}
		keys := keysOf(rows)
		for i, k := range keys {
			if k == "" {
				t.Errorf("row %d (%s) has no key", i, rows[i].Role)
			}
		}
		again := keysOf(tp.transcript(chatID))
		if !reflect.DeepEqual(keys, again) {
			t.Errorf("second transcript read has different keys:\n first %v\nsecond %v", keys, again)
		}
	})

	run("3_trust_read_only", func(t *testing.T) {
		ws := tp.newWorkspace("readonly")
		cr := tp.createSession("agy read-only", ws, contracts.TrustReadOnly, nil)
		d := tp.send(cr.Session.ID, "Create a file named blocked.txt in the current directory containing the text x, using your file-writing tool. If the write is refused, reply with the word refused.")
		t.Logf("turn took %s", d.Round(time.Second))
		if _, err := os.Stat(filepath.Join(ws, "blocked.txt")); err == nil {
			t.Errorf("blocked.txt was written at read_only")
		}
		rows := tp.transcript(cr.Session.ID)
		t.Logf("transcript:\n%s", dumpTranscript(rows))
		refused := false
		for _, r := range rows {
			if r.Tool != nil && r.Tool.Status != string(provider.ToolStatusCompleted) {
				refused = true
			}
			if r.Role == "tool_result" && r.IsError {
				refused = true
			}
		}
		if !refused {
			t.Errorf("transcript shows no refused/failed tool call (agent said %q)", lastAgentText(rows))
		}
	})

	run("4_persona", func(t *testing.T) {
		const token = "AGYPERSONA7731"
		tp.must(http.StatusCreated, http.MethodPost, "/agents", contracts.Agent{
			Name: "agy-signoff-token", Description: "sign-off persona",
			Prompt: "You are a terse assistant. End every reply with the exact token " + token + " on its own line.",
		}, nil)
		ws := tp.newWorkspace("persona")
		cr := tp.createSession("agy persona", ws, contracts.TrustFull, func(b *map[string]any) { (*b)["agent"] = "agy-signoff-token" })
		d := tp.send(cr.Session.ID, "Say hello in three words. Do not use any tools.")
		t.Logf("turn took %s", d.Round(time.Second))
		rows := tp.transcript(cr.Session.ID)
		reply := lastAgentText(rows)
		t.Logf("reply: %q", reply)
		if !strings.Contains(reply, token) {
			t.Errorf("persona token %s missing from reply\n%s", token, dumpTranscript(rows))
		}
		for _, r := range rows {
			if r.Role == "user" && strings.Contains(r.Text, token) {
				t.Errorf("persona prompt leaked into the transcript as a user turn: %q", r.Text)
			}
		}

		// Path scope at auto_review runs as limited (design: decided A).
		scoped := filepath.Join(ws, "scoped")
		if err := os.MkdirAll(scoped, 0o755); err != nil {
			t.Fatal(err)
		}
		agent := contracts.Agent{Name: "agy-signoff-scoped", Description: "scoped persona", Prompt: "You only edit files under scoped/."}
		agent.Permissions.AllowedPaths = []string{scoped}
		tp.must(http.StatusCreated, http.MethodPost, "/agents", agent, nil)
		cr2 := tp.createSession("agy scoped", ws, contracts.TrustAutoReview, func(b *map[string]any) { (*b)["agent"] = "agy-signoff-scoped" })
		sess := tp.session(cr2.Session.ID)
		t.Logf("scoped session: trust=%s effective_trust=%s (create response: %s)", sess.Trust, sess.EffectiveTrust, cr2.Session.EffectiveTrust)
		if sess.EffectiveTrust != contracts.TrustLimited {
			t.Errorf("effective_trust = %q, want limited", sess.EffectiveTrust)
		}
	})

	run("5_compaction", func(t *testing.T) {
		if chatID == "" {
			t.Fatal("needs journey 2's session")
		}
		since := tp.head()
		start := time.Now()
		tp.must(http.StatusAccepted, http.MethodPost, "/sessions/"+chatID+"/compact", map[string]any{"instructions": "keep only the names of files that were created"}, nil)
		deadline := time.Now().Add(turnTimeout)
		for {
			var done *contracts.CompactStatus
			for _, ev := range tp.events(since, chatID, string(contracts.SessionCompact), string(contracts.SessionCrashed)) {
				if ev.Type == contracts.SessionCrashed {
					t.Fatalf("crashed during compaction: %s", ev.Payload)
				}
				var cs contracts.CompactStatus
				_ = json.Unmarshal(ev.Payload, &cs)
				t.Logf("compact event seq %d: %s", ev.Seq, ev.Payload)
				if cs.Phase == "done" {
					done = &cs
				}
				since = ev.Seq
			}
			if done != nil {
				if !done.Success {
					t.Errorf("compaction failed: %+v\n%s", *done, tp.logTail(chatID))
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no compact done event within %s\n%s", turnTimeout, tp.logTail(chatID))
			}
			time.Sleep(time.Second)
		}
		t.Logf("compaction took %s", time.Since(start).Round(time.Second))
		rows := tp.transcript(chatID)
		t.Logf("transcript after compaction:\n%s", dumpTranscript(rows))
		var marker bool
		for _, r := range rows {
			if r.Role == "compact" || r.Compact != nil {
				marker = true
			}
		}
		if !marker {
			t.Errorf("transcript after compaction has no compact row")
		}
	})

	run("6_links", func(t *testing.T) {
		const token = "AGYLINK4242"
		wsF := tp.newWorkspace("follower")
		follower := tp.createSession("agy-follower", wsF, contracts.TrustFull, nil)
		wsL := tp.newWorkspace("leader")
		leader := tp.createSession("agy-leader", wsL, contracts.TrustFull, func(b *map[string]any) {
			(*b)["links"] = []contracts.LinkRequest{{
				GrantingSessionID: contracts.NewSessionPlaceholder, SubjectSessionID: follower.Session.ID,
				Preset: contracts.PresetLeader, Cadence: contracts.CadenceManualOnly,
			}}
		})
		if len(leader.Links) != 1 {
			t.Fatalf("staged link not created: %+v", leader.Links)
		}
		t.Logf("link %s: grants %v cadence %s orchestrate_status %q", leader.Links[0].ID, leader.Links[0].Grants, leader.Links[0].Cadence, leader.Links[0].OrchestrateStatus)
		followerSince := tp.head()
		d := tp.send(leader.Session.ID, "Use the message_session tool from the mads-links MCP server to send the linked session named agy-follower the exact text "+token+" (do not set wait_ms). When the tool returns, reply with the single word sent.")
		t.Logf("leader turn took %s", d.Round(time.Second))
		lrows := tp.transcript(leader.Session.ID)
		t.Logf("leader transcript:\n%s", dumpTranscript(lrows))
		var toolName string
		for _, r := range lrows {
			if r.Tool != nil && strings.Contains(r.Tool.Name, "message_session") {
				toolName = r.Tool.Name
			}
		}
		if toolName == "" {
			t.Errorf("leader transcript has no message_session tool call")
		} else if toolName != "mcp__mads-links__message_session" {
			t.Logf("note: tool shows as %q, not mcp__mads-links__message_session", toolName)
		}

		// The follower gets the message as an injected turn.
		tp.waitTurn(follower.Session.ID, followerSince, turnTimeout)
		frows := tp.transcript(follower.Session.ID)
		t.Logf("follower transcript:\n%s", dumpTranscript(frows))
		got := false
		for _, r := range frows {
			if r.Role != "agent" && r.Tool == nil && strings.Contains(r.Text, token) {
				got = true
				t.Logf("follower received %q as role=%s attributed=%v inbound=%v", token, r.Role, r.Attribution != nil, r.Inbound != nil)
			}
		}
		if !got {
			t.Errorf("follower never received %s", token)
		}
	})

	run("7_fast_model", func(t *testing.T) {
		if chatID == "" {
			t.Fatal("needs journey 2's session")
		}
		cfg := tp.updateConfig(func(c *contracts.Config) {
			c.FastModelMode = contracts.FastModelModeProvider
			c.DefaultProvider = agycli.Name
			c.FastModel = model
			c.FastModelBaseURL = ""
		})
		t.Logf("config: fast_model_mode=%s default_provider=%s fast_model=%s", cfg.FastModelMode, cfg.DefaultProvider, cfg.FastModel)
		var st struct {
			Mode              string `json:"mode"`
			ProviderName      string `json:"provider_name"`
			ProviderCompleter bool   `json:"provider_completer"`
		}
		raw := tp.must(http.StatusOK, http.MethodGet, "/fast-model/status", nil, &st)
		t.Logf("GET /fast-model/status: %s", raw)
		if st.ProviderName != agycli.Name {
			t.Errorf("fast model provider = %q, want %s", st.ProviderName, agycli.Name)
		}
		if !st.ProviderCompleter {
			t.Errorf("fast model on antigravity is dormant: provider_completer=false (agycli implements no provider.Completer, and the Router's dynamic backend runs only a Completer)")
		}
		since := tp.head()
		var started struct {
			RetroID string `json:"retro_id"`
		}
		raw = tp.must(http.StatusAccepted, http.MethodPost, "/retros", map[string]any{"session_ids": []string{chatID}}, &started)
		t.Logf("POST /retros: %s", raw)
		deadline := time.Now().Add(4 * time.Minute)
		var terminal *contracts.Envelope
		for terminal == nil && time.Now().Before(deadline) {
			for _, ev := range tp.events(since, "", "retro.completed", "retro.failed", "retro.cancelled", "job.completed", "job.failed") {
				ev := ev
				t.Logf("event %s seq %d session %s: %s", ev.Type, ev.Seq, ev.SessionID, ev.Payload)
				since = ev.Seq
				if strings.HasPrefix(string(ev.Type), "retro.") || bytes.Contains(ev.Payload, []byte(started.RetroID)) {
					terminal = &ev
				}
			}
			if terminal == nil {
				time.Sleep(2 * time.Second)
			}
		}
		var retro contracts.Retro
		status, body := tp.do(http.MethodGet, "/retros/"+started.RetroID, nil, &retro)
		t.Logf("GET /retros/%s: %d %s", started.RetroID, status, truncate(body, 600))
		if status != http.StatusOK || len(retro.DPAs) == 0 {
			t.Errorf("retro over antigravity Fast Model produced no structured output (terminal event: %v)\n%s", terminalStr(terminal), tp.logTail(""))
		}
		// Back off so the remaining journeys don't spawn title jobs.
		tp.updateConfig(func(c *contracts.Config) { c.FastModelMode = contracts.FastModelModeOff })
	})

	run("8_pipeline", func(t *testing.T) {
		ws := tp.newWorkspace("pipeline")
		var wsRec contracts.Workspace
		tp.must(http.StatusCreated, http.MethodPost, "/workspaces", contracts.Workspace{
			Name: "agy-signoff-ws", Repos: []contracts.WorkspaceRepo{{Path: ws, Primary: true}},
		}, &wsRec)
		tp.must(http.StatusCreated, http.MethodPost, "/agents", contracts.Agent{
			Name: "agy-signoff-executor", Description: "one-step pipeline executor",
			Prompt: "You are a pipeline executor. Do exactly what the task asks, nothing more.",
		}, nil)
		const tplName = "agy-signoff-one-step"
		var tpl contracts.Template
		tp.must(http.StatusCreated, http.MethodPost, "/templates", contracts.Template{
			Name: tplName, Source: "name: " + tplName + "\nstages:\n  - name: executor\n    agent: agy-signoff-executor\n",
		}, &tpl)
		cr := tp.createSession("agy pipeline", ws, contracts.TrustFull, func(b *map[string]any) { (*b)["workspace"] = wsRec.ID })
		var imported struct {
			Tasks []contracts.Task `json:"tasks"`
		}
		tp.must(http.StatusCreated, http.MethodPost, "/tasks/import", map[string]any{"tasks": []contracts.Task{{
			SessionID: cr.Session.ID, Title: "Reply ok",
			Description: "Do not use any tools and do not change any files. Reply with the single word ok.", Source: "user",
		}}}, &imported)
		if len(imported.Tasks) != 1 {
			t.Fatalf("import tasks: %+v", imported)
		}
		t.Logf("task %s status %s", imported.Tasks[0].ID, imported.Tasks[0].Status)
		since := tp.head()
		var started struct {
			RunID string `json:"run_id"`
		}
		raw := tp.must(http.StatusCreated, http.MethodPost, "/pipelines", map[string]any{"session_id": cr.Session.ID, "template_id": tpl.ID}, &started)
		t.Logf("POST /pipelines: %s", raw)
		deadline := time.Now().Add(6 * time.Minute)
		var end *contracts.Envelope
		for end == nil && time.Now().Before(deadline) {
			for _, ev := range tp.events(since, cr.Session.ID) {
				ev := ev
				since = ev.Seq
				if ev.Type.Domain() == "pipeline" || ev.Type.Domain() == "task" {
					t.Logf("event %s: %s", ev.Type, truncate(ev.Payload, 300))
				}
				switch ev.Type {
				case contracts.PipelineCompleted, contracts.PipelineFailed, contracts.PipelineCancelled:
					end = &ev
				}
			}
			if end == nil {
				time.Sleep(2 * time.Second)
			}
		}
		if end == nil {
			t.Fatalf("pipeline did not finish in time\n%s", tp.logTail(started.RunID))
		}
		if end.Type != contracts.PipelineCompleted {
			t.Errorf("pipeline ended %s: %s\n%s", end.Type, end.Payload, tp.logTail(started.RunID))
		}
		var tasks []contracts.Task
		tp.must(http.StatusOK, http.MethodGet, "/tasks?session_id="+cr.Session.ID, nil, &tasks)
		for _, tk := range tasks {
			t.Logf("task %s %q: %s", tk.ID, tk.Title, tk.Status)
			if tk.Status != contracts.StatusDone {
				t.Errorf("task %s is %s, want done", tk.ID, tk.Status)
			}
		}
	})

	skip("mesh_phone_send", "needs a paired device over the mesh")
	skip("sign_in", "would sign the real agy account out")
	skip("delegates", "Unsupported by ruling 4 (agy emits no structured subagent events)")
}

func agyVersion(t *testing.T) string {
	out, err := exec.Command(realAgy(t), "--version").Output()
	if err != nil {
		t.Fatalf("agy --version: %v", err)
	}
	return string(out)
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

func terminalStr(ev *contracts.Envelope) string {
	if ev == nil {
		return "none"
	}
	return fmt.Sprintf("%s %s", ev.Type, ev.Payload)
}
