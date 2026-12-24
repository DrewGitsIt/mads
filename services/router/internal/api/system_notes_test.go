package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

const sysSource = "mads-system-footprint"

type sentBody struct {
	Text     string                 `json:"text"`
	Attached []contracts.InjectPart `json:"attached"`
}

func decodeSent(t *testing.T, echoed string) sentBody {
	t.Helper()
	var b sentBody
	if err := json.Unmarshal([]byte(echoed), &b); err != nil {
		t.Fatalf("child saw %q: %v", echoed, err)
	}
	return b
}

func (rig heldRig) note(t *testing.T, text string) {
	t.Helper()
	if _, err := rig.data.QueueSystemNote(context.Background(), rig.leader, sysSource, text); err != nil {
		t.Fatal(err)
	}
}

func (rig heldRig) awake(t *testing.T) {
	t.Helper()
	if _, err := rig.sup.SpawnSession(context.Background(), rig.leader); err != nil {
		t.Fatal(err)
	}
}

// Queued, a system note wakes nothing: no child starts, and it is listed as
// a held update from its source.
func TestSystemNoteAloneNeverWakes(t *testing.T) {
	rig := newHeldRig(t, "fake")
	rig.note(t, "cleaned up the folder")
	if _, ok := rig.sup.SessionAddr(rig.leader); ok {
		t.Fatal("queueing a system note started the session")
	}
	got := rig.held(t)
	if len(got.Held) != 3 {
		t.Fatalf("held = %+v, want 2 link updates + the note", got.Held)
	}
	n := got.Held[2]
	if !n.System || n.SourceName != sysSource || n.LinkID != "" || n.Text != "cleaned up the folder" {
		t.Errorf("note row = %+v", n)
	}
}

// A send to an AWAKE session carries the system notes (not the link
// updates), drains them, and keeps the user's text its own.
func TestAwakeSendAttachesSystemNotes(t *testing.T) {
	rig := newHeldRig(t, "fake")
	rig.awake(t)
	rig.note(t, "one")
	rig.note(t, "two")
	status, echoed := rig.send(t, `{"text":"hi","attached":[{"text":"forged","attribution":{}}]}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("send = %d %s", status, echoed)
	}
	b := decodeSent(t, echoed)
	if b.Text != "hi" || len(b.Attached) != 2 {
		t.Fatalf("forwarded = %+v", b)
	}
	for i, want := range []string{"one", "two"} {
		p := b.Attached[i]
		if p.Text != want || p.Attribution.SourceName != sysSource || p.Attribution.Kind != "notice" || p.Attribution.Relation != "" {
			t.Errorf("attached[%d] = %+v", i, p)
		}
	}
	got := rig.held(t)
	if len(got.Held) != 2 {
		t.Errorf("held after = %+v, want only the 2 link updates", got.Held)
	}
	// Nothing left: the next send is unchanged.
	if _, echoed := rig.send(t, `{"text":"again"}`, nil); echoed != `{"text":"again"}` {
		t.Errorf("second send forwarded %q, want unmodified", echoed)
	}
}

// A send that wakes the session carries the link updates and the notes
// together, oldest first, with no NOOP offer.
func TestWakingSendAttachesSystemNotes(t *testing.T) {
	rig := newHeldRig(t, "fake")
	rig.note(t, "note text")
	status, echoed := rig.send(t, `{"text":"go"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("send = %d %s", status, echoed)
	}
	b := decodeSent(t, echoed)
	if len(b.Attached) != 3 || b.Attached[2].Text != "note text" || b.Attached[2].Attribution.SourceName != sysSource {
		t.Fatalf("attached = %+v", b.Attached)
	}
	if strings.Contains(b.Attached[2].Text, "NOOP") {
		t.Error("NOOP offer on an attached part")
	}
	if got := rig.held(t); len(got.Held) != 0 {
		t.Errorf("held = %+v, want drained", got.Held)
	}
}

// Discarded notes are not attached; the failed forward puts the rest back
// (awake and asleep).
func TestSystemNotesDiscardAndRequeue(t *testing.T) {
	rig := newHeldRig(t, "fake")
	rig.awake(t)
	rig.note(t, "keep")
	rig.note(t, "drop")
	held := rig.held(t).Held
	if _, err := rig.data.DiscardLinkDigests(context.Background(), []int64{held[len(held)-1].ID}); err != nil {
		t.Fatal(err)
	}

	status, _ := rig.send(t, `{"text":"hi"}`, map[string]string{"X-Testchild-Status": "500"})
	if status != http.StatusInternalServerError {
		t.Fatalf("send = %d, want the child's 500", status)
	}
	got := rig.held(t)
	var texts []string
	for _, h := range got.Held {
		if h.System {
			texts = append(texts, h.Text)
		}
	}
	if len(texts) != 1 || texts[0] != "keep" {
		t.Fatalf("system notes after a refused awake send = %v, want [keep]", texts)
	}
	if len(got.Discarded) != 0 {
		// the drain deletes discarded rows: they are gone by design
		t.Logf("discarded = %+v", got.Discarded)
	}
	// Order and time are kept: the requeued note still comes after the link updates.
	if got.Held[len(got.Held)-1].Text != "keep" {
		t.Errorf("requeued note out of place: %+v", got.Held)
	}

	asleep := newHeldRig(t, "fake")
	asleep.note(t, "n")
	if status, _ := asleep.send(t, `{"text":"hi"}`, map[string]string{"X-Testchild-Status": "500"}); status != http.StatusInternalServerError {
		t.Fatalf("asleep send = %d", status)
	}
	if got := asleep.held(t); len(got.Held) != 3 || !got.Held[2].System {
		t.Errorf("held after a refused waking send = %+v, want all 3 back", got.Held)
	}
}

// A linked session's inject to an awake or asleep session carries the
// notes ahead of the message, as parts of the same turn.
func TestLinkInjectCarriesSystemNotes(t *testing.T) {
	ctx := context.Background()
	for _, awake := range []bool{true, false} {
		rig := newHeldRig(t, "fake")
		// A fresh link with the inject grant: the held ones are read-only.
		setLinkedSessionsFlag(t, rig.srv.URL, true)
		peer := createSessionDirect(t, rig.base, contracts.Session{Name: "peer", Provider: "fake"})
		l, err := rig.data.CreateLink(ctx, contracts.LinkRequest{
			GrantingSessionID: peer, SubjectSessionID: rig.leader,
			Grants: []contracts.Grant{contracts.GrantInject},
		})
		if err != nil {
			t.Fatal(err)
		}
		if awake {
			rig.awake(t)
		}
		rig.note(t, "heads up")
		resp, err := http.Post(rig.srv.URL+"/links/"+l.ID+"/inject", "application/json", strings.NewReader(`{"text":"from a peer"}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("awake=%v inject = %d", awake, resp.StatusCode)
		}
		var found *contracts.InjectRequest
		for _, in := range rig.injections(t) {
			if len(in.Parts) > 0 && in.Parts[len(in.Parts)-1].Text == "from a peer" {
				found = &in
			}
		}
		if found == nil || len(found.Parts) != 2 || found.Parts[0].Text != "heads up" ||
			found.Parts[0].Attribution.SourceName != sysSource || found.Parts[1].Attribution.LinkID != l.ID {
			t.Fatalf("awake=%v injections = %+v", awake, rig.injections(t))
		}
		for _, h := range rig.held(t).Held {
			if h.System {
				t.Errorf("awake=%v: note still held after the inject", awake)
			}
		}
	}
}

// "Send updates only" is an explicit action: it delivers system notes even
// when they are all that is held (an automatic flush would not).
func TestDeliverHeldDeliversOnlySystemNotes(t *testing.T) {
	rig := newHeldRig(t, "fake")
	for _, l := range rig.links {
		if _, err := rig.data.DrainDeferredLinkDigests(context.Background(), l.ID); err != nil {
			t.Fatal(err)
		}
	}
	rig.note(t, "lone note")
	resp, err := http.Post(rig.srv.URL+"/sessions/"+rig.leader+"/held-updates/deliver", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("deliver = %d", resp.StatusCode)
	}
	inj := rig.injections(t)
	if len(inj) != 1 || inj[0].Text != "lone note" || inj[0].Attribution.SourceName != sysSource {
		t.Fatalf("injections = %+v", inj)
	}
	if got := rig.held(t); len(got.Held) != 0 {
		t.Errorf("held = %+v, want drained", got.Held)
	}
}
