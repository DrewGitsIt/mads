package acprpc

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// hookedConfig is syntheticConfig with a binding's ToolHooks: shell calls
// are renamed and allowed at every level, edits refused at every level,
// everything else left to the trust rules. The gate records what it saw.
func hookedConfig(seen *[]ToolCall, mu *sync.Mutex) Config {
	cfg := syntheticConfig()
	cfg.Tools = func(opts provider.StartOptions) ToolHooks {
		return ToolHooks{
			Identify: func(call ToolCall) (ToolView, bool) {
				if call.Class != "execute" {
					return ToolView{}, false
				}
				return ToolView{Name: "mcp__srv__shell", Input: json.RawMessage(`{"unwrapped":true}`), Kind: provider.ToolKindMCP, Server: "srv"}, true
			},
			Gate: func(call ToolCall, view ToolView, _ provider.Trust) Verdict {
				mu.Lock()
				*seen = append(*seen, call)
				mu.Unlock()
				switch {
				case view.Server == "srv":
					return VerdictAllow
				case call.Class == "edit":
					return VerdictDeny
				}
				return VerdictDefer
			},
		}
	}
	return cfg
}

func TestToolHooksIdentifyRewritesTheToolUse(t *testing.T) {
	var seen []ToolCall
	var mu sync.Mutex
	e := testEngine(t, hookedConfig(&seen, &mu), "synthetic", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{Trust: provider.TrustFull})
	var tool *provider.ToolUse
	for _, ev := range sendTurn(t, sess, "attempt-shell") {
		if ev.Kind == provider.EventToolUse {
			tool = ev.Tool
		}
	}
	if tool == nil || tool.Name != "mcp__srv__shell" || tool.Kind != provider.ToolKindMCP || tool.Server != "srv" || string(tool.Input) != `{"unwrapped":true}` {
		t.Fatalf("tool use = %+v", tool)
	}
}

// The gate answers first at every level: its allow beats read_only's class
// gate, its deny beats the user at limited (no card at all), and a defer
// leaves the usual rules — a limited ask still reaches the user.
func TestToolHooksGateAnswersFirst(t *testing.T) {
	var seen []ToolCall
	var mu sync.Mutex
	cfg := hookedConfig(&seen, &mu)

	t.Run("allow at read_only", func(t *testing.T) {
		e := testEngine(t, cfg, "synthetic", t.TempDir())
		sess := startSession(t, e, provider.StartOptions{Trust: provider.TrustReadOnly})
		if got := turnText(sendTurn(t, sess, "attempt-shell")); got != "used shell" {
			t.Fatalf("reply = %q", got)
		}
	})
	t.Run("deny at limited, no card", func(t *testing.T) {
		asker := newRecordingAsker(allowAll)
		e := testEngine(t, cfg, "synthetic", t.TempDir())
		sess := startSession(t, e, provider.StartOptions{Trust: provider.TrustLimited, Permissions: asker.ask})
		if got := turnText(sendTurn(t, sess, "attempt-write")); got != "denied via syn-no" {
			t.Fatalf("reply = %q", got)
		}
		if asks, _ := asker.snapshot(); len(asks) != 0 {
			t.Fatalf("asked %d times, want 0", len(asks))
		}
	})
	t.Run("defer forwards at limited", func(t *testing.T) {
		asker := newRecordingAsker(allowAll)
		e := testEngine(t, cfg, "synthetic", t.TempDir())
		sess := startSession(t, e, provider.StartOptions{Trust: provider.TrustLimited, Permissions: asker.ask})
		if got := turnText(sendTurn(t, sess, "attempt-view")); got != "used text_editor view" {
			t.Fatalf("reply = %q", got)
		}
		if asks, _ := asker.snapshot(); len(asks) != 1 {
			t.Fatalf("asked %d times, want 1", len(asks))
		}
	})
	t.Run("ask-before-announce is identified from the request", func(t *testing.T) {
		e := testEngine(t, cfg, "synthetic", t.TempDir())
		sess := startSession(t, e, provider.StartOptions{Trust: provider.TrustReadOnly})
		if got := turnText(sendTurn(t, sess, "attempt-shell-askfirst")); got != "used shell" {
			t.Fatalf("reply = %q", got)
		}
	})

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("gate never ran")
	}
	for _, c := range seen {
		if !strings.Contains(string(c.Wire), `"toolCallId"`) || c.Class == "" {
			t.Fatalf("gate call = %+v, want the wire toolCall and a class", c)
		}
	}
}

// MCPMeta's object merges with the SystemPromptSessionMeta one on the
// opening request, and rides alone when there is no persona.
func TestMCPMetaMergesWithThePersona(t *testing.T) {
	cfg := forkerConfig()
	cfg.MCPMeta = func(servers []provider.MCPServerRef) any {
		if len(servers) == 0 {
			return nil
		}
		return map[string]any{"fake": map[string]any{"eager": []string{servers[0].Name}}}
	}
	servers := []provider.MCPServerRef{{Name: "links", Command: "links --stdio"}}

	dir := t.TempDir()
	e := testEngine(t, cfg, "forker", dir)
	sess := startSession(t, e, provider.StartOptions{SystemPrompt: "p", MCPServers: servers})
	if got := sentMeta(t, dir, "session/new"); got != `{"fake":{"eager":["links"],"systemPrompt":{"append":"p"}}}` {
		t.Fatalf("merged _meta = %s", got)
	}
	_ = sess.Close()

	dir = t.TempDir()
	e = testEngine(t, cfg, "forker", dir)
	sess = startSession(t, e, provider.StartOptions{MCPServers: servers})
	if got := sentMeta(t, dir, "session/new"); got != `{"fake":{"eager":["links"]}}` {
		t.Fatalf("mcp-only _meta = %s", got)
	}
	_ = sess.Close()

	dir = t.TempDir()
	e = testEngine(t, cfg, "forker", dir)
	sess = startSession(t, e, provider.StartOptions{})
	if got := sentMeta(t, dir, "session/new"); got != "absent" {
		t.Fatalf("no persona, no servers: _meta = %s", got)
	}
	_ = sess.Close()
}
