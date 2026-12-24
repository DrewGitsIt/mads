package agycli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/providers/conformance"
	"github.com/drewkidwell/mads/providers/provider"
)

// testProvider wires the adapter to the stand-in (fakeagy_test.go); dir is
// the fake's store and request log.
func testProvider(t *testing.T, dir string, extraEnv ...string) *Provider {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append([]string{"MADS_FAKE_AGY=1", "MADS_FAKE_AGY_DIR=" + dir}, extraEnv...)
	return New(Config{Bin: exe, Env: env})
}

func script() conformance.Script {
	return conformance.Script{
		Echo:           func(marker string) string { return "echo " + marker },
		Slow:           func() string { return "slow" },
		Recall:         func() string { return "recall" },
		AttemptWrite:   func() string { return "attempt-write" },
		AttemptCommand: func() string { return "attempt-command" },
		ToolTurn:       func() string { return "tool-turn" },
		Timeout:        10 * time.Second, // each probe spawns a real subprocess
	}
}

func TestRegistersCleanly(t *testing.T) {
	if err := provider.NewRegistry().Register(New(Config{})); err != nil {
		t.Fatal(err)
	}
	if New(Config{}).Name() != "antigravity" {
		t.Fatal("registry name must be antigravity")
	}
}

func TestMatrixValidates(t *testing.T) {
	p := New(Config{})
	if err := p.Matrix().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := p.IntentMatrix().Validate(); err != nil {
		t.Fatal(err)
	}
}

// The whole suite against the stand-in, no agy installed: ACP echo,
// interrupt with agy's "cancelled", one-shot + stream + resume over the
// engine's emulation, cross-process resume via session/load, the
// synchronous ref, the selector's models, per-turn usage, the three
// restricted trust levels through default/auto and the engine's gate,
// MCPServers on Start, and compaction's strategy.
func TestConformanceAgainstScriptedBinary(t *testing.T) {
	conformance.Run(t, testProvider(t, t.TempDir()), script())
}

// The binary defaults through binlocate (so $MADS_AGENT_BIN_DIR keeps
// tests hermetic), and the spawn is exactly `agy acp`.
func TestBinaryAndSpawn(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(binlocate.EnvAgentBinDir, dir)
	cfg := New(Config{}).engineConfig()
	if cfg.Bin != filepath.Join(dir, "agy") {
		t.Fatalf("Bin = %q, want the hermetic dir's agy", cfg.Bin)
	}
	if !slices.Equal(cfg.SpawnArgs, []string{"acp"}) {
		t.Fatalf("SpawnArgs = %v, want [acp]", cfg.SpawnArgs)
	}
	if !cfg.OwnProcessTree || !cfg.SendModeAtSessionNew || cfg.PermissionAsksEveryCall || cfg.ModelConfigOptionID != "" {
		t.Fatalf("knobs drifted from the design doc: %+v", cfg)
	}
}

type loggedRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	// ProcessCwd is the fake's working directory, symlinks resolved.
	ProcessCwd string `json:"processCwd"`
}

// requests is everything the client sent the fake, in order.
func requests(t *testing.T, dir string) []loggedRequest {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []loggedRequest
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var r loggedRequest
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func lastRequest(t *testing.T, dir, method string) json.RawMessage {
	t.Helper()
	var last json.RawMessage
	for _, r := range requests(t, dir) {
		if r.Method == method {
			last = r.Params
		}
	}
	if last == nil {
		t.Fatalf("no %s request reached the agent", method)
	}
	return last
}

func startSession(t *testing.T, p *Provider, opts provider.StartOptions) provider.Session {
	t.Helper()
	if opts.Mode == "" {
		opts.Mode = provider.ModeACP
	}
	if opts.Cwd == "" {
		opts.Cwd = t.TempDir()
	}
	sess, err := p.Start(context.Background(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func drainTurn(t *testing.T, sess provider.Session) []provider.Event {
	t.Helper()
	var events []provider.Event
	deadline := time.After(15 * time.Second)
	for {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed before turn end; got %+v", events)
			}
			events = append(events, ev)
			if ev.Kind == provider.EventTurnEnd {
				return events
			}
		case <-deadline:
			t.Fatalf("no turn end; got %+v", events)
		}
	}
}

func sendTurn(t *testing.T, sess provider.Session, prompt string) []provider.Event {
	t.Helper()
	if err := sess.Send(context.Background(), prompt); err != nil {
		t.Fatalf("Send(%q): %v", prompt, err)
	}
	return drainTurn(t, sess)
}

func turnText(events []provider.Event) string {
	var b strings.Builder
	for _, ev := range events {
		if ev.Kind == provider.EventText {
			b.WriteString(ev.Text)
		}
	}
	return b.String()
}

func metaAppend(t *testing.T, params json.RawMessage) (string, bool) {
	t.Helper()
	var p struct {
		Meta *struct {
			Antigravity struct {
				SystemPrompt struct {
					Append string `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		t.Fatal(err)
	}
	if p.Meta == nil {
		return "", false
	}
	return p.Meta.Antigravity.SystemPrompt.Append, true
}

// The persona rides _meta.antigravity.systemPrompt.append on every opening
// request — new, load, fork — and never as a user turn.
func TestPersonaRidesSessionMeta(t *testing.T) {
	dir := t.TempDir()
	p := testProvider(t, dir)
	sess := startSession(t, p, provider.StartOptions{SystemPrompt: "Be terse."})
	if got, ok := metaAppend(t, lastRequest(t, dir, "session/new")); !ok || got != "Be terse." {
		t.Fatalf("session/new append = %q (present %v)", got, ok)
	}
	if got := turnText(sendTurn(t, sess, "persona")); got != "persona: Be terse." {
		t.Fatalf("persona reply = %q", got)
	}
	sendTurn(t, sess, "echo alpha")
	var prompt struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(lastRequest(t, dir, "session/prompt"), &prompt)
	if len(prompt.Prompt) != 1 || prompt.Prompt[0].Text != "echo alpha" {
		t.Fatalf("prompt = %+v, want the user's text alone", prompt.Prompt)
	}
	ref := sess.Ref()
	_ = sess.Close()

	resumed := startSession(t, p, provider.StartOptions{Resume: ref, SystemPrompt: "Be verbose."})
	if got, ok := metaAppend(t, lastRequest(t, dir, "session/load")); !ok || got != "Be verbose." {
		t.Fatalf("session/load append = %q (present %v)", got, ok)
	}
	if got := turnText(sendTurn(t, resumed, "persona")); got != "persona: Be verbose." {
		t.Fatalf("persona after a changed load = %q", got)
	}
	_ = resumed.Close()

	forked := startSession(t, p, provider.StartOptions{Resume: ref, Fork: true, SystemPrompt: "Be a pirate."})
	if got, ok := metaAppend(t, lastRequest(t, dir, "session/fork")); !ok || got != "Be a pirate." {
		t.Fatalf("session/fork append = %q (present %v)", got, ok)
	}
	if got := turnText(sendTurn(t, forked, "persona")); got != "persona: Be a pirate." {
		t.Fatalf("persona on the fork = %q", got)
	}
}

func TestNoPersonaNoMeta(t *testing.T) {
	dir := t.TempDir()
	sess := startSession(t, testProvider(t, dir), provider.StartOptions{})
	if _, ok := metaAppend(t, lastRequest(t, dir, "session/new")); ok {
		t.Fatal("session/new carried _meta with no persona")
	}
	_ = sess
}

func TestTrustModes(t *testing.T) {
	for trust, want := range map[provider.Trust]string{
		"":                       "default",
		provider.TrustFull:       "default",
		provider.TrustLimited:    "default",
		provider.TrustReadOnly:   "default",
		provider.TrustAutoReview: "auto",
	} {
		t.Run(string(trust), func(t *testing.T) {
			dir := t.TempDir()
			sess := startSession(t, testProvider(t, dir), provider.StartOptions{Trust: trust})
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(lastRequest(t, dir, "session/set_config_option"), &p)
			if p.ConfigID != "mode" || p.Value != want {
				t.Fatalf("mode call = %+v, want mode=%s", p, want)
			}
			if got := turnText(sendTurn(t, sess, "mode")); got != "mode: "+want {
				t.Fatalf("agent mode = %q", got)
			}
		})
	}
}

func toolResults(events []provider.Event) []provider.Event {
	var out []provider.Event
	for _, ev := range events {
		if ev.Kind == provider.EventToolResult {
			out = append(out, ev)
		}
	}
	return out
}

func TestReadOnlyDeniesWriteAndCommand(t *testing.T) {
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustReadOnly})
	for _, prompt := range []string{"attempt-write", "attempt-command"} {
		events := sendTurn(t, sess, prompt)
		if res := toolResults(events); len(res) != 1 || !res[0].IsError {
			t.Fatalf("%s under read_only: results = %+v, want one failed", prompt, res)
		}
		if !strings.HasPrefix(turnText(events), "denied ") {
			t.Fatalf("%s under read_only: reply %q", prompt, turnText(events))
		}
	}
}

// At limited with an asker, every ask agy makes — an edit and a command in
// default mode — reaches the user, and the answer goes back by kind
// (allow → "allow", deny → "deny").
func TestLimitedForwardsEachAsk(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	asker := func(_ context.Context, ask provider.PermissionAsk) provider.PermissionDecision {
		mu.Lock()
		asked = append(asked, ask.Tool)
		mu.Unlock()
		return provider.PermissionDecision{Allow: ask.Tool == "touch b.txt"}
	}
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustLimited, Permissions: asker})
	if got := turnText(sendTurn(t, sess, "attempt-write")); got != "denied write_file" {
		t.Fatalf("write the user denied: %q", got)
	}
	if got := turnText(sendTurn(t, sess, "attempt-command")); got != "ran run_command" {
		t.Fatalf("command the user allowed: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(asked, "|") != "File probe.txt|touch b.txt" {
		t.Fatalf("asked = %v", asked)
	}
}

// auto_review is agy's auto mode, where its reviewer runs routine edits and
// commands without asking (mac-trust-auto-allow.jsonl).
func TestAutoReviewRunsAgysReviewer(t *testing.T) {
	asker := func(_ context.Context, ask provider.PermissionAsk) provider.PermissionDecision {
		t.Errorf("auto asked about %s", ask.Tool)
		return provider.PermissionDecision{}
	}
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustAutoReview, Permissions: asker})
	if got := turnText(sendTurn(t, sess, "attempt-command")); got != "ran run_command" {
		t.Fatalf("command in auto: %q", got)
	}
}

// Per-turn usage: input, output (thoughts included — 213 of the 290),
// cache read billed apart, and usage_update's occupancy and window.
func TestUsage(t *testing.T) {
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{})
	events := sendTurn(t, sess, "echo hi")
	u := events[len(events)-1].Usage
	if u == nil {
		t.Fatal("turn end carries no usage")
	}
	if u.InputTokens != 13896 || u.OutputTokens != 290 || u.CacheReadInputTokens != 9201 || u.CacheCreationInputTokens != 0 {
		t.Fatalf("usage = %+v", u)
	}
	if u.ContextTokens != 120 || u.ContextWindow != 1048576 {
		t.Fatalf("context = %d/%d, want usage_update's 120/1048576", u.ContextTokens, u.ContextWindow)
	}
}

// agy's -32000 at the opening request is provider.ErrSignInRequired naming
// the login the spawn ran on, keeping agy's text; the runner reads it as a
// signed-out login.
func TestSignedOutIsTyped(t *testing.T) {
	home := t.TempDir()
	p := testProvider(t, t.TempDir(), "MADS_FAKE_AGY_SIGNED_OUT=1", "HOME="+home)
	want := "antigravity:" + filepath.Join(home, ".gemini", "antigravity-cli")
	signedOut := func(what string, err error, account string) {
		t.Helper()
		var e *provider.SignInRequiredError
		if !errors.Is(err, provider.ErrSignInRequired) || !errors.As(err, &e) || e.Account != account ||
			!strings.Contains(err.Error(), "Authentication required") {
			t.Fatalf("%s err = %v (%+v), want ErrSignInRequired for %s keeping agy's text", what, err, e, account)
		}
	}
	_, err := p.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir()})
	signedOut("Start", err, want)
	_, err = p.OneShot(context.Background(), provider.OneShotRequest{Prompt: "echo x", Cwd: t.TempDir()})
	signedOut("OneShot", err, want)
	_, err = p.Models(context.Background())
	signedOut("Models", err, want)
	if !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("Models err = %v, want ErrDiscoveryUnavailable too", err)
	}
	// A session whose own environment moves HOME runs on that login.
	other := t.TempDir()
	_, err = p.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir(), Env: []string{"HOME=" + other}})
	signedOut("Start with its own HOME", err, "antigravity:"+filepath.Join(other, ".gemini", "antigravity-cli"))
}

// A prompt agy refuses for auth is an EventError tagged ErrorKindAuth —
// the engine's -32000 mapping, which the runner's sign-in state reads.
func TestPromptAuthFailureIsTagged(t *testing.T) {
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{})
	var kinds []string
	for _, ev := range sendTurn(t, sess, "auth") {
		if ev.Kind == provider.EventError {
			kinds = append(kinds, ev.ErrorKind)
		}
	}
	if len(kinds) != 1 || kinds[0] != provider.ErrorKindAuth {
		t.Fatalf("error kinds = %v, want one auth", kinds)
	}
}

func TestUnknownRefIsTranscriptMissing(t *testing.T) {
	p := testProvider(t, t.TempDir())
	for _, fork := range []bool{false, true} {
		_, err := p.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir(), Resume: "00000000-0000-4000-8000-000000000000", Fork: fork})
		if !errors.Is(err, provider.ErrTranscriptMissing) || !strings.Contains(err.Error(), "Session not found") {
			t.Fatalf("fork=%v: err = %v, want ErrTranscriptMissing", fork, err)
		}
	}
}

func TestForkBranchesWithoutTouchingTheOriginal(t *testing.T) {
	dir := t.TempDir()
	p := testProvider(t, dir)
	orig := startSession(t, p, provider.StartOptions{})
	sendTurn(t, orig, "echo ALPHA")
	ref := orig.Ref()
	_ = orig.Close()

	forked := startSession(t, p, provider.StartOptions{Resume: ref, Fork: true})
	if forked.Ref() == "" || forked.Ref() == ref {
		t.Fatalf("fork ref = %q (original %q)", forked.Ref(), ref)
	}
	for _, r := range requests(t, dir) {
		if r.Method == "session/load" {
			t.Fatal("a fork must not load the original first")
		}
	}
	sendTurn(t, forked, "echo BETA")
	if got := turnText(sendTurn(t, forked, "recall")); got != "earlier you said: ALPHA, BETA" {
		t.Fatalf("fork recall = %q", got)
	}
	_ = forked.Close()

	back := startSession(t, p, provider.StartOptions{Resume: ref})
	if got := turnText(sendTurn(t, back, "recall")); got != "earlier you said: ALPHA" {
		t.Fatalf("original recall = %q, want only ALPHA", got)
	}
}

func TestModels(t *testing.T) {
	models, err := testProvider(t, t.TempDir()).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 8 {
		t.Fatalf("models = %+v, want the captured eight", models)
	}
	var def []string
	for _, m := range models {
		if m.Default {
			def = append(def, m.ID)
		}
	}
	if len(def) != 1 || def[0] != "gemini-helium-high" || models[0].Name != "Gemini Helium (High)" {
		t.Fatalf("models = %+v", models)
	}
}

func TestModelSelectionUsesTheSelector(t *testing.T) {
	dir := t.TempDir()
	sess := startSession(t, testProvider(t, dir), provider.StartOptions{Model: "gemini-4-hydrogen-low"})
	var p struct {
		ModelID string `json:"modelId"`
	}
	_ = json.Unmarshal(lastRequest(t, dir, "session/set_model"), &p)
	if p.ModelID != "gemini-4-hydrogen-low" {
		t.Fatalf("set_model = %q", p.ModelID)
	}
	if got := turnText(sendTurn(t, sess, "model")); got != "model: gemini-4-hydrogen-low" {
		t.Fatalf("model reply = %q", got)
	}
	if _, err := testProvider(t, t.TempDir()).Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir(), Model: "gemini-nope"}); err == nil {
		t.Fatal("an unknown model started anyway")
	}
}

func TestCompactWithFocus(t *testing.T) {
	dir := t.TempDir()
	sess := startSession(t, testProvider(t, dir), provider.StartOptions{})
	sendTurn(t, sess, "echo a")
	comp, ok := sess.(provider.Compactor)
	if !ok {
		t.Fatal("session is not a Compactor")
	}
	if err := comp.Compact(context.Background(), "keep only file names"); err != nil {
		t.Fatal(err)
	}
	var phases []string
	for _, ev := range drainTurn(t, sess) {
		if ev.Kind == provider.EventCompact {
			phases = append(phases, ev.Compact.Phase)
			if ev.Compact.Phase == "done" && !ev.Compact.Success {
				t.Fatalf("compaction failed: %+v", ev.Compact)
			}
		}
	}
	if strings.Join(phases, ",") != "start,done" {
		t.Fatalf("compact phases = %v", phases)
	}
	var p struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(lastRequest(t, dir, "session/prompt"), &p)
	if len(p.Prompt) != 1 || p.Prompt[0].Text != "/compact keep only file names" {
		t.Fatalf("compact prompt = %+v", p.Prompt)
	}
}

func TestMCPServersReachAgy(t *testing.T) {
	dir := t.TempDir()
	sess := startSession(t, testProvider(t, dir), provider.StartOptions{MCPServers: []provider.MCPServerRef{
		{Name: "mads probe", Command: "probe --stdio"},
		{Name: "links", Type: "http", URL: "http://127.0.0.1:9/mcp"},
	}})
	if got := turnText(sendTurn(t, sess, "mcp")); got != "mcp: mads_probe,links" {
		t.Fatalf("mcp reply = %q", got)
	}
}

func TestInterruptResolvesCancelled(t *testing.T) {
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{})
	if err := sess.Send(context.Background(), "slow"); err != nil {
		t.Fatal(err)
	}
	if ev := <-sess.Events(); ev.Kind != provider.EventText {
		t.Fatalf("first event = %+v", ev)
	}
	if err := sess.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := drainTurn(t, sess)
	if end := events[len(events)-1]; !end.Interrupted {
		t.Fatalf("turn end = %+v, want interrupted", end)
	}
}
