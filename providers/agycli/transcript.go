package agycli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/drewkidwell/mads/providers/provider"
)

// Transcript implements provider.TranscriptReader over agy's own ACP
// replay — never its private store (design doc "Transcript"; Drew's rule:
// no reading anything under ~/.gemini/antigravity-cli/). A short-lived
// `agy acp` loads the ref and replays it, through the engine's live
// projection (acprpc.Engine.LoadTranscript); see readReplay for what is
// made of the rows. Plain Transcript carries no thinking rows; the keyed
// form (KeyedTranscript) does.
//
// A ref agy doesn't hold answers -32002 "Session not found" →
// provider.ErrTranscriptMissing (typed). agy missing, or signed out, is
// some other error: the store couldn't be read, so nobody is told the
// conversation is gone.
func (p *Provider) Transcript(ctx context.Context, ref string) ([]provider.Message, error) {
	rows, err := p.readReplay(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := rows[:0:0]
	for _, m := range rows {
		if m.Role != "thinking" {
			out = append(out, m)
		}
	}
	return out, nil
}

// KeyedTranscript implements provider.KeyedTranscriptReader: Transcript's
// rows plus a keyed Role "thinking" row for every agent_thought_chunk run
// agy replays, under the key its live EventThinking carried
// (mac-load-subagent-parent.jsonl line 5 = mac-subagent-watch.jsonl line
// 13, messageId step-1, same text).
func (p *Provider) KeyedTranscript(ctx context.Context, ref string) ([]provider.Message, error) {
	return p.readReplay(ctx, ref)
}

// No IncrementalTranscriptReader: session/load replays the whole
// conversation every time and ACP has no cursor, so TranscriptSince would
// only be Transcript again (the runner reads whole then, at each settle
// point — goose's export-fallback stance).

// readReplay is one session/load replay, projected:
//
//   - text, thinking and tool rows carry the engine's KeyModeMessageRun keys
//     — "step-N:<run>" and the toolCallId — which are agy's own ids and the
//     same live and on load (captures linux-full/linux-load, mac-subagent-
//     watch/mac-load-subagent-parent; probe 2026-12-23: every replayed
//     message's text equals the live chunks joined);
//   - a slash command's arguments, which agy replays as a chunk of their
//     own after the bare command ("/compact" then " keep only the word
//     ALPHA" — probe 2026-12-23), join the command's row: one prompt, one
//     user row;
//   - user rows are keyed by position, "user:turn-<n>" for the n-th user
//     message (1-based). ACP gives a user message no id and agy replays
//     its whole history on every load, compaction included (probe
//     2026-12-23: the pre-compaction turns still replay after /compact), so
//     the n-th user message stays the n-th; the session child matches
//     mads's sends to these rows on settle (runner userLabeler), as for
//     goose and hermes;
//   - a "/compact [focus]" prompt and its turn become one Role "compact"
//     row keyed "compact:turn-<n>", its Text agy's reply to the pass ("Context
//     compacted. Created files: …" — mac-compact-focus.jsonl lines 14-15),
//     with the turn's other rows dropped: the live stream reports the pass
//     as an EventCompact pair and never streams that reply, so it is a
//     marker on both sides, not a user turn and an answer;
//   - while a turn of this ref is in flight on a live session of this
//     provider, that turn is held back (holdBack): agy's replay mid-turn
//     carries the in-flight reply cut short under its final key.
func (p *Provider) readReplay(ctx context.Context, ref string) ([]provider.Message, error) {
	if ref == "" {
		return nil, fmt.Errorf("transcript: empty session ref")
	}
	// agy renders a file call's title ("File <path>") relative to its
	// PROCESS's working directory, on the live stream and again on every
	// replay; the load's cwd param doesn't enter into it (probe 2026-12-23,
	// agy 1.6.3: a session made in W, reloaded with process cwd W and load
	// cwd scratch → "File t.txt", as live; process cwd scratch and load cwd
	// W → "File ../ws/deep/er/t.txt"). So the reader runs agy in the
	// conversation's own folder (folder), the one its live agy ran in, or
	// stored titles wouldn't match live ones and stable keys and
	// stored_tool_display break for every call that names a path. The
	// engine uses one directory for both the process and the load's cwd;
	// the load's cwd only decides where later commands run, and the reader
	// runs none — it closes right after the replay. A folder this provider
	// can't learn, or one that is gone (a removed worktree), falls back to
	// a scratch dir: the read still works, and a path-naming title may
	// differ from the one shown live.
	scratch, err := os.MkdirTemp("", "mads-agy-read-")
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	dir := p.folder(ctx, ref, scratch)
	rows, err := p.engine().LoadTranscript(ctx, ref, dir)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", typed(err, p.DefaultAccount()))
	}
	rows = keyUsers(joinCommandArgs(rows))
	rows = p.live.holdBack(ref, rows)
	return foldCompactions(rows), nil
}

// bareCommand is a user chunk that is only a slash command, the shape agy
// replays a command with arguments in (two chunks).
var bareCommand = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9_-]*$`)

// joinCommandArgs joins a bare slash command's row and the user chunk right
// after it that starts with whitespace — the command's arguments, replayed
// apart.
func joinCommandArgs(rows []provider.Message) []provider.Message {
	out := rows[:0:0]
	for _, m := range rows {
		if n := len(out); n > 0 && m.Role == "user" && out[n-1].Role == "user" &&
			bareCommand.MatchString(out[n-1].Text) && m.Text != "" && (m.Text[0] == ' ' || m.Text[0] == '\t' || m.Text[0] == '\n') {
			out[n-1].Text += m.Text
			continue
		}
		out = append(out, m)
	}
	return out
}

// keyUsers keys every user row by its position among the user rows.
func keyUsers(rows []provider.Message) []provider.Message {
	n := 0
	for i := range rows {
		if rows[i].Role == "user" {
			n++
			rows[i].Key = "user:turn-" + strconv.Itoa(n)
		}
	}
	return rows
}

// isCompactCommand is the runner's rule for a compaction prompt (and the
// engine's: Config.CompactCommand plus optional focus).
func isCompactCommand(text string) bool {
	t := strings.TrimSpace(text)
	return t == "/compact" || strings.HasPrefix(t, "/compact ")
}

// foldCompactions turns each "/compact" turn into one Role "compact" row.
func foldCompactions(rows []provider.Message) []provider.Message {
	out := rows[:0:0]
	compact := -1 // index in out of the open compaction's row
	for _, m := range rows {
		switch {
		case m.Role == "user" && isCompactCommand(m.Text):
			out = append(out, provider.Message{
				Role:    "compact",
				Key:     "compact:" + strings.TrimPrefix(m.Key, "user:"),
				Compact: &provider.CompactMarker{Trigger: "manual"},
			})
			compact = len(out) - 1
		case m.Role == "user":
			compact = -1
			out = append(out, m)
		case compact >= 0:
			if m.Role == "agent" && m.Text != "" {
				if out[compact].Text != "" {
					out[compact].Text += "\n\n"
				}
				out[compact].Text += m.Text
			}
		default:
			out = append(out, m)
		}
	}
	return out
}

// folder is the conversation's own folder, for the reader's process: the
// cwd this provider started it with (liveSessions.folders — kept after
// the session ends), else session/list's cwd for it (remembered — a
// conversation never changes folders), else scratch. A folder that no
// longer exists is scratch too. A failed listing (agy missing, signed
// out) is not an error here: the load that follows reports it.
func (p *Provider) folder(ctx context.Context, ref, scratch string) string {
	dir, ok := p.live.folder(ref)
	if !ok {
		if list, err := p.engine().ListSessions(ctx, scratch); err == nil {
			for _, s := range list {
				if s.SessionID == ref && s.Cwd != "" {
					dir, ok = s.Cwd, true
					p.live.remember(ref, dir)
					break
				}
			}
		}
	}
	if !ok {
		return scratch
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return scratch
	}
	return dir
}

// inFlighter is what the engine's live session offers for holdBack
// (acprpc streamSession.InFlightPrompt / Done).
type inFlighter interface {
	Ref() string
	InFlightPrompt() (string, bool)
	Done() <-chan struct{}
}

// liveSessions are the sessions this provider started that are still
// running, for holdBack, and the folder of every conversation this
// provider started or listed, for the reader's process (folder). The zero
// value is ready.
type liveSessions struct {
	mu   sync.Mutex
	list []inFlighter
	// folders maps a ref to its conversation's folder, absolute: the cwd
	// Start ran agy in (the engine absolutizes it the same way), or
	// session/list's. Not pruned with list — a read after the session ends
	// needs it most — and one short path per conversation.
	folders map[string]string
}

func (l *liveSessions) add(s provider.Session, cwd string) {
	if abs, err := filepath.Abs(cwd); err == nil {
		l.remember(s.Ref(), abs)
	}
	f, ok := s.(inFlighter)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	l.list = append(l.list, f)
}

func (l *liveSessions) remember(ref, dir string) {
	if ref == "" || dir == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.folders == nil {
		l.folders = make(map[string]string)
	}
	l.folders[ref] = dir
}

func (l *liveSessions) folder(ref string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dir, ok := l.folders[ref]
	return dir, ok
}

func (l *liveSessions) pruneLocked() {
	kept := l.list[:0]
	for _, f := range l.list {
		select {
		case <-f.Done():
		default:
			kept = append(kept, f)
		}
	}
	clear(l.list[len(kept):])
	l.list = kept
}

// holdBack drops the in-flight turn of ref from rows: from its user row on,
// when a live session of ref has a prompt in flight and the last user row
// is that prompt (by text — a guard, not an identity: until agy has stored
// the prompt, the last user row is the previous turn's, which stays). agy
// replays an in-flight reply cut short under the key its finished row will
// have (probe 2026-12-23: 455 of 2291 characters mid-stream), and a stored
// row settles the live item with its key, so a partial row must never be
// read while its turn runs. The held-back rows settle at the turn's end
// (Config.Settle.PromptResponse).
func (l *liveSessions) holdBack(ref string, rows []provider.Message) []provider.Message {
	l.mu.Lock()
	l.pruneLocked()
	var prompts []string
	for _, f := range l.list {
		if f.Ref() != ref {
			continue
		}
		if text, ok := f.InFlightPrompt(); ok {
			prompts = append(prompts, strings.TrimSpace(text))
		}
	}
	l.mu.Unlock()
	if len(prompts) == 0 {
		return rows
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Role != "user" {
			continue
		}
		for _, text := range prompts {
			if strings.TrimSpace(rows[i].Text) == text {
				return rows[:i]
			}
		}
		return rows
	}
	return rows
}
