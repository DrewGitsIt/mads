package signin_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/codexcli"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/signin"
)

// fakeCLI is providers/fake/signincli: it acts as claude (`auth login`) or
// codex's device flow (`login --device-auth`). Never the real ones.
var fakeCLI string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mads-signin-test")
	if err != nil {
		panic(err)
	}
	fakeCLI = filepath.Join(dir, "signincli")
	if out, err := exec.Command("go", "build", "-o", fakeCLI, "github.com/drewkidwell/mads/providers/fake/signincli").CombinedOutput(); err != nil {
		panic("build signincli: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

const (
	claudeAccount = "claude-code:/home/me/.claude-work"
	codexAccount  = "codex:/home/me/.codex-work"
)

var (
	thisDevice = signin.Starter{}
	thinkpad   = signin.Starter{Device: "fp-thinkpad", Name: "thinkpad"}
	phone      = signin.Starter{Device: "fp-phone", Name: "phone"}
)

func claudeFlow(t *testing.T) provider.SignIn {
	t.Helper()
	s, ok := claudecode.New(claudecode.Config{Bin: fakeCLI}).SignIn(claudeAccount)
	if !ok {
		t.Fatal("no claude sign-in")
	}
	return s
}

func codexFlow(t *testing.T) provider.SignIn {
	t.Helper()
	s, ok := codexcli.New(codexcli.Config{Bin: fakeCLI}).SignIn(codexAccount)
	if !ok {
		t.Fatal("no codex sign-in")
	}
	return s
}

type harness struct {
	r       *signin.Runner
	logPath string
	done    string // the device flow's finish file
	mu      sync.Mutex
	marked  []string
}

func newHarness(t *testing.T, mod func(*signin.Options)) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{logPath: filepath.Join(dir, "cli.log"), done: filepath.Join(dir, "done")}
	opts := signin.Options{
		Dir:      filepath.Join(dir, "run", "signin"),
		LongPoll: 5 * time.Second,
		Env:      append(os.Environ(), "FAKE_SIGNIN_LOG="+h.logPath, "FAKE_SIGNIN_DONE="+h.done, "BROWSER=/should/not/survive"),
		MarkSignedIn: func(_ context.Context, account string) error {
			h.mu.Lock()
			h.marked = append(h.marked, account)
			h.mu.Unlock()
			return nil
		},
	}
	if mod != nil {
		mod(&opts)
	}
	h.r = signin.New(opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		h.r.Close(ctx)
	})
	return h
}

func (h *harness) start(t *testing.T, account string, flow provider.SignIn, st signin.Starter) signin.View {
	t.Helper()
	v, err := h.r.Start(signin.Request{SessionID: "ses_1", Account: account, Provider: "claude-code", Flow: flow, Starter: st})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return v
}

// until polls the sign-in until ok accepts it.
func (h *harness) until(t *testing.T, v signin.View, st signin.Starter, ok func(signin.View) bool) signin.View {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok(v) {
		if time.Now().After(deadline) {
			t.Fatalf("sign-in stuck at %+v", v)
		}
		next, err := h.r.Wait(context.Background(), v.ID, "ses_1", st, v.Version)
		if err != nil {
			t.Fatalf("wait: %v", err)
		}
		v = next
	}
	return v
}

func ended(v signin.View) bool { return v.State.Ended() }

func waitingWith(n int) func(signin.View) bool {
	return func(v signin.View) bool { return v.State.Ended() || (v.State == signin.Waiting && len(v.Prompts) >= n) }
}

// finishDeviceFlow ends the fake CLI's device flow with result ("ok" or
// "bad"). The CLI polls for the file and reads whatever it finds, so the
// content must appear with the file: os.WriteFile creates it empty first,
// and a poll landing in between reads "" and takes it for success.
func (h *harness) finishDeviceFlow(t *testing.T, result string) {
	t.Helper()
	tmp := h.done + ".tmp"
	if err := os.WriteFile(tmp, []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, h.done); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) markedAccounts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.marked)
}

// cliLog is the fake CLI's log lines.
func (h *harness) cliLog(t *testing.T) []map[string]any {
	t.Helper()
	b, _ := os.ReadFile(h.logPath)
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// pids is every CLI process the log saw start.
func (h *harness) pids(t *testing.T) []int {
	var out []int
	for _, m := range h.cliLog(t) {
		if p, ok := m["pid"].(float64); ok {
			out = append(out, int(p))
		}
	}
	return out
}

// gone waits for pid to be reaped.
func gone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// claudeWaiting is a claude sign-in with both its prompts in: the browser
// URL's loopback and the manual URL's AskCode.
func (h *harness) claudeWaiting(t *testing.T, st signin.Starter) (signin.View, *provider.Loopback, string) {
	t.Helper()
	v := h.until(t, h.start(t, claudeAccount, claudeFlow(t), st), st, waitingWith(3))
	if v.State != signin.Waiting {
		t.Fatalf("state = %+v", v)
	}
	var lb *provider.Loopback
	var state string
	kinds := []provider.PromptKind{}
	for _, p := range v.Prompts {
		kinds = append(kinds, p.Kind)
		if p.Loopback != nil {
			lb = p.Loopback
			u, _ := url.Parse(p.URL)
			state = u.Query().Get("state")
		}
	}
	if lb == nil || lb.Path != "/callback" || state == "" || !slices.Contains(kinds, provider.PromptAskCode) || !v.Paste {
		t.Fatalf("prompts = %+v, want an OpenURL with a loopback and an AskCode", v.Prompts)
	}
	return v, lb, state
}

func TestClaudeSignsInThroughTheCallback(t *testing.T) {
	h := newHarness(t, nil)
	v, lb, state := h.claudeWaiting(t, thinkpad)
	if v.ExpiresAt.Before(time.Now().Add(time.Minute)) || v.ExpiresAt.After(time.Now().Add(2*time.Minute+time.Second)) {
		t.Errorf("expires_at = %v, want about 2 minutes out", v.ExpiresAt)
	}

	ans, err := h.r.Callback(context.Background(), v.ID, "ses_1", thinkpad, lb.Port, "/callback", "code=good&state="+state)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	if ans.Status != 302 || ans.Location != "https://claude.example/oauth/code/success" {
		t.Errorf("answer = %+v, want the CLI's own redirect, not followed", ans)
	}
	v = h.until(t, v, thinkpad, ended)
	if v.State != signin.SignedIn || v.Reason != "" {
		t.Fatalf("ended %+v, want signed_in", v)
	}
	if got := h.markedAccounts(); !slices.Equal(got, []string{claudeAccount}) {
		t.Errorf("marked signed in = %v", got)
	}

	// The CLI got a bare GET: its own host and port, no cookies, no auth.
	var call map[string]any
	var env []any
	for _, m := range h.cliLog(t) {
		if m["method"] != nil {
			call = m
		}
		if e, ok := m["env"].([]any); ok {
			env = e
		}
	}
	if call == nil || call["method"] != "GET" || call["path"] != "/callback" || call["host"] != "localhost:"+strconv.Itoa(lb.Port) {
		t.Fatalf("CLI saw %+v", call)
	}
	headers, _ := call["headers"].(map[string]any)
	for k := range headers {
		if k != "Connection" { // Go's transport closing the connection
			t.Errorf("forwarded header %s: %v", k, headers[k])
		}
	}
	// It ran with the login's env, the helper as $BROWSER and first on PATH.
	var browser, path string
	var configDir bool
	for _, kv := range env {
		s := kv.(string)
		switch {
		case strings.HasPrefix(s, "BROWSER="):
			browser = strings.TrimPrefix(s, "BROWSER=")
		case strings.HasPrefix(s, "PATH="):
			path = strings.TrimPrefix(s, "PATH=")
		case s == "CLAUDE_CONFIG_DIR=/home/me/.claude-work":
			configDir = true
		}
	}
	if !configDir || !strings.HasSuffix(browser, "/browser") || !strings.HasPrefix(path, filepath.Join(filepath.Dir(browser), "bin")+":") {
		t.Errorf("env BROWSER=%q PATH=%q CLAUDE_CONFIG_DIR set %v", browser, path, configDir)
	}
	if _, err := os.Stat(filepath.Dir(browser)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the helper's dir outlived the sign-in: %v", err)
	}

	// Once only, and never after the CLI is gone.
	if _, err := h.r.Callback(context.Background(), v.ID, "ses_1", thinkpad, lb.Port, "/callback", "code=good&state="+state); !isRefused(err) {
		t.Errorf("callback after the end = %v, want refused", err)
	}
}

func isRefused(err error) bool {
	var re *signin.RefusedError
	return errors.As(err, &re)
}

func TestClaudeSignsInWithAPastedCode(t *testing.T) {
	h := newHarness(t, nil)
	v, _, state := h.claudeWaiting(t, thisDevice)
	if err := h.r.Paste(v.ID, "ses_1", thisDevice, "good"); !errors.Is(err, signin.ErrBadCode) {
		t.Errorf("a code without its state = %v, want ErrBadCode", err)
	}
	if err := h.r.Paste(v.ID, "ses_1", thisDevice, " good#"+state+"\n"); err != nil {
		t.Fatalf("paste: %v", err)
	}
	if v = h.until(t, v, thisDevice, ended); v.State != signin.SignedIn {
		t.Fatalf("ended %+v", v)
	}
	if err := h.r.Paste(v.ID, "ses_1", thisDevice, "good#"+state); !errors.Is(err, signin.ErrEnded) {
		t.Errorf("paste after the end = %v, want ErrEnded", err)
	}
}

func TestAFailedExitSaysTheLastThingOnStderr(t *testing.T) {
	h := newHarness(t, nil)
	v, _, state := h.claudeWaiting(t, thisDevice)
	if err := h.r.Paste(v.ID, "ses_1", thisDevice, "bad#"+state); err != nil {
		t.Fatal(err)
	}
	v = h.until(t, v, thisDevice, ended)
	if v.State != signin.Failed || v.Reason != "OAuth error: Request failed with status code 400" {
		t.Fatalf("ended %+v, want failed with the CLI's reason", v)
	}
	if len(h.markedAccounts()) != 0 {
		t.Error("a failed sign-in marked the login signed in")
	}
}

func TestCodexShowsTheDeviceCode(t *testing.T) {
	h := newHarness(t, nil)
	v := h.until(t, h.start(t, codexAccount, codexFlow(t), thisDevice), thisDevice, waitingWith(1))
	want := []provider.Prompt{{Kind: provider.PromptShowCode, URL: "https://auth.openai.com/codex/device", Code: "K7QF-3ZP9M"}}
	if v.State != signin.Waiting || !slices.Equal(v.Prompts, want) || v.Paste {
		t.Fatalf("view = %+v, want waiting on the device code with no paste", v)
	}
	if err := h.r.Paste(v.ID, "ses_1", thisDevice, "a#b"); !errors.Is(err, signin.ErrNoPaste) {
		t.Errorf("paste = %v, want ErrNoPaste", err)
	}
	if _, err := h.r.Callback(context.Background(), v.ID, "ses_1", thisDevice, 1455, "/auth/callback", "code=x"); !isRefused(err) {
		t.Errorf("callback to a flow with no loopback = %v, want refused", err)
	}
	h.finishDeviceFlow(t, "ok")
	if v = h.until(t, v, thisDevice, ended); v.State != signin.SignedIn {
		t.Fatalf("ended %+v", v)
	}
	if got := h.markedAccounts(); !slices.Equal(got, []string{codexAccount}) {
		t.Errorf("marked = %v", got)
	}
}

func TestCodexFailure(t *testing.T) {
	h := newHarness(t, nil)
	v := h.until(t, h.start(t, codexAccount, codexFlow(t), thisDevice), thisDevice, waitingWith(1))
	h.finishDeviceFlow(t, "bad")
	if v = h.until(t, v, thisDevice, ended); v.State != signin.Failed || !strings.Contains(v.Reason, "device code expired") {
		t.Fatalf("ended %+v", v)
	}
}

func TestTheDeadlineKillsTheCLI(t *testing.T) {
	h := newHarness(t, func(o *signin.Options) { o.Deadline = 700 * time.Millisecond })
	v, _, _ := h.claudeWaiting(t, thisDevice)
	if d := time.Until(v.ExpiresAt); d > time.Second {
		t.Errorf("expires in %v", d)
	}
	v = h.until(t, v, thisDevice, ended)
	if v.State != signin.TimedOut || !strings.Contains(v.Reason, "didn't finish") {
		t.Fatalf("ended %+v, want timed_out", v)
	}
	for _, pid := range h.pids(t) {
		gone(t, pid)
	}
	if len(h.markedAccounts()) != 0 {
		t.Error("a timed-out sign-in marked the login signed in")
	}
	// The login is free again.
	h.start(t, claudeAccount, claudeFlow(t), phone)
}

func TestCancelKillsTheCLI(t *testing.T) {
	h := newHarness(t, nil)
	v, lb, state := h.claudeWaiting(t, thinkpad)
	if err := h.r.Cancel(v.ID, "ses_1", thinkpad); err != nil {
		t.Fatal(err)
	}
	v, _ = h.r.Get(v.ID, "ses_1", thinkpad)
	if v.State != signin.Cancelled {
		t.Fatalf("state = %s", v.State)
	}
	for _, pid := range h.pids(t) {
		gone(t, pid)
	}
	// Still cancelled once the CLI's death is seen, not failed.
	time.Sleep(200 * time.Millisecond)
	if v, _ = h.r.Get(v.ID, "ses_1", thinkpad); v.State != signin.Cancelled {
		t.Errorf("after the CLI died: %s", v.State)
	}
	if _, err := h.r.Callback(context.Background(), v.ID, "ses_1", thinkpad, lb.Port, "/callback", "code=good&state="+state); !isRefused(err) {
		t.Errorf("callback after cancel = %v, want refused", err)
	}
}

func TestOneSignInPerLogin(t *testing.T) {
	h := newHarness(t, nil)
	first, _, _ := h.claudeWaiting(t, thinkpad)

	_, err := h.r.Start(signin.Request{SessionID: "ses_2", Account: claudeAccount, Provider: "claude-code", Flow: claudeFlow(t), Starter: phone})
	var busy *signin.BusyError
	if !errors.As(err, &busy) || busy.Holder != thinkpad || busy.Error() != "A sign-in is in progress from thinkpad" {
		t.Fatalf("another device's start = %v, want busy, held by thinkpad", err)
	}
	if _, err := h.r.Start(signin.Request{SessionID: "ses_1", Account: claudeAccount, Flow: claudeFlow(t), Starter: thisDevice}); !errors.As(err, &busy) {
		t.Fatalf("this device's start = %v, want busy", err)
	}
	// Another login is its own.
	h.start(t, codexAccount, codexFlow(t), phone)

	// The same starter replaces its own.
	second := h.start(t, claudeAccount, claudeFlow(t), thinkpad)
	if second.ID == first.ID || len(second.ID) != 32 {
		t.Errorf("ids %s, %s: want a fresh 128-bit id", first.ID, second.ID)
	}
	old, _ := h.r.Get(first.ID, "ses_1", thinkpad)
	if old.State != signin.Cancelled || old.Reason != "Replaced by a new sign-in" {
		t.Errorf("the replaced sign-in = %+v", old)
	}
	h.until(t, second, thinkpad, waitingWith(3))
}

func TestOnlyTheStarterSeesItsSignIn(t *testing.T) {
	h := newHarness(t, nil)
	v, lb, state := h.claudeWaiting(t, thinkpad)
	for name, st := range map[string]signin.Starter{"another device": phone, "this device": thisDevice} {
		if _, err := h.r.Get(v.ID, "ses_1", st); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("%s: get = %v", name, err)
		}
		if _, err := h.r.Wait(context.Background(), v.ID, "ses_1", st, 0); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("%s: wait = %v", name, err)
		}
		if err := h.r.Paste(v.ID, "ses_1", st, "x#"+state); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("%s: paste = %v", name, err)
		}
		if _, err := h.r.Callback(context.Background(), v.ID, "ses_1", st, lb.Port, "/callback", "code=good&state="+state); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("%s: callback = %v", name, err)
		}
		if err := h.r.Cancel(v.ID, "ses_1", st); !errors.Is(err, signin.ErrNotFound) {
			t.Errorf("%s: cancel = %v", name, err)
		}
	}
	// The right starter on another session's path doesn't find it either.
	if _, err := h.r.Get(v.ID, "ses_2", thinkpad); !errors.Is(err, signin.ErrNotFound) {
		t.Errorf("another session: %v", err)
	}
	if v, _ := h.r.Get(v.ID, "ses_1", thinkpad); v.State != signin.Waiting {
		t.Errorf("after the others' tries: %s", v.State)
	}
}

func TestCallbackRefusals(t *testing.T) {
	h := newHarness(t, nil)
	v, lb, state := h.claudeWaiting(t, thinkpad)
	ctx := context.Background()
	for name, c := range map[string]struct {
		port        int
		path, query string
	}{
		"another port":          {lb.Port + 1, "/callback", "code=good&state=" + state},
		"another path":          {lb.Port, "/admin", "code=good&state=" + state},
		"a path below it":       {lb.Port, "/callback/x", "code=good&state=" + state},
		"a query too long":      {lb.Port, "/callback", "code=" + strings.Repeat("a", signin.MaxCallbackQuery)},
		"a query with a space":  {lb.Port, "/callback", "code=a b"},
		"a query with fragment": {lb.Port, "/callback", "code=a#b"},
		"a query with a CRLF":   {lb.Port, "/callback", "code=a\r\nHost: x"},
	} {
		if _, err := h.r.Callback(ctx, v.ID, "ses_1", thinkpad, c.port, c.path, c.query); !isRefused(err) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	// None of those used up the one callback.
	if ans, err := h.r.Callback(ctx, v.ID, "ses_1", thinkpad, lb.Port, "/callback", "code=wrong&state=nope"); err != nil || ans.Status != 400 {
		t.Fatalf("callback = %+v, %v; want the CLI's own 400", ans, err)
	}
	// That one did, though the CLI turned it down.
	if _, err := h.r.Callback(ctx, v.ID, "ses_1", thinkpad, lb.Port, "/callback", "code=good&state="+state); !isRefused(err) {
		t.Errorf("a second callback = %v, want refused", err)
	}
	// The paste still works.
	if err := h.r.Paste(v.ID, "ses_1", thinkpad, "good#"+state); err != nil {
		t.Fatal(err)
	}
	if v = h.until(t, v, thinkpad, ended); v.State != signin.SignedIn {
		t.Fatalf("ended %+v", v)
	}
}

func TestOutputThatDoesntParseYieldsNoPrompt(t *testing.T) {
	h := newHarness(t, func(o *signin.Options) { o.LongPoll = time.Second })
	flow := claudeFlow(t)
	flow.Argv = []string{"/bin/sh", "-c", `echo "Welcome to a newer claude"; echo "Go to https://claude.example/new-flow" >&2; sleep 30`}
	v := h.start(t, claudeAccount, flow, thisDevice)
	next, err := h.r.Wait(context.Background(), v.ID, "ses_1", thisDevice, v.Version)
	if err != nil {
		t.Fatal(err)
	}
	if next.State != signin.Starting || len(next.Prompts) != 0 || next.Version != v.Version {
		t.Errorf("view = %+v, want starting with no prompts", next)
	}
}

func TestTheHelperCatchesOpenOnPath(t *testing.T) {
	h := newHarness(t, nil)
	flow := claudeFlow(t)
	// A CLI that ignores $BROWSER and runs xdg-open (or open) off PATH.
	u := "https://claude.example/oauth/authorize?redirect_uri=" + url.QueryEscape("http://localhost:41234/callback") + "&state=abc"
	flow.Argv = []string{"/bin/sh", "-c", `xdg-open "$0"; open --background "$0"; sleep 30`, u}
	v := h.until(t, h.start(t, claudeAccount, flow, thisDevice), thisDevice, waitingWith(1))
	want := []provider.Prompt{{Kind: provider.PromptOpenURL, URL: u, Loopback: &provider.Loopback{Port: 41234, Path: "/callback"}}}
	if !reflect.DeepEqual(v.Prompts[:1], want) {
		t.Errorf("prompts = %+v", v.Prompts)
	}
}

func TestTheLongPollWaits(t *testing.T) {
	h := newHarness(t, func(o *signin.Options) { o.LongPoll = 300 * time.Millisecond })
	flow := claudeFlow(t)
	flow.Argv = []string{"/bin/sh", "-c", "sleep 30"}
	v := h.start(t, claudeAccount, flow, thisDevice)
	t0 := time.Now()
	got, err := h.r.Wait(context.Background(), v.ID, "ses_1", thisDevice, v.Version)
	if err != nil || got.Version != v.Version || time.Since(t0) < 250*time.Millisecond {
		t.Errorf("wait = %+v, %v after %v; want the same version after the long-poll", got, err, time.Since(t0))
	}
	// Already past: at once.
	t0 = time.Now()
	if got, _ := h.r.Wait(context.Background(), v.ID, "ses_1", thisDevice, 0); got.Version != v.Version || time.Since(t0) > 100*time.Millisecond {
		t.Errorf("wait after=0 took %v", time.Since(t0))
	}
	// A change wakes it.
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = h.r.Cancel(v.ID, "ses_1", thisDevice)
	}()
	t0 = time.Now()
	got, err = h.r.Wait(context.Background(), v.ID, "ses_1", thisDevice, v.Version)
	if err != nil || got.State != signin.Cancelled || time.Since(t0) > 250*time.Millisecond {
		t.Errorf("wait = %+v, %v after %v; want woken by the cancel", got, err, time.Since(t0))
	}
}

func TestDropDeviceAndClose(t *testing.T) {
	h := newHarness(t, nil)
	v, _, _ := h.claudeWaiting(t, thinkpad)
	other := h.start(t, codexAccount, codexFlow(t), phone)
	h.r.DropDevice("fp-thinkpad")
	if v, _ = h.r.Get(v.ID, "ses_1", thinkpad); v.State != signin.Cancelled {
		t.Errorf("the dropped device's sign-in = %s", v.State)
	}
	if o, _ := h.r.Get(other.ID, "ses_1", phone); o.State.Ended() {
		t.Errorf("another device's sign-in = %s", o.State)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h.r.Close(ctx)
	if o, _ := h.r.Get(other.ID, "ses_1", phone); o.State != signin.Cancelled {
		t.Errorf("after Close: %s", o.State)
	}
	for _, pid := range h.pids(t) {
		gone(t, pid)
	}
	if _, err := h.r.Start(signin.Request{SessionID: "ses_1", Account: claudeAccount, Flow: claudeFlow(t), Starter: thinkpad}); !errors.Is(err, signin.ErrClosed) {
		t.Errorf("start after Close = %v", err)
	}
}

// Prompts carry the OAuth state and device codes: never in the Router's
// log, and never handed to Record (the device activity log).
func TestPromptsStayOutOfTheLogs(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	recorded := make(chan signin.View, 8)
	h := newHarness(t, func(o *signin.Options) {
		o.Record = func(_ context.Context, v signin.View) { recorded <- v }
	})
	v, _, state := h.claudeWaiting(t, thinkpad)
	if err := h.r.Paste(v.ID, "ses_1", thinkpad, "good#"+state); err != nil {
		t.Fatal(err)
	}
	h.until(t, v, thinkpad, ended)
	var states []signin.State
	for len(states) < 2 {
		select {
		case r := <-recorded:
			if len(r.Prompts) != 0 {
				t.Errorf("recorded prompts: %+v", r.Prompts)
			}
			states = append(states, r.State)
		case <-time.After(5 * time.Second):
			t.Fatalf("recorded %v", states)
		}
	}
	if !slices.Equal(states, []signin.State{signin.Starting, signin.SignedIn}) {
		t.Errorf("recorded %v, want the start and the end", states)
	}
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, state) || strings.Contains(out, "oauth") || !strings.Contains(out, "signed_in") {
		t.Errorf("log:\n%s", out)
	}
	// This device's own sign-ins aren't a device's activity.
	h.start(t, codexAccount, codexFlow(t), thisDevice)
	select {
	case r := <-recorded:
		t.Errorf("recorded this device's sign-in: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A callback the CLI doesn't answer says so without the URL: its query is
// the code and state.
func TestAFailedCallbackKeepsItsQueryOut(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h := newHarness(t, nil)
	flow := claudeFlow(t)
	// A CLI that names a loopback and never listens there.
	port := freePort(t)
	u := "https://claude.example/oauth/authorize?redirect_uri=" + url.QueryEscape("http://localhost:"+strconv.Itoa(port)+"/callback") + "&state=abc"
	flow.Argv = []string{"/bin/sh", "-c", `"$BROWSER" "$0"; sleep 30`, u}
	v := h.until(t, h.start(t, claudeAccount, flow, thisDevice), thisDevice, waitingWith(1))
	_, err := h.r.Callback(context.Background(), v.ID, "ses_1", thisDevice, port, "/callback", "code=SECRETCODE&state=SECRETSTATE")
	if !errors.Is(err, signin.ErrNoAnswer) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("err = %v, want ErrNoAnswer without the query", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(buf.String(), "SECRET") {
		t.Errorf("log carries the query:\n%s", buf.String())
	}
}

// A device's start and end reach Record in that order, even when it ends
// at once.
func TestRecordsInOrder(t *testing.T) {
	for range 20 {
		recorded := make(chan signin.View, 4)
		h := newHarness(t, func(o *signin.Options) {
			o.Record = func(_ context.Context, v signin.View) { recorded <- v }
		})
		v := h.start(t, claudeAccount, claudeFlow(t), thinkpad)
		if err := h.r.Cancel(v.ID, "ses_1", thinkpad); err != nil {
			t.Fatal(err)
		}
		for _, want := range []signin.State{signin.Starting, signin.Cancelled} {
			select {
			case got := <-recorded:
				if got.State != want {
					t.Fatalf("recorded %s, want %s", got.State, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %s recorded", want)
			}
		}
	}
}

// What a Router stopped hard left under the helpers' dir is swept at start.
func TestLeftoverHelpersAreSwept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "signin")
	old := filepath.Join(dir, "0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(filepath.Join(old, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	signin.New(signin.Options{Dir: dir})
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover helper dir: %v", err)
	}
}

// Exit 0 takes whatever the CLI left running in its group with it.
func TestExitKillsWhatTheCLILeft(t *testing.T) {
	h := newHarness(t, nil)
	flow := claudeFlow(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	flow.Argv = []string{"/bin/sh", "-c", `sleep 60 & echo $! > "$0"; exit 0`, pidFile}
	v := h.until(t, h.start(t, claudeAccount, flow, thisDevice), thisDevice, ended)
	if v.State != signin.SignedIn {
		t.Fatalf("ended %+v", v)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	gone(t, pid)
}

// A denial on the provider's page, forwarded, fails the sign-in at once.
func TestADeniedCallbackFailsPromptly(t *testing.T) {
	h := newHarness(t, nil)
	v, lb, state := h.claudeWaiting(t, thinkpad)
	t0 := time.Now()
	if _, err := h.r.Callback(context.Background(), v.ID, "ses_1", thinkpad, lb.Port, "/callback", "error=access_denied&state="+state); err != nil {
		t.Fatalf("callback: %v", err)
	}
	v = h.until(t, v, thinkpad, ended)
	if v.State != signin.Failed || v.Reason != "OAuth error: access_denied" || time.Since(t0) > 5*time.Second {
		t.Fatalf("ended %+v after %v, want failed with the denial, at once", v, time.Since(t0))
	}
}
