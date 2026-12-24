package acprpc

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/drewkidwell/mads/providers/provider"
)

// LoadTranscript reads a stored session's history through the agent's own
// session/load replay, for a binding whose agent keeps no store mads may
// read (agy: ACP is the only surface — agycli README): spawn, initialize,
// session/load of ref with no _meta, collect the replayed updates until the
// load response — an agent replays before answering (ACP spec, "Loading
// Sessions"; agy changelog:730) — then session/close and exit.
//
// Nothing else is sent: no config options, mode, model or system prompt,
// so reading a conversation never writes to it. cwd is both the agent
// process's working directory and the load's cwd (spawn); the session is
// never prompted there. The process's directory can show in what is
// replayed — agy renders a file call's title relative to it (agycli
// transcript.go) — so a binding passes the conversation's own folder when
// it knows it.
//
// The rows are the live stream's projection of the same updates — one code
// path (handleUpdate) — keyed as Config.Keys keys live events: assistant
// text Role "agent" and thinking Role "thinking" per message run, a tool
// call Role "tool" and its result Role "tool_result" under the toolCallId
// (a replayed call arrives once, in its final state, so a finished one
// yields both), user messages Role "user" with no key (ACP gives them no
// id; keying them is the binding's). A tool_call_update that finishes a
// replayed call refreshes its row as refreshedTool does live. The bare
// engine compacts nothing and holds nothing back: what the agent replays is
// what comes back, in its order.
//
// An agent that doesn't advertise loadSession fails with
// provider.ErrUnsupported; a load the agent refuses returns its
// *RPCError inside the error (agy's -32002 for an unknown id).
func (e *Engine) LoadTranscript(ctx context.Context, ref, cwd string) ([]provider.Message, error) {
	if ref == "" {
		return nil, fmt.Errorf("load transcript: empty session ref")
	}
	s, err := e.start(ctx, provider.StartOptions{Mode: provider.ModeACP, Resume: ref, Cwd: cwd}, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]provider.Message(nil), s.keyed...), nil
}

// SessionInfo is one stored session as session/list reports it: its id,
// the folder it was opened in, the agent's title for it and when it last
// changed (RFC 3339, as the agent sent it).
type SessionInfo struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// maxListPages bounds the nextCursor walk: an agent that keeps answering
// a cursor can't hold a caller forever.
const maxListPages = 100

// ListSessions is the agent's session/list, every page: spawn with the
// stock argv in cwd (spawn — the same rules as Start and LoadTranscript),
// initialize, session/list until no nextCursor, exit. No session is opened,
// so nothing is created, loaded or written. An agent that doesn't
// advertise sessionCapabilities.list fails with provider.ErrUnsupported.
func (e *Engine) ListSessions(ctx context.Context, cwd string) ([]SessionInfo, error) {
	s, caps, _, err := e.spawn(ctx, provider.StartOptions{Mode: provider.ModeACP, Cwd: cwd})
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	if _, ok := caps.SessionCapabilities["list"]; !ok {
		return nil, fmt.Errorf("agent does not advertise sessionCapabilities.list: %w", provider.ErrUnsupported)
	}
	var out []SessionInfo
	var cursor string
	for range maxListPages {
		resp, err := s.request(ctx, "session/list", listSessionsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("%s acp session/list: %w", e.cfg.Bin, err)
		}
		var page listSessionsResult
		if err := json.Unmarshal(resp.Result, &page); err != nil {
			return nil, fmt.Errorf("%s acp session/list result: %w", e.cfg.Bin, err)
		}
		out = append(out, page.Sessions...)
		if page.NextCursor == "" || page.NextCursor == cursor {
			return out, nil
		}
		cursor = page.NextCursor
	}
	return out, nil
}
