package agycli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/conformance"
	"github.com/drewkidwell/mads/providers/provider"
)

// fileTitle is the fake's (and agy's) "File <path>" title for
// fakeWritePath seen from dir: relative to the process's directory.
func fileTitle(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(real, fakeWritePath)
	if err != nil {
		t.Fatal(err)
	}
	return "File " + rel
}

// realDir is dir with symlinks resolved, as the fake logs its cwd.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// storedToolTitles is every tool row's title.
func storedToolTitles(rows []provider.Message) []string {
	var out []string
	for _, m := range rows {
		if m.Role == "tool" && m.Tool != nil {
			out = append(out, m.Tool.Title)
		}
	}
	return out
}

// liveToolTitles is the last title each call showed on the stream.
func liveToolTitles(events []provider.Event) []string {
	var out []string
	last := map[string]int{}
	for _, ev := range events {
		if ev.Kind != provider.EventToolUse || ev.Tool == nil {
			continue
		}
		if i, ok := last[ev.Tool.ID]; ok {
			out[i] = ev.Tool.Title
			continue
		}
		last[ev.Tool.ID] = len(out)
		out = append(out, ev.Tool.Title)
	}
	return out
}

func rowsSummary(rows []provider.Message) string {
	var out []string
	for _, m := range rows {
		out = append(out, m.Role+"="+m.Key)
	}
	return strings.Join(out, " ")
}

// The reader's projection over the scripted fake: positional user keys,
// the engine's keys on text, thinking and tool rows, a /compact turn as one
// compact row, thinking only on the keyed form — and the reading process
// sends initialize, a bare session/load and session/close, nothing that
// would write to the conversation.
func TestTranscriptProjection(t *testing.T) {
	dir, work := t.TempDir(), t.TempDir()
	p := testProvider(t, dir)
	sess := startSession(t, p, provider.StartOptions{Trust: provider.TrustFull, SystemPrompt: "be brief", Cwd: work})
	sendTurn(t, sess, "echo one")
	sendTurn(t, sess, "tool-turn")
	if err := sess.(provider.Compactor).Compact(context.Background(), "keep only the word one"); err != nil {
		t.Fatal(err)
	}
	drainTurn(t, sess)
	sendTurn(t, sess, "echo two")
	ref := sess.Ref()
	_ = sess.Close()

	keyed, err := p.KeyedTranscript(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	want := "user=user:turn-1 thinking=step-2:0 agent=step-2:1 " +
		"user=user:turn-2 agent=step-4:0 tool=call_3840062101950848001 tool_result=call_3840062101950848001 thinking=step-7:0 agent=step-7:1 " +
		"compact=compact:turn-3 " +
		"user=user:turn-4 thinking=step-11:0 agent=step-11:1"
	if got := rowsSummary(keyed); got != want {
		t.Fatalf("keyed rows\n got %s\nwant %s", got, want)
	}
	if errs := conformance.KeylessRows(keyed); len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, m := range keyed {
		switch m.Role {
		case "compact":
			if m.Text != "Context compacted." || m.Compact == nil || m.Compact.Trigger != "manual" {
				t.Fatalf("compact row = %+v", m)
			}
		case "tool":
			if m.Tool.Title != fileTitle(t, work) || m.Tool.Kind != provider.ToolKindEdit {
				t.Fatalf("stored tool display = %q %q, want the finished call's", m.Tool.Kind, m.Tool.Title)
			}
		}
	}

	plain, err := p.Transcript(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsSummary(plain); strings.Contains(got, "thinking") || len(plain) != len(keyed)-3 {
		t.Fatalf("plain rows = %s", got)
	}

	reqs := requests(t, dir)
	last := 0
	for i, r := range reqs {
		if r.Method == "initialize" {
			last = i
		}
	}
	var methods []string
	for _, r := range reqs[last:] {
		methods = append(methods, r.Method)
	}
	if got := strings.Join(methods, ","); got != "initialize,session/load,session/close" {
		t.Fatalf("the reader sent %s", got)
	}
	if _, has := metaAppend(t, reqs[last+1].Params); has {
		t.Fatal("the reader's load carried _meta: a read must not replace the persona")
	}
	// The live-session tracker knew the folder: the reader ran agy there,
	// with no session/list.
	if got := reqs[last].ProcessCwd; got != realDir(t, work) {
		t.Fatalf("the reader ran in %s, want the conversation's folder %s", got, realDir(t, work))
	}
}

// A reader that didn't start the conversation (another provider instance
// — the Router's fallback) learns its folder from session/list and runs agy
// there, so a path-naming title reads as it did live; a second read reuses
// the folder without listing again.
func TestTranscriptFolderFromSessionList(t *testing.T) {
	dir, work := t.TempDir(), t.TempDir()
	p := testProvider(t, dir)
	sess := startSession(t, p, provider.StartOptions{Cwd: work, Keyed: true})
	live := liveToolTitles(sendTurn(t, sess, "tool-turn"))
	ref := sess.Ref()
	_ = sess.Close()

	other := testProvider(t, dir)
	for i, want := range []string{
		"initialize,session/list,initialize,session/load,session/close",
		"initialize,session/load,session/close", // the folder remembered
	} {
		before := len(requests(t, dir))
		rows, err := other.KeyedTranscript(context.Background(), ref)
		if err != nil {
			t.Fatal(err)
		}
		if got, live := strings.Join(storedToolTitles(rows), "|"), strings.Join(live, "|"); got != live || live != fileTitle(t, work) {
			t.Fatalf("read %d: stored titles %q, live %q (want %q)", i, got, live, fileTitle(t, work))
		}
		var trail []string
		for _, r := range requests(t, dir)[before:] {
			trail = append(trail, r.Method)
			if r.Method == "session/load" && r.ProcessCwd != realDir(t, work) {
				t.Fatalf("read %d: the load ran in %s, want %s", i, r.ProcessCwd, realDir(t, work))
			}
		}
		if got := strings.Join(trail, ","); got != want {
			t.Fatalf("read %d: reader sent %s, want %s", i, got, want)
		}
	}
}

// A conversation whose folder is gone (a removed worktree) still reads,
// from a scratch dir — whether the folder came from the tracker or from
// session/list — and its path-naming title then follows the scratch dir,
// not the live one (the accepted fallback).
func TestTranscriptMissingFolderFallsBackToScratch(t *testing.T) {
	for _, tracked := range []bool{true, false} {
		dir := t.TempDir()
		work := filepath.Join(t.TempDir(), "worktree")
		if err := os.Mkdir(work, 0o755); err != nil {
			t.Fatal(err)
		}
		p := testProvider(t, dir)
		sess := startSession(t, p, provider.StartOptions{Cwd: work, Keyed: true})
		live := liveToolTitles(sendTurn(t, sess, "tool-turn"))
		ref := sess.Ref()
		_ = sess.Close()
		if err := os.RemoveAll(work); err != nil {
			t.Fatal(err)
		}
		reader := p
		if !tracked {
			reader = testProvider(t, dir)
		}
		rows, err := reader.KeyedTranscript(context.Background(), ref)
		if err != nil {
			t.Fatalf("tracked=%v: %v", tracked, err)
		}
		reqs := requests(t, dir)
		load := reqs[len(reqs)-2]
		if load.Method != "session/load" || !strings.Contains(filepath.Base(load.ProcessCwd), "mads-agy-read-") {
			t.Fatalf("tracked=%v: load %s ran in %s, want a scratch dir", tracked, load.Method, load.ProcessCwd)
		}
		got := storedToolTitles(rows)
		if len(got) != 1 || got[0] != "File "+mustRel(t, load.ProcessCwd, fakeWritePath) || got[0] == live[0] {
			t.Fatalf("tracked=%v: stored titles %q, live %q: want the scratch-relative title", tracked, got, live)
		}
	}
}

func mustRel(t *testing.T, base, target string) string {
	t.Helper()
	rel, err := filepath.Rel(base, target)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// A turn in flight is held back: agy's store has its reply cut short under
// the key the finished row will carry, which would settle the live item
// early. Once the turn ends the reader serves it.
func TestTranscriptHoldsBackTheTurnInFlight(t *testing.T) {
	p := testProvider(t, t.TempDir())
	sess := startSession(t, p, provider.StartOptions{Keyed: true})
	sendTurn(t, sess, "echo before")
	if err := sess.Send(context.Background(), "slow"); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 20; {
		if ev := <-sess.Events(); ev.Kind == provider.EventText {
			n++
		}
	}
	mid, err := p.KeyedTranscript(context.Background(), sess.Ref())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rowsSummary(mid), "user=user:turn-1 thinking=step-2:0 agent=step-2:1"; got != want {
		t.Fatalf("mid-turn rows %s, want only the finished turn %s", got, want)
	}
	// A reader with no live session of this ref (the Router's fallback)
	// sees the store as it stands, partial reply included.
	other := testProvider(t, "")
	other.cfg = p.cfg
	if rows, err := other.KeyedTranscript(context.Background(), sess.Ref()); err != nil || !strings.Contains(rowsSummary(rows), "user=user:turn-2") {
		t.Fatalf("unheld read = %s, %v", rowsSummary(rows), err)
	}
	if err := sess.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	drainTurn(t, sess)
	after, err := p.KeyedTranscript(context.Background(), sess.Ref())
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsSummary(after); !strings.HasSuffix(got, "user=user:turn-2 agent=step-4:0") {
		t.Fatalf("after the turn: %s", got)
	}
}

func TestTranscriptUnknownRefIsMissing(t *testing.T) {
	_, err := testProvider(t, t.TempDir()).Transcript(context.Background(), "00000000-0000-4000-8000-000000000000")
	if !errors.Is(err, provider.ErrTranscriptMissing) {
		t.Fatalf("err = %v, want ErrTranscriptMissing", err)
	}
}

// joinCommandArgs joins only a bare command and an argument chunk; two
// user messages in a row (a /compact with no reply, then a prompt) stay two.
func TestJoinCommandArgs(t *testing.T) {
	rows := joinCommandArgs([]provider.Message{
		{Role: "user", Text: "/compact"}, {Role: "user", Text: " keep only the word ALPHA"},
		{Role: "user", Text: "/compact"}, {Role: "user", Text: "hello"},
		{Role: "user", Text: "say /compact"}, {Role: "user", Text: " later"},
	})
	var got []string
	for _, m := range rows {
		got = append(got, m.Text)
	}
	if want := "/compact keep only the word ALPHA|/compact|hello|say /compact| later"; strings.Join(got, "|") != want {
		t.Fatalf("rows = %q", got)
	}
}

// A call announced as "File a.txt" and finished as "File ../../../../tmp/…"
// is shown again with the finished title on a keyed session — the title
// agy's replay keeps — and only there: the plain stream is unchanged.
func TestKeyedStreamReshowsAFinishedCallsTitle(t *testing.T) {
	for _, keyed := range []bool{false, true} {
		work := t.TempDir()
		sess := startSession(t, testProvider(t, t.TempDir()), provider.StartOptions{Keyed: keyed, Cwd: work})
		var titles []string
		for _, ev := range sendTurn(t, sess, "tool-turn") {
			if ev.Kind == provider.EventToolUse {
				titles = append(titles, ev.Tool.Title)
			}
		}
		want := "File a.txt"
		if keyed {
			want += "|" + fileTitle(t, work)
		}
		if got := strings.Join(titles, "|"); got != want {
			t.Fatalf("keyed=%v: tool_use titles %q, want %q", keyed, got, want)
		}
	}
}
