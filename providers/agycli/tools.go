package agycli

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// agyToolMap is agy's concrete tool vocabulary per portable intent. agy's
// own names (the init event of `agy -p --output-format stream-json`, 1.6.3)
// differ from the ones ACP shows — write_to_file arrives as write_file,
// view_file as read_file (testdata/captures) — so both are listed. The map
// is the declaration; the gate (sessionTools) keys on the ACP kind every
// call carries, because a tool the map doesn't name yet still has one:
// kind edit → write and edit (agy's kind doesn't tell a new file from a
// change, so both lists name every editing tool), execute → shell, read →
// read, search → search, fetch → fetch. The one exception is agy's web
// tools, which the gate classifies by name (callIntents): search_web
// arrives as kind search (mac-default-search-web.jsonl), not fetch.
//
// skill has no entry: skills are prompt text in agy, not a tool. The
// browser tools agy also has (browser_subagent, read_browser_page,
// capture_browser_*, …) are fetch by intent; their names are not pinned by
// any capture, so the gate matches them as a family (webTool).
var agyToolMap = provider.ToolIntentMap{
	provider.ToolIntentRead:   {"view_file", "read_file", "list_dir"},
	provider.ToolIntentWrite:  {"write_to_file", "write_file", "replace_file_content", "multi_replace_file_content", "sed_file", "notebook_edit"},
	provider.ToolIntentEdit:   {"write_to_file", "write_file", "replace_file_content", "multi_replace_file_content", "sed_file", "notebook_edit"},
	provider.ToolIntentShell:  {"run_command", "send_command_input", "notebook_execution"},
	provider.ToolIntentSearch: {"grep_search", "find_by_name"},
	provider.ToolIntentFetch:  {"read_url_content", "search_web", "open_browser_url"},
	provider.ToolIntentMCP:    {"call_mcp_tool"},
}

// ToolIntentMap declares agy's concrete tool names for the persona-level
// allow/deny vocabulary (provider.ToolIntentResolver).
func (p *Provider) ToolIntentMap() provider.ToolIntentMap {
	out := make(provider.ToolIntentMap, len(agyToolMap))
	for k, v := range agyToolMap {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// classIntents is the persona intents a call of ACP kind class exercises.
// read can be listed but never enforced: agy doesn't ask before workspace
// reads (mac-trust-default-allow.jsonl), so no request reaches the gate.
func classIntents(class string) []provider.ToolIntent {
	switch class {
	case "edit", "delete", "move":
		return []provider.ToolIntent{provider.ToolIntentWrite, provider.ToolIntentEdit}
	case "execute":
		return []provider.ToolIntent{provider.ToolIntentShell}
	case "read":
		return []provider.ToolIntent{provider.ToolIntentRead}
	case "search":
		return []provider.ToolIntent{provider.ToolIntentSearch}
	case "fetch":
		return []provider.ToolIntent{provider.ToolIntentFetch}
	}
	return nil
}

// callIntents is the persona intents one call exercises: fetch for agy's
// web and browser tools whatever kind they carry — search_web is kind
// search (mac-default-search-web.jsonl), and a fetch denial must not read
// it as a local search — else by its ACP kind.
func callIntents(call acprpc.ToolCall) []provider.ToolIntent {
	var w struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(call.Wire, &w) == nil && webTool(w.Name) {
		return []provider.ToolIntent{provider.ToolIntentFetch}
	}
	return classIntents(call.Class)
}

// webTool: one of agy's web tools — the fetch row of agyToolMap (the ACP
// name is agy's own: search_web in mac-default-search-web.jsonl) — or of
// its browser family (browser_subagent, open_browser_url,
// read_browser_page, execute_browser_javascript, list_browser_pages,
// capture_browser_*, click_browser_pixel, …). grep_search and find_by_name
// are local and stay search.
func webTool(name string) bool {
	for _, n := range agyToolMap[provider.ToolIntentFetch] {
		if name == n {
			return true
		}
	}
	return strings.HasPrefix(name, "browser_") || strings.Contains(name, "_browser_")
}

// classWrites: the kinds whose target path_scope confines — file tools
// only, as claude-code's hook (its matcher is Write|Edit|MultiEdit|
// NotebookEdit); a command is the shell intent's business.
func classWrites(class string) bool {
	switch class {
	case "edit", "delete", "move":
		return true
	}
	return false
}

// blocks reports whether the persona's ToolIntents refuse a call exercising
// intents: any of them denied (a deny wins; over-denying an edit kind that
// is either write or edit is the safe side), or an allowlist naming none
// of them.
func blocks(ti provider.ToolIntents, intents []provider.ToolIntent) bool {
	has := func(set []provider.ToolIntent, i provider.ToolIntent) bool {
		for _, x := range set {
			if x == i {
				return true
			}
		}
		return false
	}
	for _, i := range intents {
		if has(ti.Denied, i) {
			return true
		}
	}
	if len(ti.Allowed) == 0 {
		return false
	}
	for _, i := range intents {
		if has(ti.Allowed, i) {
			return false
		}
	}
	return true
}

// agyServerName is the name agy gives a client MCP server: characters
// outside [A-Za-z0-9_-] become "_" — "mads probe" → "mads_probe"
// (mac-mcp-stdio.jsonl), while "mads-links", mads's own, keeps its hyphen
// (mac-mcp-links-lazy.jsonl: ServerName "mads-links";
// mac-mcp-links-eager.jsonl: tool mcp_mads-links_echo).
func agyServerName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// mcpNames maps agy's server names back to mads's, and knows mads's own.
type mcpNames struct {
	madsName map[string]string // agy's name (and mads's own) → mads's
	agyNames []string          // agy's names, longest first (eager-prefix split)
	builtin  map[string]bool   // by mads's name
}

func newMCPNames(servers []provider.MCPServerRef) mcpNames {
	n := mcpNames{madsName: map[string]string{}, builtin: map[string]bool{}}
	for _, s := range servers {
		agy := agyServerName(s.Name)
		n.madsName[agy] = s.Name
		n.madsName[s.Name] = s.Name
		n.agyNames = append(n.agyNames, agy)
		if s.Builtin {
			n.builtin[s.Name] = true
		}
	}
	sort.Slice(n.agyNames, func(i, j int) bool { return len(n.agyNames[i]) > len(n.agyNames[j]) })
	return n
}

func (n mcpNames) mads(agy string) string {
	if m, ok := n.madsName[agy]; ok {
		return m
	}
	return agy
}

// wireCall is agy's own tool_call fields the engine doesn't decode: the
// non-spec name (its ACP-facing tool name, e.g. call_mcp_tool) and the
// call_mcp_tool envelope.
type wireCall struct {
	Name     string `json:"name"`
	RawInput struct {
		ServerName string          `json:"ServerName"`
		ToolName   string          `json:"ToolName"`
		Arguments  json.RawMessage `json:"Arguments"`
	} `json:"rawInput"`
}

// identify unwraps agy's two MCP call shapes into the
// mcp__<server>__<tool> identity mads's tool display and link-tool
// rendering read (ui/src/conversation/activity/toolDisplay.ts), with
// mads's server name and the tool's own arguments as the input:
//
//   - lazy (agy's default for client servers): name call_mcp_tool, kind
//     execute, rawInput {ServerName, ToolName, Arguments}
//     (mac-mcp-stdio.jsonl line 15, mac-mcp-links-lazy.jsonl);
//   - eager (the server named in _meta.antigravity.eagerMcpServers): name
//     mcp_<server>_<tool>, kind other, rawInput the arguments plus agy's
//     own toolSummary (mac-mcp-links-eager.jsonl) — split on a server this
//     session gave agy; a name matching none stays unidentified.
func (n mcpNames) identify(call acprpc.ToolCall) (acprpc.ToolView, bool) {
	var w wireCall
	if json.Unmarshal(call.Wire, &w) != nil {
		return acprpc.ToolView{}, false
	}
	var server, tool string
	var input json.RawMessage
	switch {
	case w.Name == "call_mcp_tool" && w.RawInput.ServerName != "":
		server, tool, input = n.mads(w.RawInput.ServerName), w.RawInput.ToolName, w.RawInput.Arguments
	case strings.HasPrefix(w.Name, "mcp_"):
		rest := strings.TrimPrefix(w.Name, "mcp_")
		for _, agy := range n.agyNames {
			if t, ok := strings.CutPrefix(rest, agy+"_"); ok && t != "" {
				server, tool = n.mads(agy), t
				break
			}
		}
		if server == "" {
			return acprpc.ToolView{}, false
		}
		input = withoutToolSummary(call.RawInput)
	default:
		return acprpc.ToolView{}, false
	}
	if len(input) == 0 || string(input) == "null" {
		input = json.RawMessage("{}")
	}
	return acprpc.ToolView{Name: "mcp__" + server + "__" + tool, Input: input, Kind: provider.ToolKindMCP, Server: server}, true
}

// withoutToolSummary drops the toolSummary agy adds to every call's input
// (mac-trust-default-allow.jsonl, mac-mcp-links-eager.jsonl) — it is not
// one of the MCP tool's arguments.
func withoutToolSummary(raw json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw
	}
	delete(m, "toolSummary")
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// sessionTools is the engine's Config.Tools for agy: the MCP unwrap, and
// a gate enforcing, at every trust level, mads's own server's allowance,
// the persona's tool intents and its path scope. Everything it doesn't
// decide goes to the engine's trust rules.
func sessionTools(opts provider.StartOptions) acprpc.ToolHooks {
	names := newMCPNames(opts.MCPServers)
	roots := scopeRoots(opts.PersonaAllowedPaths, opts.Cwd)
	ti := opts.ToolIntents
	return acprpc.ToolHooks{
		Identify: names.identify,
		Gate: func(call acprpc.ToolCall, view acprpc.ToolView, _ provider.Trust) acprpc.Verdict {
			if view.Kind == provider.ToolKindMCP {
				// mads's own server (the link tools) works at every level,
				// read_only included; it is mads's infrastructure, not a
				// capability the persona's mcp intent governs.
				if names.builtin[view.Server] {
					return acprpc.VerdictAllow
				}
				if blocks(ti, []provider.ToolIntent{provider.ToolIntentMCP}) {
					return acprpc.VerdictDeny
				}
				// Other servers: the level's rules (lazy calls are kind
				// execute, eager ones other).
				return acprpc.VerdictDefer
			}
			if intents := callIntents(call); len(intents) > 0 && blocks(ti, intents) {
				return acprpc.VerdictDeny
			}
			if roots != nil && classWrites(call.Class) && !inScope(roots, callPaths(call), opts.Cwd) {
				return acprpc.VerdictDeny
			}
			return acprpc.VerdictDefer
		},
	}
}

// callPaths is every target a call names: its spec locations and the Path
// of its rawInput (write_file's key).
func callPaths(call acprpc.ToolCall) []string {
	out := append([]string(nil), call.Locations...)
	var in struct {
		Path string `json:"Path"`
	}
	if json.Unmarshal(call.RawInput, &in) == nil && in.Path != "" {
		out = append(out, in.Path)
	}
	return out
}

// scopeRoots resolves the persona's allowlist (relative to cwd, or
// absolute) to real paths; nil when the persona has no path scope.
func scopeRoots(allowed []string, cwd string) []string {
	if len(allowed) == 0 {
		return nil
	}
	roots := make([]string, 0, len(allowed))
	for _, r := range allowed {
		if r = strings.TrimSpace(r); r != "" {
			roots = append(roots, realPath(r, cwd))
		}
	}
	if len(roots) == 0 {
		// A scope of only blank entries allows nothing rather than all.
		return []string{}
	}
	return roots
}

// inScope: every target lies in (or is) a root, compared as real paths —
// agy reports /tmp/x announced and /private/tmp/x asked, so both sides go
// through symlink resolution, which also refuses a link inside a root that
// points out of it. No target at all is out of scope: an edit the gate
// can't place is refused, never waved through.
func inScope(roots, targets []string, cwd string) bool {
	if len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		p := realPath(t, cwd)
		ok := false
		for _, r := range roots {
			if rel, err := filepath.Rel(r, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// realPath absolutizes p against cwd and resolves symlinks through its
// deepest existing ancestor (the target of a new file doesn't exist yet).
func realPath(p, cwd string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	rest := ""
	for dir := p; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// mcpMeta is the engine's Config.MCPMeta for agy: the servers mads asks to
// be loaded up front (MCPServerRef.AlwaysLoad — mads's own link tools) go
// in _meta.antigravity.eagerMcpServers, by the name mads gave them (agy
// 1.5.26 changelog; mac-mcp-links-eager.jsonl: the tool was in the prompt,
// called with no schema read first).
func mcpMeta(servers []provider.MCPServerRef) any {
	var eager []string
	for _, s := range servers {
		if s.AlwaysLoad {
			eager = append(eager, s.Name)
		}
	}
	if len(eager) == 0 {
		return nil
	}
	return map[string]any{"antigravity": map[string]any{"eagerMcpServers": eager}}
}
