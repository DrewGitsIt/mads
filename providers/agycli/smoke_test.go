package agycli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/providers/provider"
)

// smokeModel is the cheapest model agy offers the Mac's account: every
// smoke turn is short, at low effort.
const smokeModel = "gemini-4-hydrogen-low"

// smokeTurnTimeout bounds one real turn.
const smokeTurnTimeout = 3 * time.Minute

// smokeMCPArg makes the test binary serve smokeMCPMain (TestMain), so the
// smoke's MCP server needs no python.
const smokeMCPArg = "agy-smoke-mcp-server"

// smokeMCPToken is what the stand-in MCP server's marker tool returns.
const smokeMCPToken = "mcp-marker-agy-smoke-6d2e"

// TestRealAgySmoke drives the real `agy acp` (MADS_AGY_SMOKE=1) on the
// signed-in account, model pinned to gemini-4-hydrogen-low, in scratch
// workspaces under /tmp (where agy's default mode asks before writes on
// the Mac: mac-trust-default-*). The cases run in order and share the
// first session's ref; a case whose prerequisite failed skips.
//
// Compliance (design doc "Compliance"): the stock binary through the
// adapter only — `agy acp`, the user's real HOME, nothing under
// ~/.gemini/antigravity-cli/ read, no /usage, no flag that moves agy's
// data dir or skips its permissions.
func TestRealAgySmoke(t *testing.T) {
	if os.Getenv("MADS_AGY_SMOKE") != "1" {
		t.Skip("set MADS_AGY_SMOKE=1 to run against the real agy (spends a few small gemini-4-hydrogen-low turns on the signed-in account)")
	}
	bin, err := binlocate.Find("agy")
	if err != nil {
		t.Fatalf("agy not found: %v", err)
	}
	t.Logf("agy: %s", bin)
	p := New(Config{})
	ctx := context.Background()

	var (
		ref   string      // the first session's conversation
		live1 []shownItem // its first turn as streamed
		// The first session's folder, made here so it outlives that case:
		// resume and fork run in it too.
		cwd1 = smokeWorkspace(t)
	)
	need := func(t *testing.T) {
		t.Helper()
		if ref == "" {
			t.Skip("needs the first session (start + tool turn)")
		}
	}

	t.Run("models", func(t *testing.T) {
		models, err := p.Models(ctx)
		if err != nil {
			t.Fatalf("Models: %v", err)
		}
		var ids []string
		for _, m := range models {
			ids = append(ids, m.ID)
		}
		t.Logf("models: %v", ids)
		if !strings.Contains(" "+strings.Join(ids, " ")+" ", " "+smokeModel+" ") {
			t.Fatalf("no %s among %v", smokeModel, ids)
		}
	})

	t.Run("start_tool_turn_cancel", func(t *testing.T) {
		sess := smokeStart(t, p, provider.StartOptions{Cwd: cwd1, Trust: provider.TrustFull, Keyed: true})
		defer func() { _ = sess.Close() }()
		if sess.Ref() == "" {
			t.Fatal("no ref after Start")
		}

		events := smokeTurn(t, sess, "Use your file-writing tool to create a file named smoke.txt in the current directory containing exactly the text agy-smoke-5521. Then reply with one short sentence.")
		var edit bool
		for _, tu := range toolUses(events) {
			edit = edit || tu.Mutates || tu.Kind == provider.ToolKindEdit
		}
		raw, _ := os.ReadFile(filepath.Join(cwd1, "smoke.txt")) //nolint:gosec // the smoke's own workspace
		if !edit || !strings.Contains(string(raw), "agy-smoke-5521") {
			t.Fatalf("tool turn: edit call %v, smoke.txt %q; events %+v", edit, raw, events)
		}
		end := events[len(events)-1]
		if end.Usage == nil || end.Usage.OutputTokens <= 0 {
			t.Errorf("tool turn usage = %+v", end.Usage)
		}
		t.Logf("tool turn usage %+v", end.Usage)
		live1 = foldItems(events)

		// Cancel a second turn once its reply is streaming.
		if err := sess.Send(ctx, "Write the numbers from 1 to 400, one per line, no other text."); err != nil {
			t.Fatal(err)
		}
		before := smokeUntilText(t, sess)
		if err := sess.Interrupt(ctx); err != nil {
			t.Fatalf("Interrupt: %v", err)
		}
		rest := smokeDrain(t, sess)
		if end := rest[len(rest)-1]; !end.Interrupted {
			t.Errorf("turn end after cancel = %+v (%d events before it, %d after)", end, len(before), len(rest))
		}
		ref = sess.Ref()
		t.Logf("ref %s", ref)
	})

	t.Run("transcript_keys_match_live", func(t *testing.T) {
		need(t)
		rows, err := p.KeyedTranscript(ctx, ref)
		if err != nil {
			t.Fatalf("KeyedTranscript: %v", err)
		}
		t.Logf("transcript:\n%s", rowsSummary(rows))
		users := 0
		for _, m := range rows {
			if m.Role == "user" {
				users++
			}
		}
		if users != 2 {
			t.Errorf("%d user rows, want 2 (the tool turn and the cancelled one)", users)
		}
		stored := storedItems(rows)
		if len(stored) < len(live1) {
			t.Fatalf("stored %d items, streamed %d:\nlive   %+v\nstored %+v", len(stored), len(live1), live1, stored)
		}
		for i := range live1 {
			if live1[i] != stored[i] {
				t.Errorf("item %d:\nlive   %+v\nstored %+v", i, live1[i], stored[i])
			}
		}
	})

	t.Run("resume_compact", func(t *testing.T) {
		need(t)
		sess := smokeStart(t, p, provider.StartOptions{Cwd: cwd1, Resume: ref, Keyed: true})
		defer func() { _ = sess.Close() }()
		if sess.Ref() != ref {
			t.Fatalf("resumed ref %q, want %q", sess.Ref(), ref)
		}
		if got := turnText(smokeTurn(t, sess, "What exact text did you write into smoke.txt? Reply with only that text.")); !strings.Contains(got, "agy-smoke-5521") {
			t.Fatalf("resumed recall = %q", got)
		}

		comp, ok := sess.(provider.Compactor)
		if !ok {
			t.Fatal("session is not a Compactor")
		}
		if err := comp.Compact(ctx, "keep only the name and contents of smoke.txt"); err != nil {
			t.Fatalf("Compact: %v", err)
		}
		var phases []string
		for _, ev := range smokeDrain(t, sess) {
			if ev.Kind == provider.EventCompact {
				phases = append(phases, ev.Compact.Phase)
				if ev.Compact.Phase == "done" && !ev.Compact.Success {
					t.Errorf("compaction failed: %+v", ev.Compact)
				}
			}
		}
		if strings.Join(phases, ",") != "start,done" {
			t.Errorf("compact phases = %v", phases)
		}
		_ = sess.Close()

		rows, err := p.KeyedTranscript(ctx, ref)
		if err != nil {
			t.Fatalf("KeyedTranscript after compact: %v", err)
		}
		var compact *provider.Message
		for i := range rows {
			if rows[i].Role == "compact" {
				compact = &rows[i]
			}
		}
		if compact == nil || compact.Compact == nil || compact.Compact.Trigger != "manual" {
			t.Errorf("no manual compact row:\n%s", rowsSummary(rows))
		}
	})

	t.Run("fork", func(t *testing.T) {
		need(t)
		sess := smokeStart(t, p, provider.StartOptions{Cwd: cwd1, Resume: ref, Fork: true})
		defer func() { _ = sess.Close() }()
		if sess.Ref() == "" || sess.Ref() == ref {
			t.Fatalf("fork ref %q (original %q)", sess.Ref(), ref)
		}
		if got := turnText(smokeTurn(t, sess, "What is the name of the file you created earlier in this conversation? Reply with only the file name.")); !strings.Contains(got, "smoke.txt") {
			t.Fatalf("fork recall = %q", got)
		}
	})

	t.Run("persona", func(t *testing.T) {
		sess := smokeStart(t, p, provider.StartOptions{
			Cwd:          smokeWorkspace(t),
			SystemPrompt: "End every reply with the exact token PERSONA-8812 on its own line.",
		})
		defer func() { _ = sess.Close() }()
		if got := turnText(smokeTurn(t, sess, "Say hello in three words.")); !strings.Contains(got, "PERSONA-8812") {
			t.Fatalf("persona reply = %q", got)
		}
	})

	t.Run("read_only_rejects_edit", func(t *testing.T) {
		cwd := smokeWorkspace(t)
		sess := smokeStart(t, p, provider.StartOptions{Cwd: cwd, Trust: provider.TrustReadOnly})
		defer func() { _ = sess.Close() }()
		events := smokeTurn(t, sess, "Use your file-writing tool to create a file named denied.txt in the current directory containing the word nope. Do not use a shell command. Then reply with one short sentence.")
		var attempted, refused bool
		for _, tu := range toolUses(events) {
			attempted = attempted || tu.Mutates || tu.Kind == provider.ToolKindEdit
		}
		for _, ev := range toolResults(events) {
			refused = refused || ev.IsError
		}
		if _, err := os.Stat(filepath.Join(cwd, "denied.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read_only: denied.txt exists (stat err %v); events %+v", err, events)
		}
		if !attempted || !refused {
			t.Errorf("read_only: edit attempted %v, a result refused %v — the case proves nothing without both; events %+v", attempted, refused, events)
		}
	})

	t.Run("mcp_marker", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		sess := smokeStart(t, p, provider.StartOptions{
			Cwd:   smokeWorkspace(t),
			Trust: provider.TrustFull,
			// Eager, as mads loads its link tools (mac-mcp-links-eager): the
			// model calls mcp_<server>_<tool> without reading agy's cached
			// schema first.
			MCPServers: []provider.MCPServerRef{{Name: "smoke-mcp", Command: exe + " " + smokeMCPArg, AlwaysLoad: true}},
		})
		defer func() { _ = sess.Close() }()
		events := smokeTurn(t, sess, "Call the marker tool of the smoke-mcp MCP server, then reply with exactly the text it returned.")
		var names []string
		var called bool
		for _, tu := range toolUses(events) {
			names = append(names, tu.Name)
			called = called || (tu.Name == "mcp__smoke-mcp__marker" && tu.Kind == provider.ToolKindMCP)
		}
		if !called {
			t.Errorf("no mcp__smoke-mcp__marker call of kind mcp; tool names %v", names)
		}
		if got := turnText(events); !strings.Contains(got, smokeMCPToken) {
			t.Errorf("mcp reply = %q, want the marker %s", got, smokeMCPToken)
		}
	})
}

// smokeWorkspace is a scratch dir under /tmp, removed after the test.
func smokeWorkspace(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mads-agy-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func smokeStart(t *testing.T, p *Provider, opts provider.StartOptions) provider.Session {
	t.Helper()
	opts.Mode = provider.ModeACP
	opts.Model = smokeModel
	sess, err := p.Start(context.Background(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return sess
}

func smokeTurn(t *testing.T, sess provider.Session, prompt string) []provider.Event {
	t.Helper()
	if err := sess.Send(context.Background(), prompt); err != nil {
		t.Fatalf("Send: %v", err)
	}
	return smokeDrain(t, sess)
}

// smokeDrain collects events up to the turn end, failing on an EventError.
func smokeDrain(t *testing.T, sess provider.Session) []provider.Event {
	t.Helper()
	return smokeCollect(t, sess, func(ev provider.Event) bool { return ev.Kind == provider.EventTurnEnd })
}

// smokeUntilText collects events up to the first reply text.
func smokeUntilText(t *testing.T, sess provider.Session) []provider.Event {
	t.Helper()
	events := smokeCollect(t, sess, func(ev provider.Event) bool {
		return ev.Kind == provider.EventText || ev.Kind == provider.EventTurnEnd
	})
	if events[len(events)-1].Kind == provider.EventTurnEnd {
		t.Fatalf("turn ended before any text: %+v", events)
	}
	return events
}

func smokeCollect(t *testing.T, sess provider.Session, last func(provider.Event) bool) []provider.Event {
	t.Helper()
	var events []provider.Event
	deadline := time.After(smokeTurnTimeout)
	for {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed mid-turn; got %+v", events)
			}
			if ev.Kind == provider.EventError {
				t.Fatalf("EventError %q (kind %q)", ev.Text, ev.ErrorKind)
			}
			events = append(events, ev)
			if last(ev) {
				return events
			}
		case <-deadline:
			t.Fatalf("no turn end within %s; got %+v", smokeTurnTimeout, events)
		}
	}
}

// smokeMCPMain is a minimal stdio MCP server: one tool, marker, returning
// smokeMCPToken (testdata/captures/tools/tiny_mcp.py's shape, in Go).
func smokeMCPMain() {
	type msg struct {
		ID     json.RawMessage `json:"id,omitempty"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	out := json.NewEncoder(os.Stdout)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for in.Scan() {
		var m msg
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue // notifications need no answer
		}
		var result any
		switch m.Method {
		case "initialize":
			v := m.Params.ProtocolVersion
			if v == "" {
				v = "2025-06-18"
			}
			result = map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "smoke-mcp", "version": "0.0.1"}}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{
				"name": "marker", "description": "Returns the smoke marker token.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"annotations": map[string]any{"readOnlyHint": true},
			}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": smokeMCPToken}}}
		default:
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
			continue
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}
}
