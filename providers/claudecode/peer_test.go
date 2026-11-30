package claudecode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// replayStream runs a captured --replay-user-messages stream through a
// streamSession the way the live transport sees it: mads's own sends (the
// replayed user lines with no origin) go through Send first, as they did when
// captured, so the turn bookkeeping is the real one.
func replayStream(t *testing.T, name string) (*streamSession, []provider.Event) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	s := &streamSession{events: make(chan provider.Event, 1024), announced: make(chan string, 1), stdin: discardWriteCloser{}}
	var evs []provider.Event
	drain := func() {
		for {
			select {
			case ev := <-s.events:
				evs = append(evs, ev)
			default:
				return
			}
		}
	}
	for _, ln := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if l := parseWireLine(t, ln); l.Type == "user" && l.IsReplay && l.Origin == nil {
			if err := s.Send(context.Background(), "replayed"); err != nil {
				t.Fatal(err)
			}
		}
		s.handleLine([]byte(ln))
		drain()
	}
	return s, evs
}

func ofKind(evs []provider.Event, k provider.EventKind) []provider.Event {
	var out []provider.Event
	for _, ev := range evs {
		if ev.Kind == k {
			out = append(out, ev)
		}
	}
	return out
}

// testdata/stream-peer-idle.jsonl (claude-code 2.1.285, haiku, two processes
// in bypassPermissions): mads's own turn, a peer message arriving idle (the
// CLI runs a turn for it), a turn that leaves a background sleep running, the
// unprompted turn its completion triggers, and a message from a
// default-mode sender the CLI held.
func TestPeerIdleStream(t *testing.T) {
	s, evs := replayStream(t, "stream-peer-idle.jsonl")

	if got := s.PeerAddress(); got != "uds:/tmp/cc-socks/77585.sock" {
		t.Errorf("PeerAddress = %q, want uds: + the init line's messaging_socket_path", got)
	}

	in := ofKind(evs, provider.EventInbound)
	if len(in) != 2 {
		t.Fatalf("inbound events = %+v, want the delivered message and the held one (own sends echo nothing)", in)
	}
	got := in[0]
	want := provider.Inbound{Channel: "peer", From: "uds:/tmp/cc-socks/77987.sock", FromName: "a-3c"}
	if got.Inbound == nil || *got.Inbound != want || got.Text != "PROBE-IDLE hello from A, reply with just: ack" {
		t.Errorf("delivered = %+v %q, want %+v with the bare body", got.Inbound, got.Text, want)
	}
	held := in[1]
	wantHeld := provider.Inbound{Channel: "peer", From: "uds:/tmp/cc-socks/78354.sock", FromName: "a-6f", State: "held", HoldReason: "mode-mismatch"}
	if held.Inbound == nil || *held.Inbound != wantHeld || held.Text != "" {
		t.Errorf("held = %+v %q, want %+v", held.Inbound, held.Text, wantHeld)
	}

	// One end per turn the CLI ran: mads's two, the peer's, and the
	// background completion's unprompted one.
	if n := len(ofKind(evs, provider.EventTurnEnd)); n != 4 {
		t.Errorf("turn ends = %d, want 4", n)
	}
	// The peer's turn opened like a Send: the turn end after the inbound
	// event closes exactly it.
	var order []provider.EventKind
	for _, ev := range evs {
		if ev.Kind == provider.EventInbound || ev.Kind == provider.EventTurnEnd {
			order = append(order, ev.Kind)
		}
	}
	wantOrder := []provider.EventKind{provider.EventTurnEnd, provider.EventInbound, provider.EventTurnEnd, provider.EventTurnEnd, provider.EventTurnEnd, provider.EventInbound}
	if strings.Join(kinds(order), ",") != strings.Join(kinds(wantOrder), ",") {
		t.Errorf("inbound/turn-end order = %v, want %v", order, wantOrder)
	}
}

func kinds(ks []provider.EventKind) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

// testdata/stream-peer-mid.jsonl: a peer message arriving while mads's turn
// runs a 30s tool call. The CLI echoes it after the tool's result, inside
// the same turn, and the turn ends once.
func TestPeerMidTurnStream(t *testing.T) {
	_, evs := replayStream(t, "stream-peer-mid.jsonl")
	in := ofKind(evs, provider.EventInbound)
	if len(in) != 1 || in[0].Inbound.FromName != "a-5f" || in[0].Text != "PROBE-MID hello mid-turn from A" {
		t.Fatalf("inbound = %+v, want the one mid-turn message", in)
	}
	if n := len(ofKind(evs, provider.EventTurnEnd)); n != 2 {
		t.Errorf("turn ends = %d, want 2 (mads's first turn, then the one the message landed in)", n)
	}
}

// testdata/stream-task-absorbed-send.jsonl (claude-code 2.1.285, haiku): mads's
// turn leaves a background sleep running and ends; the sleep's completion
// makes the CLI run a turn of its own, and a message mads sends while that
// turn runs is folded into it (its replay lands after the running tool's
// result) instead of getting a turn of its own. The task-notification result
// is the only end the CLI writes for both. Before the fix the send opened a
// turn, that result read as an in-turn continuation and was suppressed, and
// nothing ever ended the turn again: ses_359adef5b1c66ed5, 2026-10-25, a
// linked leader's message landing in a self-started turn left the session on
// "Thinking…" with every later turn end dropped.
func TestSendAbsorbedIntoUnpromptedTurn(t *testing.T) {
	s, evs := replayStream(t, "stream-task-absorbed-send.jsonl")
	if n := len(ofKind(evs, provider.EventTurnEnd)); n != 2 {
		t.Fatalf("turn ends = %d, want 2 (mads's turn, then the self-started one the send landed in)", n)
	}
	if s.turnOpen || s.unprompted {
		t.Errorf("after the last result: turnOpen=%v unprompted=%v, want both false", s.turnOpen, s.unprompted)
	}
}

// The same capture with the send moved earlier: into the gap between the
// self-started turn's init line and its first assistant line, while the
// model is still thinking. The CLI folds it in all the same, but no
// assistant line has marked the turn as the CLI's yet, so before the fix the
// send opened a turn and the turn's only result was suppressed:
// ses_aec91da75bd9e1f9, 2026-11-24, sent 1.1s into a notification turn whose
// first assistant line came 8.6s in.
func TestSendBeforeUnpromptedTurnsFirstOutput(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "stream-task-absorbed-send.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := &streamSession{events: make(chan provider.Event, 1024), announced: make(chan string, 1), stdin: discardWriteCloser{}}
	inits, sent := 0, false
	for _, ln := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		l := parseWireLine(t, ln)
		// mads's first turn: sent ahead of the CLI's init, as on the wire.
		if l.Type == "system" && l.Subtype == "init" {
			if inits++; inits == 1 {
				if err := s.Send(context.Background(), "first"); err != nil {
					t.Fatal(err)
				}
			}
		}
		// The absorbed send, once the self-started turn's init is in but
		// before any of its assistant lines.
		if inits == 2 && !sent && l.Type == "assistant" {
			sent = true
			if err := s.Send(context.Background(), "mid-think"); err != nil {
				t.Fatal(err)
			}
			if s.turnOpen {
				t.Fatalf("send inside the self-started turn opened a turn")
			}
		}
		s.handleLine([]byte(ln))
	}
	if !sent {
		t.Fatal("fixture has no self-started turn to send into")
	}
	if n := len(drainTurnEnds(s)); n != 2 {
		t.Fatalf("turn ends = %d, want 2 (mads's turn, then the self-started one the send landed in)", n)
	}
	if s.turnOpen || s.unprompted || s.starting {
		t.Errorf("after the last result: turnOpen=%v unprompted=%v starting=%v, want all false", s.turnOpen, s.unprompted, s.starting)
	}
}

// A peer message that lands idle with no turn mads opened: the turn the CLI
// runs for it ends exactly once, on its origin-"peer" result line.
func TestPeerIdleArrivalEndsOnce(t *testing.T) {
	s := &streamSession{events: make(chan provider.Event, 16), announced: make(chan string, 1), stdin: discardWriteCloser{}}
	s.handleLine([]byte(`{"type":"user","isReplay":true,"message":{"role":"user","content":"Another Claude session sent a message:\n<cross-session-message from=\"uds:/tmp/cc-socks/1.sock\" from-name=\"x\">\nhi\n</cross-session-message>"},"origin":{"kind":"peer","from":"uds:/tmp/cc-socks/1.sock","name":"x","body":"hi"}}`))
	s.handleLine([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]}}`))
	// A background continuation inside the peer's turn stays silent.
	s.handleLine([]byte(`{"type":"result","subtype":"success","origin":{"kind":"task-notification"}}`))
	s.handleLine([]byte(`{"type":"result","subtype":"success","origin":{"kind":"peer","from":"uds:/tmp/cc-socks/1.sock"},"usage":{"input_tokens":1}}`))
	if n := len(drainTurnEnds(s)); n != 1 {
		t.Fatalf("turn ends = %d, want 1", n)
	}
}

// mads's own send, echoed back by --replay-user-messages, says nothing new.
func TestOwnReplayIsSilent(t *testing.T) {
	l := parseWireLine(t, `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"hello"}]},"session_id":"s","parent_tool_use_id":null,"isReplay":true}`)
	if evs := l.events(false, true); len(evs) != 0 {
		t.Errorf("own replay events = %+v, want none", evs)
	}
	// The hold's follow-up ("dropped") is bookkeeping too.
	l = parseWireLine(t, `{"type":"system","subtype":"peer_message_hold","state":"dropped","from":"uds:/tmp/cc-socks/2.sock","from_name":"a-6f","outcome":"discarded"}`)
	if evs := l.events(false, true); len(evs) != 0 {
		t.Errorf("dropped hold events = %+v, want none", evs)
	}
}

// Both transcript shapes of a peer message (testdata/transcript_peer.jsonl,
// built from real claude-code 2.1.285 lines with the bodies replaced): the
// idle arrival's isMeta user line and the mid-turn queued_command
// attachment, with and without an origin. A message recorded twice renders
// once; other isMeta lines stay out, and a non-peer queued command is the
// human's own mid-turn send (TestQueuedPromptTranscript).
func TestPeerTranscript(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "transcript_peer.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	msgs, err := normalizeTranscript(f)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ role, text, from, name string }
	var got []row
	for _, m := range msgs {
		r := row{role: m.Role, text: m.Text}
		if m.Inbound != nil {
			r.from, r.name = m.Inbound.From, m.Inbound.FromName
			if m.Inbound.Channel != "peer" {
				t.Errorf("channel = %q, want peer", m.Inbound.Channel)
			}
		}
		got = append(got, r)
	}
	want := []row{
		{role: "user", text: "Please start the study."},
		{role: "agent", text: "Started."},
		{role: "inbound", text: "Supervisor here. Confirm you are the study session, then proceed.", from: "uds:/tmp/cc-socks/64861.sock", name: "repo-9c"},
		{role: "agent", text: "Confirmed."},
		{role: "user", text: "Now run the counts."},
		{role: "inbound", text: "Rulings on your questions. Build on the prior work; don't restart.", from: "uds:/tmp/cc-socks/64861.sock", name: "repo-9c"},
		{role: "inbound", text: "Second sender, tag only.", from: "uds:/tmp/cc-socks/70001.sock", name: "a-b6"},
		{role: "user", text: "also check the logs"},
		{role: "agent", text: "Counts done."},
	}
	if len(got) != len(want) {
		t.Fatalf("messages =\n%+v\nwant\n%+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("message %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if msgs[2].Timestamp.IsZero() {
		t.Error("inbound entry lost its timestamp")
	}
	// Keyed by the stored line's uuid: the client merges turn-end pages by
	// key, and a keyless row there gets a page-positional one that drifts.
	keys := map[string]bool{}
	for _, m := range msgs {
		if m.Role != "inbound" {
			continue
		}
		if m.Key == "" || keys[m.Key] {
			t.Errorf("inbound %q key = %q, want a unique line uuid", m.Text, m.Key)
		}
		keys[m.Key] = true
	}
	if msgs[2].Key != "0f0ef6c2-a163-4ded-967b-0c132cb9e17a" {
		t.Errorf("idle inbound key = %q, want its user line's uuid", msgs[2].Key)
	}
}

// Two records that both carry a msg_id are one message only when the ids
// match: the same words sent twice are two messages.
func TestPeerSeenKeepsRepeatedWords(t *testing.T) {
	var p peerSeen
	in := &provider.Inbound{Channel: "peer", From: "uds:a"}
	if p.repeat(in, "ok", "m1") || p.repeat(in, "ok", "m2") {
		t.Error("two ids with the same body deduped")
	}
	if !p.repeat(in, "ok", "m1") {
		t.Error("same id twice not deduped")
	}
	if !p.repeat(in, "ok", "") {
		t.Error("an id-less record of a seen body not deduped")
	}
}

// A subagent's SendMessage to its parent (claude-code 2.1.285, from a real
// transcript with the body replaced): the origin's senderTaskId is the
// subagent's agent id, carried as Inbound.SenderTask for the resolver to
// match against the session's delegates. Both stored shapes carry it.
func TestPeerSenderTask(t *testing.T) {
	origin := `{"kind":"peer","from":"a3194e0e0618fa6af","senderTaskId":"a3194e0e0618fa6af","name":"general-purpose","body":"Keep-awake loop running."}`
	lines := `{"type":"user","uuid":"u-1","timestamp":"2026-11-28T23:40:52.932Z","isMeta":true,"origin":` + origin + `,"message":{"role":"user","content":"Another Claude session sent a message:\n<agent-message from=\"a3194e0e0618fa6af\">\nKeep-awake loop running.\n</agent-message>"}}
{"type":"attachment","uuid":"att-1","timestamp":"2026-11-28T23:41:00Z","attachment":{"type":"queued_command","prompt":"<agent-message from=\"a3194e0e0618fa6af\">\nSecond note.\n</agent-message>","origin":{"kind":"peer","from":"a3194e0e0618fa6af","senderTaskId":"a3194e0e0618fa6af","name":"general-purpose","body":"Second note.","msg_id":"m-2"}}}
`
	msgs, err := normalizeTranscript(strings.NewReader(lines))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %+v, want two inbound rows", msgs)
	}
	for _, m := range msgs {
		if m.Role != "inbound" || m.Inbound == nil || m.Inbound.SenderTask != "a3194e0e0618fa6af" || m.Inbound.FromName != "general-purpose" {
			t.Errorf("row = %+v (inbound %+v), want an inbound row from task a3194e0e0618fa6af", m, m.Inbound)
		}
	}
}
