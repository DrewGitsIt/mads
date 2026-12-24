package codexcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// DefaultCompleteModel is the model Complete runs when req.Model is empty:
// the account's "Fast and affordable" default in codex-cli 0.180.0's
// model/list (2026-12-23). Fast Model settings override it per call.
const DefaultCompleteModel = "gpt-6-luna"

// completeEffort is the reasoning effort every Complete turn asks for: a
// completion stands in for a tuned classifier, not a coding task.
const completeEffort = "low"

// completeTimeout bounds one whole Complete call, spawn to answer (turns
// measured 1.9–3.8 s on 0.180.0). A var so tests can shorten it.
var completeTimeout = 60 * time.Second

// completeCleanup bounds the steps a Complete call still runs once its own
// context is done: interrupting a turn it abandoned, deleting a thread that
// came back with a record.
const completeCleanup = 5 * time.Second

// completeGuard closes the system prompt of a fallback (non-isolated)
// thread, where codex still offers its tools.
const completeGuard = "\n\nNo tools are available: do not run commands, read files, search the web or call any tool. Reply only with what is asked."

// Complete implements provider.Completer on a throwaway `codex app-server`
// (codex-cli 0.180.0, probed 2026-12-23 — /tmp/fm-research-codex):
//
//   - it spawns in a fresh os.MkdirTemp scratch dir, removed after, with
//     argv exactly `app-server` — never cfg.ExtraArgs, which carry
//     session-shaped config overrides;
//   - thread/start is ephemeral (nothing persisted: path null, no rollout
//     under ~/.codex/sessions, no thread row, absent from thread/list) and
//     isolatedDynamicTools (experimental: no built-in tools, no MCP servers,
//     no codex system prompt — ~340 input tokens instead of ~13,100). The
//     isolation requires baseInstructions (req.System, replacing codex's
//     whole system prompt), developerInstructions ("" is accepted) and
//     environments []. A read-only sandbox, "untrusted" approvals and the
//     projects.<scratch> trust override (threadConfig) ride along: inert
//     when isolated, the lockdown when not;
//   - a codex that rejects the isolated start gets one retry without
//     isolatedDynamicTools/environments, with completeGuard appended to the
//     system prompt. There web search and MCP tools can still start unasked,
//     so the call stops at the first tool item and returns
//     *provider.CompleteToolUseError (Refused true for an approval mads
//     declined, false for a tool codex ran without asking). The same check
//     runs on an isolated thread too — it just never fires;
//   - every approval request is declined; every other server request is
//     answered at once, as a session does;
//   - a thread that comes back with a non-null path (a record on disk) is
//     deleted with thread/delete — only ever the id this call created.
//
// MaxOutputTokens has no app-server equivalent and is unenforced.
// JSONSchemaHint is unused: turn/start's outputSchema would make codex
// enforce a schema, and validation lives in the fastmodel layer only.
func (p *Provider) Complete(ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
	model := req.Model
	if model == "" {
		model = DefaultCompleteModel
	}
	ctx, cancel := context.WithTimeout(ctx, completeTimeout)
	defer cancel()

	scratch, err := os.MkdirTemp("", "mads-complete-*")
	if err != nil {
		return provider.CompleteResult{}, fmt.Errorf("complete: scratch dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	c, err := spawn(p.bin(), []string{"app-server"}, scratch, p.env(nil))
	if err != nil {
		return provider.CompleteResult{}, fmt.Errorf("codex app-server (complete): %w", err)
	}
	cr := &completion{c: c, done: make(chan struct{})}
	c.onNotify, c.onRequest, c.onExit = cr.handleNotification, cr.handleRequest, cr.exited
	c.start()
	defer c.shutdown(closeGrace)
	fail := func(step string, err error) (provider.CompleteResult, error) {
		if cerr := ctx.Err(); cerr != nil && !errors.Is(err, cerr) {
			err = fmt.Errorf("%w (%v)", cerr, err)
		}
		return provider.CompleteResult{}, c.withStderr(fmt.Errorf("codex app-server (complete) %s: %w", step, err))
	}

	if err := c.initialize(ctx); err != nil {
		return fail("initialize", err)
	}
	th, err := cr.startThread(ctx, scratch, model, req.System)
	if err != nil {
		return fail("thread/start", err)
	}
	if th.Thread.Path != "" {
		// Ephemeral threads come back with path null; one that didn't has a
		// record on disk. Delete it once the call is over — it is this
		// call's own thread, never anyone else's.
		defer func() {
			dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), completeCleanup)
			defer dcancel()
			_, _ = c.request(dctx, "thread/delete", map[string]any{"threadId": th.Thread.ID})
		}()
	}

	raw, err := c.request(ctx, "turn/start", map[string]any{
		"threadId": th.Thread.ID,
		"input":    []map[string]string{{"type": "text", "text": req.Prompt}},
		"effort":   completeEffort,
	})
	if err != nil {
		return fail("turn/start", err)
	}
	var ts struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(raw, &ts)
	cr.setTurn(ts.Turn.ID)

	select {
	case <-cr.done:
	case <-ctx.Done():
		return fail("turn", ctx.Err())
	}
	return cr.result(ctx, th.Model, model)
}

// CompleteFootprint implements provider.CompleteFootprinter: an isolated
// ephemeral thread leaves nothing behind and has no tools to run.
func (p *Provider) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{
		Note: "On a codex that refuses isolated threads, completions fall back to a read-only ephemeral thread where web search and MCP tools can start unasked; Mads stops the call at the first one.",
	}
}

// completion is one Complete call's view of its app-server: the thread and
// turn it started, the answer, the usage, and the first tool the model
// reached for. Callbacks run on the read goroutine.
type completion struct {
	c *conn

	mu       sync.Mutex
	thread   string
	turnID   string
	final    strings.Builder // final_answer agentMessage texts
	streamed strings.Builder // every delta, for a turn that completed no message
	gated    map[string]string
	usage    tokenBreakdown
	last     tokenBreakdown
	window   int
	status   string
	terr     *turnError
	errText  string
	tool     *provider.CompleteToolUseError
	gone     bool // app-server exited before the turn ended

	done     chan struct{}
	doneOnce sync.Once
}

func (cr *completion) finish() { cr.doneOnce.Do(func() { close(cr.done) }) }

// startThread opens the call's ephemeral thread: isolated first, then — on
// any JSON-RPC refusal — once more without isolation (see Complete).
func (cr *completion) startThread(ctx context.Context, scratch, model, system string) (threadResult, error) {
	base := map[string]any{
		"model":          model,
		"cwd":            scratch,
		"ephemeral":      true,
		"sandbox":        "read-only",
		"approvalPolicy": "untrusted",
		"config":         threadConfig(scratch, nil),
	}
	isolated := map[string]any{
		"isolatedDynamicTools":  true,
		"baseInstructions":      system,
		"developerInstructions": "",
		"environments":          []any{},
	}
	for k, v := range base {
		isolated[k] = v
	}
	// A codex that silently ignored the field would not echo it back; that
	// thread is the fallback in all but its guard, and the tool stop
	// covers it the same way.
	th, err := cr.openThread(ctx, isolated)
	var rerr *rpcError
	if err == nil || !errors.As(err, &rerr) {
		return th, err
	}
	fallback := base
	fallback["baseInstructions"] = system + completeGuard
	fallback["developerInstructions"] = ""
	th, ferr := cr.openThread(ctx, fallback)
	if ferr != nil {
		return th, fmt.Errorf("%w (isolated start refused: %v)", ferr, err)
	}
	return th, nil
}

func (cr *completion) openThread(ctx context.Context, params map[string]any) (threadResult, error) {
	raw, err := cr.c.request(ctx, "thread/start", params)
	if err != nil {
		return threadResult{}, err
	}
	var res threadResult
	if err := json.Unmarshal(raw, &res); err != nil || res.Thread.ID == "" {
		return threadResult{}, fmt.Errorf("no thread id in %s", raw)
	}
	cr.mu.Lock()
	cr.thread = res.Thread.ID
	cr.mu.Unlock()
	return res, nil
}

func (cr *completion) setTurn(id string) {
	cr.mu.Lock()
	if cr.turnID == "" {
		cr.turnID = id
	}
	cr.mu.Unlock()
}

// result turns the ended turn into the call's answer. A tool stop first
// interrupts the turn (bounded; the process is shut down right after
// either way).
func (cr *completion) result(ctx context.Context, threadModel, model string) (provider.CompleteResult, error) {
	cr.mu.Lock()
	tool, gone, status, terr := cr.tool, cr.gone, cr.status, cr.terr
	thread, turn := cr.thread, cr.turnID
	text := cr.final.String()
	if text == "" {
		text = cr.streamed.String()
	}
	errText := cr.errText
	usage := provider.Usage{
		InputTokens:              max(cr.usage.InputTokens-cr.usage.CachedInputTokens, 0),
		OutputTokens:             cr.usage.OutputTokens,
		CacheReadInputTokens:     cr.usage.CachedInputTokens,
		CacheCreationInputTokens: cr.usage.CacheWriteInputTokens,
		ContextTokens:            cr.last.TotalTokens,
		ContextWindow:            cr.window,
		Model:                    threadModel,
	}
	cr.mu.Unlock()
	if usage.Model == "" {
		usage.Model = model
	}

	if tool != nil {
		if status == "" && turn != "" {
			ictx, icancel := context.WithTimeout(context.WithoutCancel(ctx), completeCleanup)
			_, _ = cr.c.request(ictx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn})
			icancel()
		}
		return provider.CompleteResult{}, tool
	}
	switch {
	case gone && status == "":
		return provider.CompleteResult{}, cr.c.withStderr(errors.New("codex app-server (complete) exited before the turn ended"))
	case status == "failed":
		if terr.rateLimited() {
			return provider.CompleteResult{}, &provider.RateLimitError{Message: terr.Message}
		}
		msg := "turn failed"
		if terr != nil && terr.Message != "" {
			msg = terr.Message
		}
		return provider.CompleteResult{}, fmt.Errorf("codex turn failed (complete): %s", msg)
	case status != "completed":
		return provider.CompleteResult{}, fmt.Errorf("codex turn ended %q (complete)", status)
	case text == "" && errText != "":
		return provider.CompleteResult{}, fmt.Errorf("codex (complete): %s", errText)
	}
	return provider.CompleteResult{Text: text, Usage: usage}, nil
}

// stopForTool records the first tool the model reached for and ends the
// wait; Complete interrupts the turn.
func (cr *completion) stopForTool(name string, refused bool) {
	cr.mu.Lock()
	if cr.tool == nil {
		cr.tool = &provider.CompleteToolUseError{Tool: name, Refused: refused}
	}
	cr.mu.Unlock()
	cr.finish()
}

func (cr *completion) exited() {
	cr.mu.Lock()
	cr.gone = true
	cr.mu.Unlock()
	cr.finish()
}

// gatedTool reports whether codex asks before running items of this type
// under a read-only sandbox with "untrusted" approvals: commands and edits
// do (every one — readonly-untrusted.jsonl), so their item/started is not
// yet a tool use; the approval request or a completion without one is.
func gatedTool(typ string) bool { return typ == "commandExecution" || typ == "fileChange" }

func (cr *completion) handleNotification(method string, params json.RawMessage) {
	tid := threadOf(params)
	cr.mu.Lock()
	mine := tid != "" && tid == cr.thread
	cr.mu.Unlock()
	if !mine {
		return
	}
	switch method {
	case "turn/started":
		var p turnParams
		if json.Unmarshal(params, &p) == nil {
			cr.setTurn(p.Turn.ID)
		}
	case "item/started":
		var p itemParams
		if json.Unmarshal(params, &p) != nil || !p.Item.isTool() {
			return
		}
		if gatedTool(p.Item.Type) {
			cr.mu.Lock()
			if cr.gated == nil {
				cr.gated = map[string]string{}
			}
			cr.gated[p.Item.ID] = p.Item.toolUse().Name
			cr.mu.Unlock()
			return
		}
		cr.stopForTool(p.Item.toolUse().Name, false)
	case "item/completed":
		var p itemParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		it := &p.Item
		switch {
		case it.Type == "agentMessage" && (it.Phase == "final_answer" || it.Phase == ""):
			cr.mu.Lock()
			if cr.final.Len() > 0 {
				cr.final.WriteString("\n\n")
			}
			cr.final.WriteString(it.Text)
			cr.mu.Unlock()
		case it.isTool() && it.Status != "declined":
			// Completed, failed or still running with no approval asked
			// for (a declined one already stopped the call): it ran.
			cr.stopForTool(it.toolUse().Name, false)
		}
	case "item/agentMessage/delta":
		var p deltaParams
		if json.Unmarshal(params, &p) == nil {
			cr.mu.Lock()
			cr.streamed.WriteString(p.Delta)
			cr.mu.Unlock()
		}
	case "thread/tokenUsage/updated":
		var p tokenUsageParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		cr.mu.Lock()
		// A fresh process runs one turn: its totals are the turn's.
		cr.usage, cr.last = p.TokenUsage.Total, p.TokenUsage.Last
		if p.TokenUsage.ModelContextWindow > 0 {
			cr.window = p.TokenUsage.ModelContextWindow
		}
		cr.mu.Unlock()
	case "error":
		var p struct {
			Error     turnError `json:"error"`
			WillRetry bool      `json:"willRetry"`
		}
		if json.Unmarshal(params, &p) == nil && !p.WillRetry && p.Error.Message != "" {
			cr.mu.Lock()
			cr.errText = p.Error.Message
			cr.mu.Unlock()
		}
	case "turn/completed":
		var p turnParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		cr.mu.Lock()
		cr.status = p.Turn.Status
		cr.terr = p.Turn.Error
		if cr.status == "failed" && cr.terr == nil {
			cr.terr = &turnError{Message: cr.errText}
		}
		cr.mu.Unlock()
		cr.finish()
	}
}

// handleRequest declines every approval — recording the refusal as the
// call's tool stop — and answers everything else at once, as a session's
// handleRequest does.
func (cr *completion) handleRequest(id json.RawMessage, method string, params json.RawMessage) {
	var p approvalParams
	_ = json.Unmarshal(params, &p)
	cr.mu.Lock()
	name := cr.gated[p.ItemID]
	cr.mu.Unlock()
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		cr.c.respond(id, itemApproval.reply(false))
		if name == "" {
			name = "shell"
			if method == "item/fileChange/requestApproval" {
				name = "apply_patch"
			}
		}
		cr.stopForTool(name, true)
	case "item/permissions/requestApproval":
		cr.c.respond(id, permissionsApproval(p.Permissions).reply(false))
		cr.stopForTool("request_permissions", true)
	case "execCommandApproval", "applyPatchApproval":
		cr.c.respond(id, legacyApproval.reply(false))
		name = "shell"
		if method == "applyPatchApproval" {
			name = "apply_patch"
		}
		cr.stopForTool(name, true)
	case "mcpServer/elicitation/request":
		cr.c.respond(id, map[string]string{"action": "decline"})
	case "item/tool/requestUserInput":
		cr.c.respond(id, map[string]any{"answers": map[string]any{}})
	default:
		cr.c.respondError(id, errMethodNotFound, "mads does not handle "+method)
	}
}
