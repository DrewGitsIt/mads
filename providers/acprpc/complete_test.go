package acprpc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// completeConfig is a goose-shaped binding with complete mode on: the
// extension-method system prompt, the "model" configOption, approve as the
// most-asking mode, and a ledger under dir.
func completeConfig(dir string) Config {
	return Config{
		ModelConfigOptionID: "model",
		SystemPrompt: SystemPromptStrategy{
			Mode:   SystemPromptExtensionMethod,
			Method: "_goose/unstable/session/system-prompt/set",
			Params: func(sid, text string) any { return map[string]string{"sessionId": sid, "text": text} },
		},
		ToolIdentity: ToolIdentity{Mode: ToolIdentityMetaNamespace, Namespace: "goose"},
		Complete: CompleteConfig{
			Mode:       "approve",
			Timeout:    10 * time.Second,
			LedgerPath: LedgerPathIn(filepath.Join(dir, "state")),
		},
	}
}

// completeAndWait is Complete plus its background cleanup.
func completeAndWait(e *Engine, ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
	res, err := e.Complete(ctx, req)
	WaitCompleteCleanups()
	return res, err
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func lines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Fields(string(raw))
}

func ledgerIDs(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lf ledgerFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range lf.Entries {
		ids = append(ids, e.ID)
	}
	sort.Strings(ids)
	return ids
}

// cleanScript writes a stand-in cleanup CLI: it appends its last argument
// to dir/cleaned, prints out and exits with code.
func cleanScript(t *testing.T, dir, name, out string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	body := "#!/bin/sh\nfor a; do last=$a; done\necho \"$last\" >> '" + filepath.Join(dir, "cleaned") + "'\necho '" + out + "'\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCompleteIsHermetic(t *testing.T) {
	dir := t.TempDir()
	cfg := completeConfig(dir)
	e := testEngine(t, cfg, "goose", dir)
	res, err := completeAndWait(e, context.Background(), provider.CompleteRequest{System: "TITLE-SYSTEM", Prompt: "title this complete-json"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != `{"ok": true}` {
		t.Fatalf("text %q: want the agent text alone, thought chunks excluded", res.Text)
	}
	if res.Usage.InputTokens != 20 || res.Usage.OutputTokens != 10 {
		t.Fatalf("usage %+v: want the prompt response's", res.Usage)
	}

	cwd := readFile(t, filepath.Join(dir, "new-cwd"))
	if !strings.HasPrefix(filepath.Base(cwd), "mads-complete-") {
		t.Fatalf("session cwd %q: want a mads-complete- scratch dir", cwd)
	}
	wd, _ := filepath.EvalSymlinks(readFile(t, filepath.Join(dir, "new-wd")))
	if real, _ := filepath.EvalSymlinks(cwd); wd != real && wd != cwd {
		t.Fatalf("process cwd %q, session cwd %q: want the same scratch dir", wd, cwd)
	}
	if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch dir %s still exists after the call", cwd)
	}
	if mcp := readFile(t, filepath.Join(dir, "new-mcp")); mcp != "[]" {
		t.Fatalf("mcpServers %s: want none", mcp)
	}
	if mode := readFile(t, filepath.Join(dir, "last-mode")); mode != "approve" {
		t.Fatalf("mode %q: want the most-asking mode", mode)
	}
	sys := readFile(t, filepath.Join(dir, "last-sysprompt"))
	if sys != "TITLE-SYSTEM\n\n"+CompleteGuard {
		t.Fatalf("system prompt %q: want req.System then the guard", sys)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 || !strings.HasPrefix(got[0], "sess_") {
		t.Fatalf("session/delete ids %v: want exactly the call's own session", got)
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v after a clean call: want empty", ids)
	}
}

func TestCompleteModelAndFirstSendPrefix(t *testing.T) {
	dir := t.TempDir()
	cfg := completeConfig(dir)
	cfg.SystemPrompt = SystemPromptStrategy{} // FirstSendPrefix (hermes, kiro)
	cfg.Complete.WrapSystem = func(s string) string { return "<wrap>" + s + "</wrap>" }
	e := testEngine(t, cfg, "goose", dir)
	res, err := completeAndWait(e, context.Background(), provider.CompleteRequest{System: "SYS", Prompt: "which model", Model: "fake-alt"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "model: fake-alt" {
		t.Fatalf("text %q: want req.Model selected", res.Text)
	}
	prompt := readFile(t, filepath.Join(dir, "last-prompt"))
	if want := "<wrap>SYS\n\n" + CompleteGuard + "</wrap>\n\nwhich model"; prompt != want {
		t.Fatalf("first send %q, want %q", prompt, want)
	}
}

func TestCompleteSystemGuardOnlyWithoutSystem(t *testing.T) {
	dir := t.TempDir()
	e := testEngine(t, completeConfig(dir), "goose", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	if sys := readFile(t, filepath.Join(dir, "last-sysprompt")); sys != CompleteGuard {
		t.Fatalf("system prompt %q: want the guard alone", sys)
	}
}

func toolUse(t *testing.T, err error) *provider.CompleteToolUseError {
	t.Helper()
	var tu *provider.CompleteToolUseError
	if !errors.As(err, &tu) || !errors.Is(err, provider.ErrCompleteToolUse) {
		t.Fatalf("err %v: want a CompleteToolUseError", err)
	}
	return tu
}

func TestCompleteStopsOnUnaskedTool(t *testing.T) {
	for _, tc := range []struct {
		name, prompt string
		unasked      []string
		tool         string
	}{
		{"announced running", "complete-unasked-read", nil, "read_file: a.go"},
		{"unasked class", "complete-unasked-class", []string{"read", "execute"}, "terminal: ls"},
		{"started without an ask", "complete-unasked-update", nil, "mystery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := completeConfig(dir)
			cfg.ToolIdentity = ToolIdentity{Mode: ToolIdentityKindBased}
			cfg.SystemPrompt = SystemPromptStrategy{}
			cfg.Complete.UnaskedClasses = tc.unasked
			e := testEngine(t, cfg, "selector", dir)
			start := time.Now()
			_, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: tc.prompt})
			tu := toolUse(t, err)
			if tu.Refused || tu.Tool != tc.tool {
				t.Fatalf("%+v: want Tool %q, Refused false", tu, tc.tool)
			}
			// The fake holds the turn 3 s unless cancelled.
			if d := time.Since(start); d > 2500*time.Millisecond {
				t.Fatalf("took %s: want an immediate stop", d)
			}
		})
	}
}

func TestCompleteRefusals(t *testing.T) {
	t.Run("one refusal then a good answer", func(t *testing.T) {
		dir := t.TempDir()
		e := testEngine(t, completeConfig(dir), "goose", dir)
		res, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-ask-1"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Text != `{"ok": true}` {
			t.Fatalf("text %q", res.Text)
		}
		if got := readFile(t, filepath.Join(dir, "asks-cancelled")); got != "false" {
			t.Fatalf("cancelled %s after one refusal: want the turn left to answer", got)
		}
	})
	t.Run("second refusal stops", func(t *testing.T) {
		dir := t.TempDir()
		e := testEngine(t, completeConfig(dir), "goose", dir)
		_, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-ask-3"})
		tu := toolUse(t, err)
		if !tu.Refused || tu.Tool != "shell" {
			t.Fatalf("%+v: want shell, Refused", tu)
		}
		if got := readFile(t, filepath.Join(dir, "asks-cancelled")); got != "true" {
			t.Fatalf("cancelled %s: want session/cancel after the second refusal", got)
		}
	})
	t.Run("knob 1 stops at the first", func(t *testing.T) {
		dir := t.TempDir()
		cfg := completeConfig(dir)
		cfg.Complete.CancelAfterRefusals = 1
		e := testEngine(t, cfg, "goose", dir)
		_, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-ask-1"})
		if tu := toolUse(t, err); !tu.Refused {
			t.Fatalf("%+v: want Refused", tu)
		}
	})
	t.Run("ask under a synthetic id is not unasked", func(t *testing.T) {
		// hermes: the refused call's failed update must count as asked.
		dir := t.TempDir()
		cfg := completeConfig(dir)
		cfg.ToolIdentity = ToolIdentity{Mode: ToolIdentityKindBased}
		cfg.SystemPrompt = SystemPromptStrategy{}
		e := testEngine(t, cfg, "selector", dir)
		res, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-ask-synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Text != `{"ok": true}` {
			t.Fatalf("text %q", res.Text)
		}
	})
}

func TestCompleteTimeout(t *testing.T) {
	dir := t.TempDir()
	cfg := completeConfig(dir)
	cfg.Complete.Timeout = 300 * time.Millisecond
	e := testEngine(t, cfg, "goose", dir)
	start := time.Now()
	_, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "slow"})
	if err == nil || errors.Is(err, provider.ErrCompleteToolUse) || !strings.Contains(err.Error(), "no reply within") {
		t.Fatalf("err %v: want a plain timeout error", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s", d)
	}
	// The timed-out call's session is still cleaned up.
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 {
		t.Fatalf("deleted %v: want the call's session", got)
	}
}

// commandConfig is a binding without session/delete whose cleanup is a
// CLI (agy, hermes).
func commandConfig(dir, script string) Config {
	return Config{
		Complete: CompleteConfig{
			Mode:       "vendor-safe",
			Timeout:    10 * time.Second,
			LedgerPath: LedgerPathIn(filepath.Join(dir, "state")),
			Cleanup: CompleteCleanup{
				Command: func(id string) []string { return []string{script, "clean", "--yes", id} },
				Gone:    func(out string) bool { return strings.Contains(out, "not found") },
			},
		},
	}
}

func TestCompleteCleanupCommand(t *testing.T) {
	dir := t.TempDir()
	cfg := commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted 1", 0))
	e := testEngine(t, cfg, "synthetic", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	got := lines(filepath.Join(dir, "cleaned"))
	if len(got) != 1 || !strings.HasPrefix(got[0], "sess_") {
		t.Fatalf("cleaned %v: want the call's own session, once", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "deleted")); err == nil {
		t.Fatal("session/delete sent to an agent that doesn't advertise it")
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v", ids)
	}
}

func TestCompleteCleanupAlreadyGoneIsSuccess(t *testing.T) {
	dir := t.TempDir()
	cfg := commandConfig(dir, cleanScript(t, dir, "clean-gone", "conversation not found", 1))
	e := testEngine(t, cfg, "synthetic", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v: an already-gone id is cleaned", ids)
	}
}

func TestCompleteLedgerRetryAfterCrash(t *testing.T) {
	dir := t.TempDir()
	led := LedgerPathIn(filepath.Join(dir, "state"))

	// A call whose agent dies mid-turn, and whose cleanup then fails: the
	// id stays ledgered.
	failing := testEngine(t, commandConfig(dir, cleanScript(t, dir, "clean-fail", "boom", 2)), "synthetic", dir)
	if _, err := completeAndWait(failing, context.Background(), provider.CompleteRequest{Prompt: "crash"}); err == nil {
		t.Fatal("want the crash's error")
	}
	leaked := ledgerIDs(t, led)
	if len(leaked) != 1 || !strings.HasPrefix(leaked[0], "sess_") {
		t.Fatalf("ledger %v: want the crashed call's id", leaked)
	}

	// Plus the leftovers of a mads process that crashed outright, and an
	// entry a live process wrote a moment ago (its call may be running).
	if err := (ledger{path: led}).update(func(es []ledgerEntry) []ledgerEntry {
		return append(es,
			ledgerEntry{Cwd: "/tmp/mads-complete-dead", ID: "dead-proc-1", PID: 0, Created: time.Now().Add(-time.Hour)},
			ledgerEntry{Cwd: "/tmp/mads-complete-live", ID: "live-other-1", PID: os.Getppid(), Created: time.Now()},
		)
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, "cleaned"))

	ok := testEngine(t, commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted", 0)), "synthetic", dir)
	if _, err := completeAndWait(ok, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	cleaned := lines(filepath.Join(dir, "cleaned"))
	sort.Strings(cleaned)
	if len(cleaned) != 3 {
		t.Fatalf("cleaned %v: want the leaked id, the dead process's and this call's", cleaned)
	}
	for _, id := range cleaned {
		if id == "live-other-1" {
			t.Fatal("swept an entry a live process owns")
		}
	}
	if cleaned[0] != "dead-proc-1" || cleaned[1] != leaked[0] {
		t.Fatalf("cleaned %v", cleaned)
	}
	if ids := ledgerIDs(t, led); len(ids) != 1 || ids[0] != "live-other-1" {
		t.Fatalf("ledger %v: want only the live process's entry left", ids)
	}
}

func TestCompleteNeverCleansIDsOutsideTheLedger(t *testing.T) {
	dir := t.TempDir()
	cfg := commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted", 0))
	e := testEngine(t, cfg, "synthetic", dir)
	for i := 0; i < 2; i++ {
		if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
			t.Fatal(err)
		}
	}
	cleaned := lines(filepath.Join(dir, "cleaned"))
	if len(cleaned) != 2 || cleaned[0] == cleaned[1] {
		t.Fatalf("cleaned %v: want each call's own id, once each", cleaned)
	}
	for _, id := range cleaned {
		if !strings.HasPrefix(id, "sess_") {
			t.Fatalf("cleaned %q, an id no call created", id)
		}
	}
}

func TestCompleteCleanupRefusesUnsafeIDs(t *testing.T) {
	dir := t.TempDir()
	cfg := commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted", 0))
	e := New(cfg)
	for _, id := range []string{"", "--all", "-y", "a b", "*", "../x", "a/b"} {
		if err := e.cleanup(id); err == nil {
			t.Errorf("cleanup(%q) ran", id)
		}
	}
	if got := lines(filepath.Join(dir, "cleaned")); len(got) != 0 {
		t.Fatalf("script ran for %v", got)
	}
}

func TestCompleteLedgerDropsAfterMaxAttempts(t *testing.T) {
	l := ledger{path: LedgerPathIn(t.TempDir())}
	if err := l.add(ledgerEntry{Cwd: "/tmp/x", ID: "x"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < ledgerMaxAttempts; i++ {
		if ids := ledgerIDs(t, l.path); len(ids) != 1 {
			t.Fatalf("attempt %d: ledger %v", i, ids)
		}
		_ = l.failed("/tmp/x")
	}
	if ids := ledgerIDs(t, l.path); len(ids) != 0 {
		t.Fatalf("ledger %v after %d failures: want dropped", ids, ledgerMaxAttempts)
	}
}

func TestCompleteWithoutDeleteSettlesTheLedger(t *testing.T) {
	// kiro-cli's shape: no session/delete (-32601), no command — the
	// session stays, and the entry isn't retried forever.
	dir := t.TempDir()
	cfg := completeConfig(dir)
	cfg.SystemPrompt = SystemPromptStrategy{}
	cfg.ModelConfigOptionID = ""
	cfg.Complete.Mode = ""
	e := testEngine(t, cfg, "bare", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 {
		t.Fatalf("deleted %v: want one try of session/delete", got)
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v: a -32601 delete settles the entry", ids)
	}
	if mode := readFile(t, filepath.Join(dir, "last-mode")); mode != "auto" {
		t.Fatalf("mode %q: want no mode call (the profile's first mode)", mode)
	}
}

func TestSweepCompletionsDeletesFromAFreshProcess(t *testing.T) {
	dir := t.TempDir()
	cfg := completeConfig(dir)
	e := testEngine(t, cfg, "goose", dir)
	if err := (ledger{path: cfg.Complete.LedgerPath}).add(ledgerEntry{Cwd: "/tmp/mads-complete-old", ID: "sess_old"}); err != nil {
		t.Fatal(err)
	}
	// An entry this process wrote, no call owning it: a leftover.
	e.SweepCompletions(context.Background())
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 || got[0] != "sess_old" {
		t.Fatalf("deleted %v: want the ledgered id", got)
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v", ids)
	}
}

func TestCompleteDeletesWhenDeleteIsUnadvertised(t *testing.T) {
	dir := t.TempDir()
	e := testEngine(t, completeConfig(dir), "goose-1.45", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 || !strings.HasPrefix(got[0], "sess_") {
		t.Fatalf("deleted %v: want the call's session", got)
	}
}

func TestCompleteCleansUpAPersistedSessionAfterSessionNewHangs(t *testing.T) {
	for _, tc := range []struct {
		name, profile string
		command       bool
	}{
		{"session/delete", "goose", false},
		{"cleanup command", "synthetic", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := completeConfig(dir)
			if tc.command {
				cfg = commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted", 0))
			}
			cfg.Complete.Timeout = 400 * time.Millisecond
			e := testEngine(t, cfg, tc.profile, dir, "MADS_FAKE_ACP_NEW_HANG=1")
			_, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"})
			if err == nil || !strings.Contains(err.Error(), "no reply within") {
				t.Fatalf("err %v: want the timeout", err)
			}
			listed := lines(filepath.Join(dir, "sessions"))
			if len(listed) != 2 {
				t.Fatalf("sessions %v", listed)
			}
			out := "deleted"
			if tc.command {
				out = "cleaned"
			}
			if got := lines(filepath.Join(dir, out)); len(got) != 1 || got[0] != listed[0] {
				t.Fatalf("%s %v: want %s, listed in the call's scratch dir", out, got, listed[0])
			}
			if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
				t.Fatalf("ledger %v", ids)
			}
		})
	}
}

func TestCompleteListByCwdSkipsOtherDirs(t *testing.T) {
	// Sessions the agent lists elsewhere are never touched.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sessions"), []byte("someone-else\t/home/user/repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := completeConfig(dir)
	cfg.Complete.Timeout = 400 * time.Millisecond
	e := testEngine(t, cfg, "goose", dir, "MADS_FAKE_ACP_NEW_HANG=1")
	_, _ = completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"})
	for _, id := range lines(filepath.Join(dir, "deleted")) {
		if id == "someone-else" {
			t.Fatal("deleted a session outside the call's scratch dir")
		}
	}
}

func TestUnpromptedLeavesNothingSkipsTheCleanupRun(t *testing.T) {
	// hermes: no row until the first prompt, and its CLI takes seconds —
	// a never-prompted session (discovery, a failed start) runs no cleanup.
	dir := t.TempDir()
	cfg := commandConfig(dir, cleanScript(t, dir, "clean-ok", "Deleted", 0))
	cfg.Complete.Cleanup.UnpromptedLeavesNothing = true
	cfg.ModelConfigOptionID = ""
	if _, err := testEngine(t, cfg, "dual", dir).DiscoverModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg.Complete.Mode = ""
	cfg.Complete.Timeout = 400 * time.Millisecond
	e := testEngine(t, cfg, "dual", dir, "MADS_FAKE_ACP_NEW_HANG=1")
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err == nil {
		t.Fatal("want the timeout")
	}
	if got := lines(filepath.Join(dir, "cleaned")); len(got) != 0 {
		t.Fatalf("cleaned %v: want no cleanup run for unprompted sessions", got)
	}
	if ids := ledgerIDs(t, cfg.Complete.LedgerPath); len(ids) != 0 {
		t.Fatalf("ledger %v", ids)
	}
	// A prompted one is cleaned.
	e = testEngine(t, cfg, "dual", dir)
	if _, err := completeAndWait(e, context.Background(), provider.CompleteRequest{Prompt: "complete-json"}); err != nil {
		t.Fatal(err)
	}
	if got := lines(filepath.Join(dir, "cleaned")); len(got) != 1 {
		t.Fatalf("cleaned %v", got)
	}
}
