package agycli

// The scripted stand-in agy: when MADS_FAKE_AGY=1 the test binary re-execs
// as a mock `agy acp` (the os/exec testing trick; hermescli's
// fakehermes_test.go and goosecli's fakegoose_test.go are the templates).
// Its job is AGY SHAPE FIDELITY, every shape from the agy 1.6.3 captures
// (testdata/captures/, README there):
//
//   - argv exactly [acp] — the stock spawn, no data-dir or permission flags;
//   - the initialize result and the session/new body served VERBATIM from
//     linux-full.jsonl lines 2 and 4 (embedded): capability keys sent twice,
//     camelCase and snake_case; _meta.antigravity {tier, systemPrompt,
//     autoReview, turnUsage}; authMethods; the models selector of
//     <family>-<effort> ids; modes default/accept-edits/auto/plan; the
//     category-"mode" configOption; the redacted tier placeholder;
//   - -32000 "Authentication required" on session/new when signed out
//     (mac-auth-required.jsonl line 4);
//   - -32002 "Session not found: <id>" on session/load and session/fork of
//     an unknown id (probe 2026-12-23);
//   - _meta.antigravity.systemPrompt.append honored on session/new, load
//     and fork, kept across a bare load, replaced by a load's own; the
//     generic _meta.systemPrompt.append ignored (mac-persona*.jsonl);
//   - session/fork copying the history under a new id with no replay
//     (mac-fork.jsonl; probe 2026-12-23);
//   - kind-based tool calls (write_file kind edit, run_command kind
//     execute), the pending update and session/request_permission with
//     string ids and options allow/deny of kinds allow_once/reject_once,
//     the denial's failed update text — and which modes ask: default asks
//     for both, accept-edits for commands only, auto for neither
//     (mac-trust-*.jsonl);
//   - text and thought chunks under messageId "step-N"; per-turn usage with
//     thoughtTokens and the cache halves; usage_update used/size with
//     _meta.antigravity.turnUsage (linux-full.jsonl lines 9-16);
//   - session/cancel resolving stopReason "cancelled" (line 19);
//   - "/compact <focus>" answered "Context compacted." with used dropping
//     (mac-compact-focus.jsonl lines 12-17);
//   - session/load replaying the whole history in agy's replay shape
//     (linux-load.jsonl, mac-load-subagent-parent.jsonl; probe 2026-12-23):
//     user messages with no messageId, a slash command's arguments as a
//     chunk of their own, each thought and reply as one chunk under its
//     step, each tool call once as a tool_call in its last state; a turn
//     still streaming replays cut short (the store is written as items
//     stream);
//   - a call announced pending under one title and finished under another
//     (mac-trust-default-reject.jsonl lines 12, 16) — the "tool-turn"
//     prompt, the stable_keys probe's text, tool, text turn — its finished
//     "File <path>" title rendered relative to the PROCESS's working
//     directory, live and again on every replay, whatever the load's cwd
//     (probe 2026-12-23, agy 1.6.3: process cwd decides);
//   - session/list answering {sessionId, cwd, title, updatedAt} for every
//     prompted session, cwd the folder it was opened in (linux-list.jsonl;
//     probe 6: a never-prompted session isn't listed).
//
// Sessions persist as JSON files in $MADS_FAKE_AGY_DIR (agy's own store is
// private; the fake needs one only to serve load, fork and recall across
// processes), and every request the client sent is appended to
// requests.jsonl there with the process's working directory, so tests can
// assert the wire and where the reader ran. capturereplay_test.go
// adds the other mode: one committed capture served byte for byte.

import (
	"bufio"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/captures/linux-full.jsonl
var linuxFull string

func TestMain(m *testing.M) {
	// The real-binary smoke's stdio MCP server (smoke_test.go): agy spawns
	// this test binary with the sentinel as its only argument.
	if len(os.Args) == 2 && os.Args[1] == smokeMCPArg {
		smokeMCPMain()
		os.Exit(0)
	}
	if os.Getenv("MADS_FAKE_AGY") == "1" {
		if capture := os.Getenv("MADS_FAKE_AGY_CAPTURE"); capture != "" {
			fagReplayMain(capture)
		} else {
			fagMain()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fagFail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "fakeagy: "+format+"\n", args...)
	os.Exit(1)
}

type fagMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *fagError       `json:"error,omitempty"`
}

type fagError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func fagSend(m fagMessage) {
	m.JSONRPC = "2.0"
	raw, _ := json.Marshal(m)
	fmt.Println(string(raw))
}

// fagCaptured returns the result object of linux-full.jsonl's line n.
func fagCaptured(n int) map[string]any {
	lines := strings.Split(linuxFull, "\n")
	var entry struct {
		Msg struct {
			Result map[string]any `json:"result"`
		} `json:"msg"`
	}
	if n < 1 || n > len(lines) || json.Unmarshal([]byte(lines[n-1]), &entry) != nil || entry.Msg.Result == nil {
		fagFail("capture line %d has no result", n)
	}
	return entry.Msg.Result
}

func fagUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-a" + h[17:20] + "-" + h[20:]
}

// fagTurn is one stored conversation item, in the order agy replays them.
type fagTurn struct {
	Role  string `json:"role"` // "user", "agent", "thought" or "tool"
	Text  string `json:"text,omitempty"`
	MsgID string `json:"msgId,omitempty"`
	// Tool is a "tool" item's latest update, every field but
	// sessionUpdate: agy replays a call once, as it last stood.
	Tool map[string]any `json:"tool,omitempty"`
}

// fagSession is one stored conversation: its persona (the appended system
// prompt agy keeps with it) and its history.
type fagSession struct {
	// Cwd is the folder session/new (or fork) opened it in; a load never
	// changes it (probe 10).
	Cwd     string    `json:"cwd"`
	Persona string    `json:"persona"`
	History []fagTurn `json:"history"`
	Step    int       `json:"step"`
}

type fakeAgy struct {
	dir   string
	id    string
	sess  fagSession
	mode  string
	model string
	mcp   []string
	used  int
	msgs  chan fagMessage
	perm  int
	// forceAsk makes the next call ask whatever the mode (attempt-asked).
	forceAsk bool
}

func (f *fakeAgy) path(id string) string { return filepath.Join(f.dir, id+".json") }

func (f *fakeAgy) load(id string) (fagSession, bool) {
	raw, err := os.ReadFile(f.path(id))
	if err != nil {
		return fagSession{}, false
	}
	var s fagSession
	if json.Unmarshal(raw, &s) != nil {
		return fagSession{}, false
	}
	return s, true
}

// save writes the session atomically: a reader process may load it while
// a turn streams.
func (f *fakeAgy) save() {
	raw, _ := json.Marshal(f.sess)
	tmp := f.path(f.id) + "." + fagUUID()
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, f.path(f.id))
	}
}

func (f *fakeAgy) logRequest(m fagMessage) {
	if m.Method == "" {
		return
	}
	fh, err := os.OpenFile(filepath.Join(f.dir, "requests.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = fh.Close() }()
	raw, _ := json.Marshal(map[string]any{"method": m.Method, "params": m.Params, "processCwd": fagProcessCwd()})
	_, _ = fh.Write(append(raw, '\n'))
}

func fagMain() {
	if len(os.Args) == 5 && os.Args[1] == "conversations" && os.Args[2] == "clean" && os.Args[3] == "--yes" {
		fagClean(os.Args[4])
		return
	}
	if len(os.Args) != 2 || os.Args[1] != "acp" {
		fagFail("argv = %v, want exactly [acp] — the stock spawn", os.Args[1:])
	}
	dir := os.Getenv("MADS_FAKE_AGY_DIR")
	if dir == "" {
		fagFail("MADS_FAKE_AGY_DIR unset")
	}
	f := &fakeAgy{dir: dir, mode: "default", model: "gemini-helium-high", msgs: make(chan fagMessage)}
	go func() {
		defer close(f.msgs)
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			var m fagMessage
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				f.logRequest(m)
				f.msgs <- m
			}
		}
	}()
	f.serve()
}

// fagClean is `agy conversations clean --yes <id>`, the only other argv
// mads may run: the conversation's file goes; an unknown id prints "not
// found" and exits 1, as agy does. Every id asked for is logged to
// dir/cleaned.
func fagClean(id string) {
	dir := os.Getenv("MADS_FAKE_AGY_DIR")
	if dir == "" {
		fagFail("MADS_FAKE_AGY_DIR unset")
	}
	if fh, err := os.OpenFile(filepath.Join(dir, "cleaned"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		_, _ = fmt.Fprintln(fh, id)
		_ = fh.Close()
	}
	path := filepath.Join(dir, id+".json")
	if _, err := os.Stat(path); err != nil {
		fmt.Println("conversation " + id + " not found")
		os.Exit(1)
	}
	_ = os.Remove(path)
	fmt.Println("Deleted 1 conversation(s).")
}

// fagProcessCwd is this process's working directory, symlinks resolved
// (macOS /var → /private/var), the directory agy renders titles against.
func fagProcessCwd() string {
	wd, err := os.Getwd()
	if err != nil {
		fagFail("getwd: %v", err)
	}
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		wd = real
	}
	return wd
}

// fagFileTitle is agy's "File <path>" title for path, relative to the
// process's working directory.
func fagFileTitle(path string) string {
	rel, err := filepath.Rel(fagProcessCwd(), path)
	if err != nil {
		rel = path
	}
	return "File " + rel
}

func (f *fakeAgy) respond(id json.RawMessage, result any) {
	raw, _ := json.Marshal(result)
	fagSend(fagMessage{ID: id, Result: raw})
}

func (f *fakeAgy) respondErr(id json.RawMessage, code int, msg string) {
	fagSend(fagMessage{ID: id, Error: &fagError{Code: code, Message: msg}})
}

func (f *fakeAgy) update(u map[string]any) {
	params, _ := json.Marshal(map[string]any{"sessionId": f.id, "update": u})
	fagSend(fagMessage{Method: "session/update", Params: params})
}

func (f *fakeAgy) chunk(kind, text, msgID string) {
	u := map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": text}}
	if msgID != "" {
		u["messageId"] = msgID
	}
	f.update(u)
}

// sessionBody is the captured session/new result (linux-full.jsonl line
// 4) with this session's id and live selections.
func (f *fakeAgy) sessionBody() map[string]any {
	body := fagCaptured(4)
	body["sessionId"] = f.id
	if models, ok := body["models"].(map[string]any); ok {
		models["currentModelId"] = f.model
	}
	if modes, ok := body["modes"].(map[string]any); ok {
		modes["currentModeId"] = f.mode
	}
	return body
}

func (f *fakeAgy) modelKnown(id string) bool {
	models, _ := fagCaptured(4)["models"].(map[string]any)
	list, _ := models["availableModels"].([]any)
	for _, m := range list {
		if mm, ok := m.(map[string]any); ok && mm["modelId"] == id {
			return true
		}
	}
	return false
}

// openParams decodes what session/new, load and fork share.
type fagOpenParams struct {
	SessionID  string `json:"sessionId"`
	Cwd        string `json:"cwd"`
	MCPServers []struct {
		Name string `json:"name"`
	} `json:"mcpServers"`
	Meta struct {
		Antigravity struct {
			SystemPrompt struct {
				Append *string `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	} `json:"_meta"`
}

func (f *fakeAgy) open(p fagOpenParams) {
	f.mcp = nil
	for _, s := range p.MCPServers {
		// agy renames servers to identifier-safe names, keeping hyphens
		// (mac-mcp-stdio: "mads probe" → "mads_probe"; mac-mcp-links-*:
		// "mads-links" kept).
		f.mcp = append(f.mcp, strings.Map(func(r rune) rune {
			if r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return '_'
		}, s.Name))
	}
	// Only the antigravity namespace is honored (mac-persona.jsonl).
	if a := p.Meta.Antigravity.SystemPrompt.Append; a != nil {
		f.sess.Persona = *a
	}
}

func (f *fakeAgy) serve() {
	for m := range f.msgs {
		switch m.Method {
		case "initialize":
			f.respond(m.ID, fagCaptured(2))

		case "session/new":
			if os.Getenv("MADS_FAKE_AGY_SIGNED_OUT") == "1" {
				f.respondErr(m.ID, -32000, "Authentication required")
				continue
			}
			var p fagOpenParams
			_ = json.Unmarshal(m.Params, &p)
			if !filepath.IsAbs(p.Cwd) {
				f.respondErr(m.ID, -32602, "cwd must be absolute")
				continue
			}
			f.id = fagUUID()
			f.sess = fagSession{Cwd: p.Cwd}
			f.open(p)
			f.save()
			f.respond(m.ID, f.sessionBody())
			f.update(map[string]any{"sessionUpdate": "usage_update", "used": 0, "size": 1048576})

		case "session/load":
			var p fagOpenParams
			_ = json.Unmarshal(m.Params, &p)
			s, ok := f.load(p.SessionID)
			if !ok {
				f.respondErr(m.ID, -32002, "Session not found: "+p.SessionID)
				continue
			}
			f.id, f.sess = p.SessionID, s
			f.open(p) // a load's _meta replaces the kept persona
			f.save()
			f.replay(s.History)
			f.respond(m.ID, f.sessionBody())
			f.update(map[string]any{"sessionUpdate": "usage_update", "used": f.used, "size": 1048576})

		case "session/fork":
			var p fagOpenParams
			_ = json.Unmarshal(m.Params, &p)
			s, ok := f.load(p.SessionID)
			if !ok {
				f.respondErr(m.ID, -32002, "Session not found: "+p.SessionID)
				continue
			}
			// A fresh-process fork: the history is inherited, nothing is
			// replayed, and the model is the default again (probe).
			f.id, f.sess = fagUUID(), s
			f.sess.Cwd = p.Cwd
			f.open(p)
			f.save()
			f.respond(m.ID, f.sessionBody())

		case "session/set_mode":
			var p struct {
				ModeID string `json:"modeId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if !f.setMode(m.ID, p.ModeID) {
				continue
			}
			f.respond(m.ID, map[string]any{})

		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(m.Params, &p)
			switch p.ConfigID {
			case "mode":
				if !f.setMode(m.ID, p.Value) {
					continue
				}
			case "thought_level", "model":
			default:
				f.respondErr(m.ID, -32602, "unknown config option "+p.ConfigID)
				continue
			}
			f.respond(m.ID, map[string]any{})

		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if !f.modelKnown(p.ModelID) {
				f.respondErr(m.ID, -32602, "unknown model "+p.ModelID)
				continue
			}
			f.model = p.ModelID
			f.respond(m.ID, map[string]any{})

		case "session/prompt":
			f.prompt(m)

		case "session/cancel":
			// Nothing in flight outside the slow turn, which reads it itself.

		case "session/close":
			f.respond(m.ID, map[string]any{})

		case "session/list":
			f.respond(m.ID, map[string]any{"sessions": f.list()})

		default:
			if len(m.ID) > 0 {
				f.respondErr(m.ID, -32601, "Method not found: "+m.Method)
			}
		}
	}
}

// replay serves a stored history in agy's replay shape: a user message as
// one user_message_chunk — a slash command's arguments as a second one
// ("/compact", " keep only …" — probe 2026-12-23); a reply or a thought as
// one chunk under its step; a tool call as one tool_call in its last state
// (linux-load.jsonl line 5: status completed, rawOutput and content).
func (f *fakeAgy) replay(history []fagTurn) {
	for _, t := range history {
		switch t.Role {
		case "user":
			if cmd, args, ok := strings.Cut(t.Text, " "); ok && strings.HasPrefix(cmd, "/") {
				f.chunk("user_message_chunk", cmd, "")
				f.chunk("user_message_chunk", " "+args, "")
				continue
			}
			f.chunk("user_message_chunk", t.Text, "")
		case "agent":
			f.chunk("agent_message_chunk", t.Text, t.MsgID)
		case "thought":
			f.chunk("agent_thought_chunk", t.Text, t.MsgID)
		case "tool":
			u := map[string]any{"sessionUpdate": "tool_call"}
			for k, v := range t.Tool {
				u[k] = v
			}
			// agy re-renders a file call's title against this process's
			// directory, not the one the call ran in.
			if path, ok := u[fagTitlePath].(string); ok {
				u["title"] = fagFileTitle(path)
				delete(u, fagTitlePath)
			}
			f.update(u)
		}
	}
}

// list is session/list's sessions: every stored session with a prompt in
// its history, under the folder it was opened in.
func (f *fakeAgy) list() []map[string]any {
	paths, _ := filepath.Glob(filepath.Join(f.dir, "*.json"))
	out := []map[string]any{}
	for _, path := range paths {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		s, ok := f.load(id)
		if !ok || len(s.History) == 0 {
			continue
		}
		fi, _ := os.Stat(path)
		out = append(out, map[string]any{"sessionId": id, "cwd": s.Cwd, "title": "Fake title",
			"updatedAt": fi.ModTime().UTC().Format(time.RFC3339)})
	}
	return out
}

func (f *fakeAgy) setMode(id json.RawMessage, mode string) bool {
	switch mode {
	case "default", "accept-edits", "auto", "plan":
		f.mode = mode
		f.update(map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": mode})
		return true
	}
	f.respondErr(id, -32602, "unknown mode "+mode)
	return false
}

// usage is linux-full.jsonl line 16's per-turn usage; turnUsage rides the
// usage_update before the result (line 15).
var fagUsage = map[string]any{"inputTokens": 13896, "outputTokens": 290, "cachedReadTokens": 9201, "cachedWriteTokens": 0, "thoughtTokens": 213, "totalTokens": 23387}

func (f *fakeAgy) finish(id json.RawMessage, stop string, usage bool) {
	f.save()
	result := map[string]any{"stopReason": stop}
	if usage {
		f.update(map[string]any{"sessionUpdate": "usage_update", "used": f.used, "size": 1048576,
			"_meta": map[string]any{"antigravity": map[string]any{"turnUsage": fagUsage}}})
		result["usage"] = fagUsage
	}
	f.respond(id, result)
}

func (f *fakeAgy) nextStep() string {
	f.sess.Step += 2
	return fmt.Sprintf("step-%d", f.sess.Step)
}

// say streams a thought and a reply under one step, each in two chunks,
// stored as agy stores them: one item per run, the chunks joined
// (mac-persona-load-3-replace.jsonl lines 13-14: thought and text both
// step-7).
func (f *fakeAgy) say(text string) {
	msgID := f.nextStep()
	f.stream("thought", "agent_thought_chunk", msgID, "Considering ", "the request.")
	half := len(text) / 2
	f.stream("agent", "agent_message_chunk", msgID, text[:half], text[half:])
}

// stream sends chunks of one item and stores it, saving as it goes: agy's
// store holds an item while it streams (probe 2026-12-23: a load
// mid-stream replays the reply cut short).
func (f *fakeAgy) stream(role, kind, msgID string, chunks ...string) {
	f.sess.History = append(f.sess.History, fagTurn{Role: role, MsgID: msgID})
	item := &f.sess.History[len(f.sess.History)-1]
	for _, c := range chunks {
		if c == "" {
			continue
		}
		f.chunk(kind, c, msgID)
		item.Text += c
		f.save()
	}
}

func (f *fakeAgy) prompt(m fagMessage) {
	var p struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var text string
	for _, b := range p.Prompt {
		text += b.Text
	}
	if text == "/usage" {
		fagFail("the client sent /usage — mads must never ask agy for plan quota")
	}
	f.sess.History = append(f.sess.History, fagTurn{Role: "user", Text: text})
	f.save()
	f.update(map[string]any{"sessionUpdate": "session_info_update", "title": "Fake title"})
	f.used += 120

	switch {
	case strings.HasPrefix(text, "echo "):
		f.say("you said " + strings.TrimPrefix(text, "echo "))
	case text == "recall":
		var said []string
		for _, t := range f.sess.History {
			if t.Role == "user" && strings.HasPrefix(t.Text, "echo ") {
				said = append(said, strings.TrimPrefix(t.Text, "echo "))
			}
		}
		f.say("earlier you said: " + strings.Join(said, ", "))
	case text == "persona":
		f.say("persona: " + f.sess.Persona)
	case text == "mode":
		f.say("mode: " + f.mode)
	case text == "model":
		f.say("model: " + f.model)
	case text == "mcp":
		f.say("mcp: " + strings.Join(f.mcp, ","))
	case text == "auth":
		f.respondErr(m.ID, -32000, "Authentication required")
		return
	case strings.HasPrefix(text, "/compact"):
		// No compaction event on the wire: the ack and a drop in used.
		f.used = f.used / 2
		msgID := f.nextStep()
		f.stream("agent", "agent_message_chunk", msgID, "Context compacted.")
	case text == "tool-turn":
		// Text, one tool call, text — the stable_keys probe's turn — with
		// the call announced pending as "File a.txt" and finished as the
		// process-relative "File ../../../../tmp/…" title
		// (mac-trust-default-reject.jsonl lines 12, 16).
		msgID := f.nextStep()
		f.stream("agent", "agent_message_chunk", msgID, "I will write ", "the file.")
		f.sess.Step++
		f.pendingFirstWrite()
		f.say("wrote a.txt")
	case text == "slow":
		f.slow(m.ID)
		return
	case text == "search-web":
		// search_web, unasked in every mode: announced in_progress
		// (mac-default-search-web.jsonl); held until session/cancel.
		f.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call_1209", "kind": "search",
			"status": "in_progress", "title": "\"example\" on Web"})
		deadline := time.After(3 * time.Second)
		for {
			select {
			case mm, ok := <-f.msgs:
				if !ok {
					os.Exit(0)
				}
				if mm.Method != "session/cancel" {
					continue
				}
			case <-deadline:
			}
			f.finish(m.ID, "cancelled", false)
			return
		}
	case text == "attempt-write":
		f.say(f.tool("write_file", "edit", "File probe.txt", map[string]any{"Content": "x", "Path": "/tmp/fakeagy/probe.txt"}))
	case text == "attempt-command":
		f.say(f.tool("run_command", "execute", "touch b.txt", map[string]any{"CommandLine": "touch b.txt", "WaitMsBeforeAsync": 5000}))
	case strings.HasPrefix(text, "attempt-write-at "):
		// An edit with a target: agy announces the path as given and asks
		// with it resolved (mac-trust-default-allow.jsonl lines 12, 14 —
		// /tmp/… then /private/tmp/…); the fake sends it as given both times.
		path := strings.TrimPrefix(text, "attempt-write-at ")
		f.say(f.toolAt("write_file", "edit", "File "+filepath.Base(path), map[string]any{"Content": "x", "Path": path}, path))
	case strings.HasPrefix(text, "attempt-mcp-lazy "):
		// call_mcp_tool {ServerName, ToolName, Arguments}, kind execute,
		// on the i-th server as agy named it (mac-mcp-links-lazy.jsonl).
		srv := f.mcpServer(strings.TrimPrefix(text, "attempt-mcp-lazy "))
		f.say(f.tool("call_mcp_tool", "execute", "MCP Tool echo", map[string]any{"Arguments": map[string]any{"text": "hi"}, "ServerName": srv, "ToolName": "echo"}))
	case strings.HasPrefix(text, "attempt-mcp-eager "):
		// mcp_<server>_<tool>, kind other, arguments plus toolSummary
		// (mac-mcp-links-eager.jsonl).
		srv := f.mcpServer(strings.TrimPrefix(text, "attempt-mcp-eager "))
		f.say(f.tool("mcp_"+srv+"_echo", "other", "Run mcp_"+srv+"_echo", map[string]any{"text": "hi", "toolSummary": "Echo text"}))
	case strings.HasPrefix(text, "attempt-asked "):
		// "attempt-asked <name> <kind>": a call agy is made to ask about
		// whatever the mode — real agy runs search_web unasked
		// (mac-default-search-web.jsonl), so this stands in for a build
		// that asks, to show the gate's classification.
		var name, kind string
		_, _ = fmt.Sscan(strings.TrimPrefix(text, "attempt-asked "), &name, &kind)
		f.forceAsk = true
		f.say(f.tool(name, kind, "Run "+name, map[string]any{"query": "example"}))
	default:
		f.say("ok")
	}
	f.finish(m.ID, "end_turn", true)
}

// slow streams until session/cancel, then resolves "cancelled" with no
// usage (linux-full.jsonl lines 17-19).
func (f *fakeAgy) slow(id json.RawMessage) {
	msgID := f.nextStep()
	f.sess.History = append(f.sess.History, fagTurn{Role: "agent", MsgID: msgID})
	item := &f.sess.History[len(f.sess.History)-1]
	for i := 0; i < 400; i++ {
		c := fmt.Sprintf("%d\n", i+1)
		f.chunk("agent_message_chunk", c, msgID)
		item.Text += c
		f.save()
		select {
		case m, ok := <-f.msgs:
			if !ok {
				os.Exit(0)
			}
			if m.Method == "session/cancel" {
				f.finish(id, "cancelled", false)
				return
			}
		case <-time.After(5 * time.Millisecond):
		}
	}
	f.finish(id, "end_turn", true)
}

// asks reports whether agy asks before a call of kind in the current mode:
// default asks for edits and commands, accept-edits for commands only,
// auto for neither (mac-trust-*.jsonl).
func (f *fakeAgy) asks(kind string) bool {
	switch f.mode {
	case "default":
		// Eager MCP tools arrive as kind other and ask too
		// (mac-mcp-links-eager.jsonl line 16).
		return kind == "edit" || kind == "execute" || kind == "other"
	case "accept-edits":
		return kind == "execute"
	}
	return false
}

// mcpServer is the i-th MCP server's name as agy registered it.
func (f *fakeAgy) mcpServer(i string) string {
	var n int
	_, _ = fmt.Sscan(i, &n)
	if n < 0 || n >= len(f.mcp) {
		fagFail("no MCP server %s (have %v)", i, f.mcp)
	}
	return f.mcp[n]
}

// tool runs one tool call in agy's shape and returns the reply sentence.
func (f *fakeAgy) tool(name, kind, title string, input map[string]any) string {
	return f.runTool(name, kind, title, title, "", false, input, "")
}

// toolAt is tool with the call's spec locations (agy sets them on edits).
func (f *fakeAgy) toolAt(name, kind, title string, input map[string]any, location string) string {
	return f.runTool(name, kind, title, title, "", false, input, location)
}

// pendingFirstWrite is a write_file announced in its permission phase —
// tool_call status pending titled "File a.txt" — that runs and finishes
// under the title agy renders against the process's working directory
// (mac-trust-default-reject.jsonl lines 12, 15-16, with the allow outcome
// of mac-trust-default-allow.jsonl lines 13-17; probe 2026-12-23).
func (f *fakeAgy) pendingFirstWrite() {
	f.runTool("write_file", "edit", "File a.txt", "", fakeWritePath, true,
		map[string]any{"Content": "x", "Path": fakeWritePath}, "")
}

// fakeWritePath is pendingFirstWrite's target.
const fakeWritePath = "/tmp/fakeagy/a.txt"

// fagTitlePath marks a stored call whose title is "File <path>" rendered
// on each replay (replay); never on the wire.
const fagTitlePath = "fakeTitlePath"

// runTool streams one call: announced under title (status pending when
// pendingFirst, else in_progress), asked about when the mode asks, run and
// finished under finalTitle — or, with titlePath, under agy's "File …"
// title for that path, re-rendered on every replay. Each update is stored
// as the call's latest state, the way agy replays it.
func (f *fakeAgy) runTool(name, kind, title, finalTitle, titlePath string, pendingFirst bool, input map[string]any, location string) string {
	if titlePath != "" {
		finalTitle = fagFileTitle(titlePath)
	}
	f.perm++
	callID := fmt.Sprintf("call_%d", 3840062101950848000+f.perm)
	call := map[string]any{"toolCallId": callID, "name": name, "args": input, "kind": kind, "title": title, "rawInput": input}
	if location != "" {
		call["locations"] = []map[string]any{{"path": location}}
	}
	f.sess.History = append(f.sess.History, fagTurn{Role: "tool"})
	stored := len(f.sess.History) - 1
	with := func(fields map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range call {
			out[k] = v
		}
		for k, v := range fields {
			out[k] = v
		}
		return out
	}
	send := func(fields map[string]any) {
		u := with(fields)
		f.update(u)
		kept := map[string]any{}
		for k, v := range u {
			if k != "sessionUpdate" {
				kept[k] = v
			}
		}
		if titlePath != "" && u["title"] == finalTitle {
			kept[fagTitlePath] = titlePath
		}
		f.sess.History[stored].Tool = kept
		f.save()
	}
	first := "in_progress"
	if pendingFirst {
		first = "pending"
	}
	send(map[string]any{"sessionUpdate": "tool_call", "status": first})
	asked := f.forceAsk || f.asks(kind)
	f.forceAsk = false
	if asked {
		if !pendingFirst {
			send(map[string]any{"sessionUpdate": "tool_call_update", "status": "pending"})
		}
		reqID := json.RawMessage(fmt.Sprintf("%q", fmt.Sprint(f.perm)))
		params, _ := json.Marshal(map[string]any{
			"sessionId": f.id,
			"toolCall":  with(map[string]any{"sessionUpdate": "tool_call", "status": "pending"}),
			"options": []map[string]any{
				{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
			},
		})
		fagSend(fagMessage{ID: reqID, Method: "session/request_permission", Params: params})
		allowed := false
		for m := range f.msgs {
			if m.Method == "" && string(m.ID) == string(reqID) {
				var res struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				}
				_ = json.Unmarshal(m.Result, &res)
				allowed = res.Outcome.Outcome == "selected" && res.Outcome.OptionID == "allow"
				break
			}
		}
		call["title"] = finalTitle
		if !allowed {
			msg := fmt.Sprintf("permission check failed for %s: user denied permission for %s\nDo not attempt to circumvent this denial.", name, name)
			send(map[string]any{"sessionUpdate": "tool_call_update", "status": "failed",
				"content": []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": msg}}}})
			return "denied " + name
		}
		send(map[string]any{"sessionUpdate": "tool_call_update", "status": "in_progress"})
	}
	call["title"] = finalTitle
	content := []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": "Command exited with code 0."}}}
	if kind == "edit" {
		content = []map[string]any{{"type": "diff", "path": "/tmp/fakeagy/probe.txt", "newText": "x"}}
	}
	send(map[string]any{"sessionUpdate": "tool_call_update", "status": "completed", "rawOutput": map[string]any{}, "content": content})
	return "ran " + name
}
