package agycli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/drewkidwell/mads/providers/conformance"
	"github.com/drewkidwell/mads/providers/provider"
)

func TestToolIntentResolverConformance(t *testing.T) {
	conformance.CheckToolIntents(t, New(Config{}))
	m := New(Config{}).ToolIntentMap()
	// agy's internal names and the ones ACP shows both resolve.
	for intent, names := range map[provider.ToolIntent][]string{
		provider.ToolIntentWrite: {"write_to_file", "write_file"},
		provider.ToolIntentRead:  {"view_file", "read_file"},
		provider.ToolIntentShell: {"run_command"},
		provider.ToolIntentMCP:   {"call_mcp_tool"},
	} {
		for _, n := range names {
			if !slices.Contains(m[intent], n) {
				t.Errorf("%s does not list %s: %v", intent, n, m[intent])
			}
		}
	}
	if _, ok := m[provider.ToolIntentSkill]; ok {
		t.Error("skill is prompt text in agy, not a tool")
	}
}

// askLog is an asker recording each ask's tool, answering allow.
type askLog struct {
	mu    sync.Mutex
	tools []string
	asks  []provider.PermissionAsk
}

func (a *askLog) ask(_ context.Context, ask provider.PermissionAsk) provider.PermissionDecision {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tools = append(a.tools, ask.Tool)
	a.asks = append(a.asks, ask)
	return provider.PermissionDecision{Allow: true}
}

func (a *askLog) snapshot() []provider.PermissionAsk {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]provider.PermissionAsk(nil), a.asks...)
}

// A persona's tool intents hold at full, where nothing else stops a call:
// the gate refuses by the ACP kind.
func TestPersonaToolIntentsAtFull(t *testing.T) {
	cases := []struct {
		name           string
		intents        provider.ToolIntents
		write, command string
	}{
		{"no stance", provider.ToolIntents{}, "ran write_file", "ran run_command"},
		{"shell denied", provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentShell}}, "ran write_file", "denied run_command"},
		{"write denied", provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentWrite}}, "denied write_file", "ran run_command"},
		{"edit denied", provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentEdit}}, "denied write_file", "ran run_command"},
		{"reviewer allowlist", provider.ToolIntents{Allowed: []provider.ToolIntent{provider.ToolIntentRead, provider.ToolIntentSearch}}, "denied write_file", "denied run_command"},
		{"allowlist with shell", provider.ToolIntents{Allowed: []provider.ToolIntent{provider.ToolIntentRead, provider.ToolIntentShell}}, "denied write_file", "ran run_command"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, ToolIntents: tc.intents})
			if got := turnText(sendTurn(t, sess, "attempt-write")); got != tc.write {
				t.Errorf("write: %q, want %q", got, tc.write)
			}
			if got := turnText(sendTurn(t, sess, "attempt-command")); got != tc.command {
				t.Errorf("command: %q, want %q", got, tc.command)
			}
		})
	}
}

// agy's web tools are the fetch intent whatever ACP kind they carry:
// search_web arrives as kind search (mac-default-search-web.jsonl), so a
// persona denying fetch refuses it and one denying search doesn't, while
// the local search tools stay search. Real agy runs search_web unasked at
// every level; the fake is made to ask so the gate sees the call.
func TestWebToolsAreFetch(t *testing.T) {
	deny := func(i provider.ToolIntent) provider.ToolIntents {
		return provider.ToolIntents{Denied: []provider.ToolIntent{i}}
	}
	cases := []struct {
		name, tool, kind string
		intents          provider.ToolIntents
		want             string
	}{
		{"search_web, fetch denied", "search_web", "search", deny(provider.ToolIntentFetch), "denied search_web"},
		{"search_web, search denied", "search_web", "search", deny(provider.ToolIntentSearch), "ran search_web"},
		{"search_web, allowlist without fetch", "search_web", "search", provider.ToolIntents{Allowed: []provider.ToolIntent{provider.ToolIntentRead, provider.ToolIntentSearch}}, "denied search_web"},
		{"read_url_content, fetch denied", "read_url_content", "fetch", deny(provider.ToolIntentFetch), "denied read_url_content"},
		{"browser tool, fetch denied", "read_browser_page", "read", deny(provider.ToolIntentFetch), "denied read_browser_page"},
		{"browser_ family, fetch denied", "browser_subagent", "other", deny(provider.ToolIntentFetch), "denied browser_subagent"},
		{"grep_search, fetch denied", "grep_search", "search", deny(provider.ToolIntentFetch), "ran grep_search"},
		{"grep_search, search denied", "grep_search", "search", deny(provider.ToolIntentSearch), "denied grep_search"},
		{"find_by_name, search denied", "find_by_name", "search", deny(provider.ToolIntentSearch), "denied find_by_name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, ToolIntents: tc.intents})
			if got := turnText(sendTurn(t, sess, "attempt-asked "+tc.tool+" "+tc.kind)); got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}

// path_scope: an edit whose target leaves the allowlist is refused at every
// level agy asks at — at limited before any card — and one inside it goes
// on to the level's rules. Roots are relative to cwd or absolute, and both
// sides are compared as real paths (agy reports /tmp/… and /private/tmp/…).
func TestPathScope(t *testing.T) {
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "src", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(t.TempDir(), "link-to-src")
	if err := os.Symlink(filepath.Join(cwd, "src"), link); err != nil {
		t.Fatal(err)
	}
	escape := filepath.Join(cwd, "src", "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		roots  []string
		target string
		ok     bool
	}{
		{"relative root, new file inside", []string{"src"}, filepath.Join(cwd, "src", "pkg", "new.go"), true},
		{"relative target inside", []string{"src/"}, "src/a.go", true},
		{"the root itself", []string{"src"}, filepath.Join(cwd, "src"), true},
		{"sibling outside", []string{"src"}, filepath.Join(cwd, "README.md"), false},
		{"prefix is not containment", []string{"src"}, filepath.Join(cwd, "srcfoo", "a.go"), false},
		{"dot-dot out", []string{"src"}, filepath.Join(cwd, "src", "..", "x.go"), false},
		{"another dir", []string{"src"}, filepath.Join(outside, "x.go"), false},
		{"root through a symlink, target by real path", []string{link}, filepath.Join(cwd, "src", "a.go"), true},
		{"target through a symlink, root by real path", []string{"src"}, filepath.Join(link, "a.go"), true},
		{"symlink inside the root pointing out", []string{"src"}, filepath.Join(escape, "x.go"), false},
		{"absolute root", []string{outside}, filepath.Join(outside, "x.go"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, Cwd: cwd, PersonaAllowedPaths: tc.roots})
			want := "denied write_file"
			if tc.ok {
				want = "ran write_file"
			}
			if got := turnText(sendTurn(t, sess, "attempt-write-at "+tc.target)); got != want {
				t.Fatalf("%s: %q, want %q", tc.target, got, want)
			}
		})
	}

	t.Run("commands are not path-scoped", func(t *testing.T) {
		sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, Cwd: cwd, PersonaAllowedPaths: []string{"src"}})
		if got := turnText(sendTurn(t, sess, "attempt-command")); got != "ran run_command" {
			t.Fatalf("command: %q", got)
		}
	})
	t.Run("limited: out of scope refused without a card, in scope asked", func(t *testing.T) {
		asker := &askLog{}
		sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustLimited, Cwd: cwd, PersonaAllowedPaths: []string{"src"}, Permissions: asker.ask})
		if got := turnText(sendTurn(t, sess, "attempt-write-at "+filepath.Join(outside, "x.go"))); got != "denied write_file" {
			t.Fatalf("outside: %q", got)
		}
		if got := turnText(sendTurn(t, sess, "attempt-write-at "+filepath.Join(cwd, "src", "a.go"))); got != "ran write_file" {
			t.Fatalf("inside: %q", got)
		}
		if asks := asker.snapshot(); len(asks) != 1 {
			t.Fatalf("asked %d times, want 1 (the in-scope edit)", len(asks))
		}
	})
	t.Run("an edit with no target is refused", func(t *testing.T) {
		sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, Cwd: cwd, PersonaAllowedPaths: []string{"src"}})
		// attempt-write's fixed target, /tmp/fakeagy/probe.txt, is outside.
		if got := turnText(sendTurn(t, sess, "attempt-write")); got != "denied write_file" {
			t.Fatalf("got %q", got)
		}
	})
}

var linksServer = provider.MCPServerRef{Name: "mads-links", Command: "links --stdio", AlwaysLoad: true, Builtin: true}
var probeServer = provider.MCPServerRef{Name: "mads probe", Command: "probe --stdio"}

func toolUses(events []provider.Event) []*provider.ToolUse {
	var out []*provider.ToolUse
	for _, ev := range events {
		if ev.Kind == provider.EventToolUse {
			out = append(out, ev.Tool)
		}
	}
	return out
}

// Both of agy's MCP call shapes unwrap into mcp__<server>__<tool> with
// mads's server name and the tool's own arguments.
func TestMCPUnwrap(t *testing.T) {
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustFull, MCPServers: []provider.MCPServerRef{probeServer, linksServer}})
	for _, tc := range []struct{ prompt, name, server string }{
		{"attempt-mcp-lazy 0", "mcp__mads probe__echo", "mads probe"},
		{"attempt-mcp-lazy 1", "mcp__mads-links__echo", "mads-links"},
		{"attempt-mcp-eager 0", "mcp__mads probe__echo", "mads probe"},
		{"attempt-mcp-eager 1", "mcp__mads-links__echo", "mads-links"},
	} {
		uses := toolUses(sendTurn(t, sess, tc.prompt))
		if len(uses) != 1 {
			t.Fatalf("%s: %d tool uses", tc.prompt, len(uses))
		}
		u := uses[0]
		if u.Name != tc.name || u.Server != tc.server || u.Kind != provider.ToolKindMCP || string(u.Input) != `{"text":"hi"}` {
			t.Errorf("%s: tool use = name %q server %q kind %q input %s", tc.prompt, u.Name, u.Server, u.Kind, u.Input)
		}
	}
}

// mads's own server works at every level, read_only included; other
// servers follow the level's rules (read_only refuses, limited asks — with
// the unwrapped name — full allows); a persona denying mcp refuses them
// but not mads's own; a denied shell doesn't touch MCP calls although the
// lazy ones are kind execute.
func TestMCPGate(t *testing.T) {
	servers := []provider.MCPServerRef{probeServer, linksServer}
	cases := []struct {
		name    string
		trust   provider.Trust
		intents provider.ToolIntents
		probe   string // reply for the non-builtin server, lazy and eager
		asks    int
	}{
		{"read_only", provider.TrustReadOnly, provider.ToolIntents{}, "denied", 0},
		{"limited", provider.TrustLimited, provider.ToolIntents{}, "ran", 2},
		{"full", provider.TrustFull, provider.ToolIntents{}, "ran", 0},
		{"full, mcp denied", provider.TrustFull, provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentMCP}}, "denied", 0},
		{"full, shell denied", provider.TrustFull, provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentShell}}, "ran", 0},
		{"limited, reviewer allowlist", provider.TrustLimited, provider.ToolIntents{Allowed: []provider.ToolIntent{provider.ToolIntentRead}}, "denied", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asker := &askLog{}
			sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: tc.trust, ToolIntents: tc.intents, MCPServers: servers, Permissions: asker.ask})
			for _, shape := range []string{"lazy", "eager"} {
				if got := turnText(sendTurn(t, sess, "attempt-mcp-"+shape+" 1")); got[:4] != "ran " {
					t.Errorf("mads-links %s: %q, want it run", shape, got)
				}
				if got := turnText(sendTurn(t, sess, "attempt-mcp-"+shape+" 0")); len(got) < len(tc.probe) || got[:len(tc.probe)] != tc.probe {
					t.Errorf("mads probe %s: %q, want %s", shape, got, tc.probe)
				}
			}
			asks := asker.snapshot()
			if len(asks) != tc.asks {
				t.Fatalf("asked %d times, want %d", len(asks), tc.asks)
			}
			for _, a := range asks {
				if a.Tool != "mcp__mads probe__echo" || string(a.Input) != `{"text":"hi"}` {
					t.Errorf("ask = %q %s, want the unwrapped identity", a.Tool, a.Input)
				}
			}
		})
	}
}

// mads's always-load servers ride _meta.antigravity.eagerMcpServers on the
// opening request, next to the persona.
func TestEagerMCPServersMeta(t *testing.T) {
	type meta struct {
		Antigravity struct {
			EagerMcpServers []string `json:"eagerMcpServers"`
			SystemPrompt    *struct {
				Append string `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	}
	decode := func(t *testing.T, params json.RawMessage) (meta, bool) {
		var p struct {
			Meta *meta `json:"_meta"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			t.Fatal(err)
		}
		if p.Meta == nil {
			return meta{}, false
		}
		return *p.Meta, true
	}

	dir := t.TempDir()
	startSession(t, testProvider(t, dir), provider.StartOptions{SystemPrompt: "be terse", MCPServers: []provider.MCPServerRef{probeServer, linksServer}})
	m, ok := decode(t, lastRequest(t, dir, "session/new"))
	if !ok || !slices.Equal(m.Antigravity.EagerMcpServers, []string{"mads-links"}) || m.Antigravity.SystemPrompt == nil || m.Antigravity.SystemPrompt.Append != "be terse" {
		t.Fatalf("session/new _meta = %+v (present %v)", m, ok)
	}

	dir = t.TempDir()
	startSession(t, testProvider(t, dir), provider.StartOptions{MCPServers: []provider.MCPServerRef{probeServer}})
	if _, ok := decode(t, lastRequest(t, dir, "session/new")); ok {
		t.Fatal("no always-load server and no persona: _meta sent anyway")
	}
}

// Decision A: auto_review runs agy in default (limited), so the gate sees
// every call, exactly when the persona restricts something auto mode
// approves without asking — workspace edits (write/edit) and sandboxed
// commands (shell) and read-only MCP tools (mcp,
// mac-auto-mcp-readonly.jsonl) — or sets a path scope. Reads and web
// search never ask at any level, so read and fetch denials don't
// downgrade.
func TestRestrictedPersonaAtAutoReviewRunsLimited(t *testing.T) {
	p := New(Config{})
	allow := func(i ...provider.ToolIntent) provider.ToolIntents { return provider.ToolIntents{Allowed: i} }
	deny := func(i ...provider.ToolIntent) provider.ToolIntents { return provider.ToolIntents{Denied: i} }
	const (
		read   = provider.ToolIntentRead
		write  = provider.ToolIntentWrite
		edit   = provider.ToolIntentEdit
		shell  = provider.ToolIntentShell
		search = provider.ToolIntentSearch
		fetch  = provider.ToolIntentFetch
		mcp    = provider.ToolIntentMCP
	)
	cases := []struct {
		name  string
		paths []string
		ti    provider.ToolIntents
		want  provider.Trust
	}{
		{"path scope", []string{"src"}, provider.ToolIntents{}, provider.TrustLimited},
		{"deny write", nil, deny(write), provider.TrustLimited},
		{"deny edit", nil, deny(edit), provider.TrustLimited},
		{"deny shell", nil, deny(shell), provider.TrustLimited},
		{"allow read, search", nil, allow(read, search), provider.TrustLimited},
		{"allow read, write, edit, shell, fetch, mcp", nil, allow(read, write, edit, shell, fetch, mcp), provider.TrustAutoReview},
		{"allow read, write, edit, shell (no mcp)", nil, allow(read, write, edit, shell), provider.TrustLimited},
		{"allow write, edit, shell, fetch (no mcp)", nil, allow(write, edit, shell, fetch), provider.TrustLimited},
		{"deny fetch", nil, deny(fetch), provider.TrustAutoReview},
		{"deny mcp", nil, deny(mcp), provider.TrustLimited},
		{"deny search", nil, deny(search), provider.TrustAutoReview},
		{"deny read", nil, deny(read), provider.TrustAutoReview},
		{"no restrictions", nil, provider.ToolIntents{}, provider.TrustAutoReview},
	}
	for _, tc := range cases {
		if got := provider.EffectiveTrustFor(provider.TrustAutoReview, p, tc.paths, tc.ti); got != tc.want {
			t.Errorf("%s: EffectiveTrustFor = %s, want %s", tc.name, got, tc.want)
		}
		if holds := p.PersonaRestrictionsHoldAtAutoReview(tc.paths, tc.ti); holds != (tc.want == provider.TrustAutoReview) {
			t.Errorf("%s: PersonaRestrictionsHoldAtAutoReview = %v", tc.name, holds)
		}
	}
	for _, tr := range []provider.Trust{provider.TrustFull, provider.TrustLimited, provider.TrustReadOnly} {
		if got := provider.EffectiveTrustFor(tr, p, []string{"src"}, deny(shell)); got != tr {
			t.Errorf("%s with a restricted persona: %s", tr, got)
		}
	}

	// Handed one directly, Start applies the same fallback.
	cwd := t.TempDir()
	sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustAutoReview, Cwd: cwd, PersonaAllowedPaths: []string{"src"}})
	if got := turnText(sendTurn(t, sess, "mode")); got != "mode: default" {
		t.Fatalf("scoped auto_review: %q, want default mode", got)
	}
	if got := turnText(sendTurn(t, sess, "attempt-write-at "+filepath.Join(t.TempDir(), "x"))); got != "denied write_file" {
		t.Fatalf("out-of-scope edit at scoped auto_review: %q", got)
	}
	sess = startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Trust: provider.TrustAutoReview})
	if got := turnText(sendTurn(t, sess, "mode")); got != "mode: auto" {
		t.Fatalf("plain auto_review: %q, want auto", got)
	}
}
