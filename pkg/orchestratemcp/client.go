package orchestratemcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// client is a purpose-built HTTP client for the Router's three orchestrate
// routes — deliberately not pkg/dataclient, which is scoped to the Data
// Service (its own doc comment says so) and this tool talks to the Router,
// never the Data Service directly. Every request is actor-stamped
// X-Mads-Actor: session-<sessionID>, mirroring dataclient's own convention
// (pkg/dataclient/dataclient.go) so Router-side logging/attribution stays
// consistent across both clients. The Router ignores that header for a
// scoped caller, taking the actor from the token instead
// (docs/LOCAL-FRONT-DOOR-DESIGN.md D4).
//
// token is the bearer every request carries: the session-scoped
// MADS_ROUTER_TOKEN for the MCP server, the install token for `mads
// orchestrate` from a shell.
type client struct {
	baseURL   string
	sessionID string
	token     string
	http      *http.Client
}

func newClient(baseURL, sessionID, token string) *client {
	return &client{
		baseURL:   strings.TrimSuffix(baseURL, "/"),
		sessionID: sessionID,
		token:     token,
		http:      &http.Client{Timeout: 35 * time.Second},
	}
}

func (c *client) do(ctx context.Context, method, path string, in any) (status int, body []byte, err error) {
	var reqBody io.Reader
	if in != nil {
		raw, marshalErr := json.Marshal(in)
		if marshalErr != nil {
			return 0, nil, marshalErr
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return 0, nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Mads-Actor", "session-"+c.sessionID)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}

func (c *client) listLinks(ctx context.Context) (int, []byte, error) {
	return c.do(ctx, http.MethodGet, "/sessions/"+url.PathEscape(c.sessionID)+"/orchestrate/subjects", nil)
}

// listLinksWithTurns is listLinks plus each subject's transcript turn count
// (?turns=1) — only list_linked_sessions asks, since counting reads every
// subject's transcript and every other tool resolves through listLinks.
func (c *client) listLinksWithTurns(ctx context.Context) (int, []byte, error) {
	return c.do(ctx, http.MethodGet, "/sessions/"+url.PathEscape(c.sessionID)+"/orchestrate/subjects?turns=1", nil)
}

func (c *client) getSummary(ctx context.Context, subjectSessionID string) (int, []byte, error) {
	path := "/sessions/" + url.PathEscape(c.sessionID) + "/orchestrate/summary?for=" + url.QueryEscape(subjectSessionID)
	return c.do(ctx, http.MethodGet, path, nil)
}

// getTurns reads a slice of a subject's transcript turns: count (the Router
// defaults it to 1) and, when fromTurn > 0, the 1-based turn to start at.
func (c *client) getTurns(ctx context.Context, subjectSessionID string, count, fromTurn int) (int, []byte, error) {
	path := "/sessions/" + url.PathEscape(c.sessionID) + "/orchestrate/turns?for=" + url.QueryEscape(subjectSessionID)
	if count > 0 {
		path += "&count=" + strconv.Itoa(count)
	}
	if fromTurn > 0 {
		path += "&from_turn=" + strconv.Itoa(fromTurn)
	}
	return c.do(ctx, http.MethodGet, path, nil)
}

func (c *client) sendMessage(ctx context.Context, linkID, text string, waitMS int64) (int, []byte, error) {
	body := map[string]any{"text": text}
	if waitMS > 0 {
		body["wait_ms"] = waitMS
	}
	return c.do(ctx, http.MethodPost, "/links/"+url.PathEscape(linkID)+"/orchestrate/message", body)
}

func (c *client) checkMailbox(ctx context.Context, linkID string) (int, []byte, error) {
	body := map[string]any{"link_id": linkID}
	return c.do(ctx, http.MethodPost, "/sessions/"+url.PathEscape(c.sessionID)+"/orchestrate/mailbox", body)
}

func (c *client) setAttention(ctx context.Context, linkID, cadence string) (int, []byte, error) {
	body := map[string]any{"link_id": linkID, "cadence": cadence}
	return c.do(ctx, http.MethodPost, "/sessions/"+url.PathEscape(c.sessionID)+"/orchestrate/attention", body)
}

// Client is the exported face of the same Router client the MCP tools use,
// for the mads CLI's `orchestrate` fallback subcommands: a leader whose
// orchestrate grant hasn't materialized as MCP tools yet (pending_restart)
// can still run them from a shell. Each call returns the raw HTTP status
// and body, exactly as the tools see them.
type Client struct{ c *client }

// NewClient builds a Client acting as sessionID against the Router at
// routerURL.
func NewClient(routerURL, sessionID, token string) *Client {
	return &Client{c: newClient(routerURL, sessionID, token)}
}

// Subjects lists the links this session holds (list_linked_sessions reads the same route).
func (c *Client) Subjects(ctx context.Context) (int, []byte, error) {
	return c.c.listLinks(ctx)
}

// Summary returns a subject's current summary (get_session_summary).
func (c *Client) Summary(ctx context.Context, subjectSessionID string) (int, []byte, error) {
	return c.c.getSummary(ctx, subjectSessionID)
}

// Send messages a subject over linkID (message_session). waitMS > 0 waits up
// to that long for the subject's reply.
func (c *Client) Send(ctx context.Context, linkID, text string, waitMS int64) (int, []byte, error) {
	return c.c.sendMessage(ctx, linkID, text, waitMS)
}

func (c *client) footprintReply(ctx context.Context, work, answer, reason string) (int, []byte, error) {
	body := map[string]any{"work": work, "answer": answer, "reason": reason}
	return c.do(ctx, http.MethodPost, "/sessions/"+url.PathEscape(c.sessionID)+"/footprint/reply", body)
}
