package acprpc

import (
	"encoding/json"

	"github.com/drewkidwell/mads/providers/provider"
)

// ToolCall is one tool call as a binding's ToolHooks see it: what the engine
// decoded (the trust class per the ToolIdentity knob, the title, the raw
// input, the spec ToolCallLocation paths) plus the wire object itself, so a
// binding can read its agent's own non-spec fields without the engine
// naming any vendor key. On a permission request, Locations is the union of
// the announced call's and the request's own (agy resolves symlinks only in
// the latter: /tmp/x announced, /private/tmp/x asked — agycli captures
// mac-trust-default-allow.jsonl lines 12 and 14) and Wire is the request's
// embedded toolCall.
type ToolCall struct {
	Class     string
	Title     string
	RawInput  json.RawMessage
	Locations []string
	Wire      json.RawMessage
}

// ToolView is a binding's display identity for one call — what the
// EventToolUse (and a forwarded PermissionAsk) carries instead of the
// engine's own Title-and-rawInput reading.
type ToolView struct {
	Name   string
	Input  json.RawMessage
	Kind   provider.ToolKind
	Server string
}

// Verdict is a binding gate's answer to one permission request.
type Verdict int

const (
	// VerdictDefer leaves the request to the engine's trust rules
	// (handlePermission) — the zero value, so a gate that has no opinion
	// changes nothing.
	VerdictDefer Verdict = iota
	// VerdictAllow answers allow at once, at every trust level, with no
	// card.
	VerdictAllow
	// VerdictDeny answers reject at once, at every trust level.
	VerdictDeny
)

// ToolHooks are one session's binding refinements of tool identity and the
// permission gate, built from its StartOptions (Config.Tools). Either may be
// nil.
type ToolHooks struct {
	// Identify rewrites a call's display identity; ok false keeps the
	// engine's. agy wraps every client MCP call in call_mcp_tool
	// {ServerName, ToolName, Arguments} (agycli captures mac-mcp-stdio.jsonl
	// line 15), which mads's tool display and link-tool rendering only
	// recognize as mcp__<server>__<tool>.
	Identify func(call ToolCall) (view ToolView, ok bool)
	// Gate decides a session/request_permission before the trust rules.
	// view is Identify's answer (zero when it had none). It runs at every
	// level, full included, so a persona's restriction holds whatever the
	// trust; VerdictDefer hands the request to the usual rules.
	Gate func(call ToolCall, view ToolView, trust provider.Trust) Verdict
}

// toolLocation is the spec ToolCallLocation; line is not used.
type toolLocation struct {
	Path string `json:"path"`
}

func locationPaths(locs []toolLocation) []string {
	var out []string
	for _, l := range locs {
		if l.Path != "" {
			out = append(out, l.Path)
		}
	}
	return out
}

// mergeMeta deep-merges JSON objects (later keys win at the leaves), nil
// when every part is nil. The opening request's _meta may carry both the
// SystemPromptSessionMeta prompt and the MCPMeta object — for agy both live
// under "antigravity".
func mergeMeta(parts ...any) any {
	var out map[string]any
	for _, p := range parts {
		if p == nil {
			continue
		}
		raw, err := json.Marshal(p)
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m == nil {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		mergeInto(out, m)
	}
	if out == nil {
		return nil
	}
	return out
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		if sv, ok := v.(map[string]any); ok {
			if dv, ok := dst[k].(map[string]any); ok {
				mergeInto(dv, sv)
				continue
			}
		}
		dst[k] = v
	}
}
