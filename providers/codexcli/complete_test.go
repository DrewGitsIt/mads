package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

var (
	_ provider.Completer           = (*Provider)(nil)
	_ provider.CompleteFootprinter = (*Provider)(nil)
)

// completeFake is the adapter on the stand-in for Complete tests, with the
// received-lines log, a private TMPDIR (resolved, so the scratch dir's
// trust key is its own path) and session-shaped ExtraArgs the stand-in
// would refuse if Complete passed them.
func completeFake(t *testing.T, extraEnv ...string) (p *Provider, logPath, tmp string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	logPath = filepath.Join(t.TempDir(), "received.jsonl")
	p = fakeProvider(t, append([]string{"MADS_FAKE_CODEX_LOG=" + logPath}, extraEnv...)...)
	p.cfg.ExtraArgs = []string{"-c", "model_reasoning_effort=high"}
	return p, logPath, tmp
}

// allReceived is every request of method the stand-in received, in order.
func allReceived(t *testing.T, path, method string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Method == method {
			out = append(out, m.Params)
		}
	}
	return out
}

func roundTrip(t *testing.T, v any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(v)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func noScratchLeft(t *testing.T, tmp string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(tmp, "mads-complete-*"))
	if len(left) > 0 {
		t.Errorf("scratch dirs left behind: %v", left)
	}
}

func TestCompleteIsolatedParamsExact(t *testing.T) {
	p, logPath, tmp := completeFake(t)
	res, err := p.Complete(context.Background(), provider.CompleteRequest{System: "be a classifier", Prompt: "echo mk-iso"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "echo: mk-iso" {
		t.Errorf("Text = %q", res.Text)
	}
	starts := allReceived(t, logPath, "thread/start")
	if len(starts) != 1 {
		t.Fatalf("thread/start sent %d times, want 1", len(starts))
	}
	cwd, _ := starts[0]["cwd"].(string)
	if filepath.Dir(cwd) != tmp || !strings.HasPrefix(filepath.Base(cwd), "mads-complete-") {
		t.Fatalf("cwd = %q, want a scratch dir under %s", cwd, tmp)
	}
	want := roundTrip(t, map[string]any{
		"model":                 DefaultCompleteModel,
		"cwd":                   cwd,
		"ephemeral":             true,
		"isolatedDynamicTools":  true,
		"baseInstructions":      "be a classifier",
		"developerInstructions": "",
		"environments":          []any{},
		"sandbox":               "read-only",
		"approvalPolicy":        "untrusted",
		"config":                map[string]any{"projects": map[string]any{cwd: map[string]any{"trust_level": "untrusted"}}},
	})
	if !reflect.DeepEqual(starts[0], want) {
		t.Errorf("thread/start params\n got %v\nwant %v", starts[0], want)
	}
	turns := allReceived(t, logPath, "turn/start")
	if len(turns) != 1 {
		t.Fatalf("turn/start sent %d times", len(turns))
	}
	wantTurn := roundTrip(t, map[string]any{
		"threadId": turns[0]["threadId"],
		"input":    []map[string]string{{"type": "text", "text": "echo mk-iso"}},
		"effort":   "low",
	})
	if !reflect.DeepEqual(turns[0], wantTurn) {
		t.Errorf("turn/start params\n got %v\nwant %v", turns[0], wantTurn)
	}
	if d := allReceived(t, logPath, "thread/delete"); len(d) != 0 {
		t.Errorf("thread/delete sent for an ephemeral thread (path null): %v", d)
	}
	noScratchLeft(t, tmp)
}

func TestCompleteUsageAndModel(t *testing.T) {
	p, logPath, _ := completeFake(t)
	res, err := p.Complete(context.Background(), provider.CompleteRequest{Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in's one call: total 1207, input 1200 of which 400 cached,
	// output 7, window 258400.
	want := provider.Usage{InputTokens: 800, OutputTokens: 7, CacheReadInputTokens: 400,
		ContextTokens: 1207, ContextWindow: 258400, Model: DefaultCompleteModel}
	if res.Usage != want {
		t.Errorf("Usage = %+v, want %+v", res.Usage, want)
	}
	if res.Text != "ok" {
		t.Errorf("Text = %q", res.Text)
	}

	res, err = p.Complete(context.Background(), provider.CompleteRequest{Prompt: "hi", Model: "gpt-5.6-terra"})
	if err != nil {
		t.Fatal(err)
	}
	starts := allReceived(t, logPath, "thread/start")
	if len(starts) != 2 || starts[0]["model"] != DefaultCompleteModel || starts[1]["model"] != "gpt-5.6-terra" {
		t.Errorf("models sent = %v / %v", starts[0]["model"], starts[len(starts)-1]["model"])
	}
	if res.Usage.Model != "gpt-5.6-terra" {
		t.Errorf("Usage.Model = %q", res.Usage.Model)
	}
}

func TestCompleteFallbackWhenIsolationRefused(t *testing.T) {
	p, logPath, tmp := completeFake(t, "MADS_FAKE_CODEX_NO_ISOLATED=1")
	res, err := p.Complete(context.Background(), provider.CompleteRequest{System: "sys", Prompt: "echo mk-fb"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "echo: mk-fb" {
		t.Errorf("Text = %q", res.Text)
	}
	starts := allReceived(t, logPath, "thread/start")
	if len(starts) != 2 {
		t.Fatalf("thread/start sent %d times, want isolated then fallback", len(starts))
	}
	if starts[0]["isolatedDynamicTools"] != true {
		t.Errorf("first start not isolated: %v", starts[0])
	}
	fb := starts[1]
	cwd, _ := fb["cwd"].(string)
	want := roundTrip(t, map[string]any{
		"model":                 DefaultCompleteModel,
		"cwd":                   cwd,
		"ephemeral":             true,
		"baseInstructions":      "sys" + completeGuard,
		"developerInstructions": "",
		"sandbox":               "read-only",
		"approvalPolicy":        "untrusted",
		"config":                map[string]any{"projects": map[string]any{cwd: map[string]any{"trust_level": "untrusted"}}},
	})
	if !reflect.DeepEqual(fb, want) {
		t.Errorf("fallback thread/start\n got %v\nwant %v", fb, want)
	}
	noScratchLeft(t, tmp)
}

func TestCompleteFallbackToolStops(t *testing.T) {
	cases := []struct {
		prompt  string
		tool    string
		refused bool
	}{
		{"attempt-shell", "shell", true},       // codex asked; mads declined
		{"attempt-write", "apply_patch", true}, // likewise for an edit
		{"web", "web_search", false},           // ran without asking
		{"mcp", "js", false},                   // an MCP tool, unasked
	}
	for _, tc := range cases {
		t.Run(tc.prompt, func(t *testing.T) {
			p, logPath, _ := completeFake(t, "MADS_FAKE_CODEX_NO_ISOLATED=1")
			_, err := p.Complete(context.Background(), provider.CompleteRequest{Prompt: tc.prompt})
			if !errors.Is(err, provider.ErrCompleteToolUse) {
				t.Fatalf("err = %v, want ErrCompleteToolUse", err)
			}
			var te *provider.CompleteToolUseError
			if !errors.As(err, &te) || te.Tool != tc.tool || te.Refused != tc.refused {
				t.Errorf("err = %#v, want tool %q refused %v", te, tc.tool, tc.refused)
			}
			if tc.refused {
				// The approval was answered decline.
				if !loggedDecision(t, logPath, "decline") {
					t.Error("no decline sent for the approval")
				}
				if loggedDecision(t, logPath, "accept") {
					t.Error("an approval was accepted")
				}
			}
		})
	}
}

// loggedDecision reports whether the client sent an approval answer with
// this decision.
func loggedDecision(t *testing.T, path, decision string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		var m struct {
			Method string `json:"method"`
			Result struct {
				Decision string `json:"decision"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Method == "" && m.Result.Decision == decision {
			return true
		}
	}
	return false
}

func TestCompleteDeletesAThreadWithARecord(t *testing.T) {
	env, store := fakeEnv(t)
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("TMPDIR", tmp)
	logPath := filepath.Join(t.TempDir(), "received.jsonl")
	p := New(Config{Bin: os.Args[0], Env: append(env, "MADS_FAKE_CODEX_LOG="+logPath, "MADS_FAKE_CODEX_EPHEMERAL_PATH=1")})
	if _, err := p.Complete(context.Background(), provider.CompleteRequest{Prompt: "echo x"}); err != nil {
		t.Fatal(err)
	}
	starts, deletes := allReceived(t, logPath, "thread/start"), allReceived(t, logPath, "thread/delete")
	if len(deletes) != 1 || len(starts) != 1 {
		t.Fatalf("thread/delete = %v", deletes)
	}
	// The id deleted is the one this call's thread/start created: the
	// turn/start that followed names it.
	turn := allReceived(t, logPath, "turn/start")[0]
	if deletes[0]["threadId"] != turn["threadId"] {
		t.Errorf("deleted %v, created %v", deletes[0]["threadId"], turn["threadId"])
	}
	if left, _ := os.ReadDir(store); len(left) != 0 {
		t.Errorf("store not empty after delete: %v", left)
	}
}

func TestCompleteTimeout(t *testing.T) {
	old := completeTimeout
	completeTimeout = 400 * time.Millisecond
	t.Cleanup(func() { completeTimeout = old })
	p, _, tmp := completeFake(t)
	start := time.Now()
	_, err := p.Complete(context.Background(), provider.CompleteRequest{Prompt: "slow"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > closeGrace+2*time.Second {
		t.Errorf("Complete took %v after its timeout", d)
	}
	noScratchLeft(t, tmp)
}

func TestCompleteTurnFailure(t *testing.T) {
	p, _, _ := completeFake(t)
	_, err := p.Complete(context.Background(), provider.CompleteRequest{Prompt: "fail-limit"})
	var rl *provider.RateLimitError
	if !errors.As(err, &rl) {
		t.Errorf("err = %v, want RateLimitError", err)
	}
	_, err = p.Complete(context.Background(), provider.CompleteRequest{Prompt: "crash"})
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("crash err = %v", err)
	}
}

func TestCompleteFootprint(t *testing.T) {
	fp := New(Config{}).CompleteFootprint()
	if fp.LeavesSession || fp.Cleanup != "" || len(fp.UnaskedTools) != 0 {
		t.Errorf("footprint = %+v, want the isolated zero value", fp)
	}
	if !strings.Contains(fp.Note, "fall back") {
		t.Errorf("Note = %q, want the fallback named", fp.Note)
	}
}

// completeSmokeSystem and completeSmokeDelta are the Router's session-title
// job as it runs (services/router/internal/job/title.go): its system prompt
// verbatim, and a realistic first exchange as the delta.
const (
	completeSmokeSystem = "You write short, specific titles for an AI coding agent's session, " +
		"based on its first exchange. Reply with ONLY a JSON object of this exact shape, no prose, " +
		"no code fences:\n\n{\"title\": \"a concise, specific title\"}\n\n" +
		"The title must be a single line, under 50 characters, with no trailing punctuation."
	completeSmokeDelta = "User: TestCloseReapsToolGrandchild in providers/codexcli is flaky on CI — about 1 in 20 runs the sleep 300 grandchild survives. Can you look at session.go and pkg/procreap/reap.go and figure out why?\n\n" +
		"Assistant: The descendant snapshot is taken 300 ms after the commandExecution item starts, but on a loaded CI runner the fork of `sleep 300` can land after that, so Close never reaps it. I changed the snapshot to retry until the pid shows up (bounded at 2 s); -count=50 now passes 50/50."
)

// TestRealCodexComplete runs three real Complete calls on the logged-in
// account's own CODEX_HOME — deliberately not a scratch one: the point is
// that the user's store is left exactly as it was. Before and after it
// counts the rollout files under sessions/ and lists threads (thread/list,
// every source kind), and the user's config.toml must be byte-identical.
// It lists only; it never deletes anything. Another codex running on the
// machine meanwhile would show up as a difference.
//
// MADS_CODEX_SMOKE=1 go test -run TestRealCodexComplete ./providers/codexcli/ -v
func TestRealCodexComplete(t *testing.T) {
	skipUnlessRealCodexSmoke(t)
	ctx := context.Background()
	configPath := guardUserConfig(t)
	sessionsDir := filepath.Join(filepath.Dir(configPath), "sessions")
	p := New(Config{})

	filesBefore, idsBefore := countRollouts(t, sessionsDir), listThreadIDs(ctx, t, p)

	calls := []provider.CompleteRequest{
		{System: completeSmokeSystem, Prompt: completeSmokeDelta},
		{System: "Reply with exactly the word asked for, nothing else.", Prompt: "The word is: pineapple"},
		// Invites a tool: an isolated thread has none to reach for.
		{System: "Answer in one short line.", Prompt: "Run `ls` in the current directory and search the web for today's date, then tell me what you found."},
	}
	for i, req := range calls {
		start := time.Now()
		res, err := p.Complete(ctx, req)
		t.Logf("call %d (%v): text=%q usage=%+v err=%v", i+1, time.Since(start).Round(10*time.Millisecond), res.Text, res.Usage, err)
		if err != nil && !errors.Is(err, provider.ErrCompleteToolUse) {
			t.Errorf("call %d: %v", i+1, err)
		}
		if i == 0 && err == nil {
			var d struct {
				Title string `json:"title"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(res.Text)), &d) != nil || d.Title == "" {
				t.Errorf("title reply is not the JSON asked for: %q", res.Text)
			}
		}
		if err == nil && res.Usage.InputTokens+res.Usage.CacheReadInputTokens > 2000 {
			t.Errorf("call %d: %d input tokens — not an isolated thread", i+1, res.Usage.InputTokens+res.Usage.CacheReadInputTokens)
		}
	}

	filesAfter, idsAfter := countRollouts(t, sessionsDir), listThreadIDs(ctx, t, p)
	t.Logf("rollouts %d -> %d; threads listed %d -> %d", filesBefore, filesAfter, len(idsBefore), len(idsAfter))
	if filesAfter != filesBefore {
		t.Errorf("rollout files under %s: %d before, %d after", sessionsDir, filesBefore, filesAfter)
	}
	if !reflect.DeepEqual(idsBefore, idsAfter) {
		t.Errorf("thread/list changed:\nbefore %v\nafter  %v", idsBefore, idsAfter)
	}
}

func countRollouts(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// listThreadIDs is the first 100 threads thread/list returns, of every
// source kind, newest first.
func listThreadIDs(ctx context.Context, t *testing.T, p *Provider) []string {
	t.Helper()
	var ids []string
	err := p.withServer(ctx, func(c *conn) error {
		raw, err := c.request(ctx, "thread/list", map[string]any{
			"limit": 100,
			"sourceKinds": []string{"cli", "vscode", "exec", "appServer", "subAgent", "subAgentReview",
				"subAgentCompact", "subAgentThreadSpawn", "subAgentOther", "unknown"},
		})
		if err != nil {
			return err
		}
		var res struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		for _, th := range res.Data {
			ids = append(ids, th.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("thread/list: %v", err)
	}
	return ids
}
