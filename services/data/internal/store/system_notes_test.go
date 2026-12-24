package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

const testSource = "mads-system-footprint"

func queueNote(t *testing.T, links *Links, session, text string) int64 {
	t.Helper()
	n := contracts.SystemNote{Source: testSource, Text: text}
	if err := links.QueueSystemNote(context.Background(), session, &n); err != nil {
		t.Fatal(err)
	}
	return n.ID
}

// 0041 rebuilds link_digests: existing rows, ids and the id high-water mark
// survive, link_id accepts NULL afterwards, and the down migration keeps
// link rows and drops system rows.
func TestMigration0041KeepsRowsAndAllowsSystemRows(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	if err := Rollback(db, Migrations(), 39); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"a", "b", "c"} {
		if _, err := db.Exec(`INSERT INTO link_digests (link_id, text, created_at, deferred, noop, attribution, discarded_at, from_seq, to_seq, from_turn, to_turn)
			VALUES ('lnk_1', ?, '2026-01-01T00:00:00Z', 1, 1, '{"source_name":"s"}', '', 7, 9, 2, 3)`, text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM link_digests WHERE text = 'c'`); err != nil { // id 3 used, then gone
		t.Fatal(err)
	}
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	var n int
	var text, attrib string
	var seq, turn int
	if err := db.QueryRow(`SELECT COUNT(*) FROM link_digests WHERE link_id = 'lnk_1' AND recipient_session_id = '' AND source = ''`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("existing rows = %d, %v", n, err)
	}
	if err := db.QueryRow(`SELECT text, attribution, to_seq, to_turn FROM link_digests WHERE id = 2`).Scan(&text, &attrib, &seq, &turn); err != nil ||
		text != "b" || attrib != `{"source_name":"s"}` || seq != 9 || turn != 3 {
		t.Fatalf("row 2 = %q %q %d %d, %v", text, attrib, seq, turn, err)
	}
	res, err := db.Exec(`INSERT INTO link_digests (link_id, text, created_at, deferred, recipient_session_id, source)
		VALUES (NULL, 'sys', '2026-01-01T00:00:00Z', 1, 'ses_x', 'mads-system-footprint')`)
	if err != nil {
		t.Fatalf("NULL link_id rejected: %v", err)
	}
	if id, _ := res.LastInsertId(); id != 4 {
		t.Errorf("new id = %d, want 4 (the high-water mark survives the rebuild)", id)
	}

	if err := Rollback(db, Migrations(), 39); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM link_digests`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("after down: %d rows, %v; want the 2 link rows", n, err)
	}
}

func TestSystemNoteQueueListCountDrain(t *testing.T) {
	links, sessions, _ := newLinkStore(t)
	ctx := context.Background()
	s := mkSession(t, sessions, contracts.Session{Name: "target"})
	other := mkSession(t, sessions, contracts.Session{Name: "other"})

	queueNote(t, links, s.ID, "first")
	queueNote(t, links, s.ID, "second")
	queueNote(t, links, other.ID, "elsewhere")

	counts, err := links.DeferredCounts(ctx)
	if err != nil || counts[s.ID] != 2 || counts[other.ID] != 1 {
		t.Fatalf("counts = %v, %v", counts, err)
	}
	held, err := links.HeldUpdates(ctx, s.ID)
	if err != nil || len(held.Held) != 2 {
		t.Fatalf("held = %+v, %v", held, err)
	}
	h := held.Held[0]
	if !h.System || h.LinkID != "" || h.SourceSessionID != "" || h.SourceName != testSource || h.Text != "first" || h.Kind != "notice" {
		t.Errorf("row = %+v", h)
	}

	drained, err := links.DrainSystemNotes(ctx, s.ID)
	if err != nil || len(drained) != 2 || drained[0].Text != "first" || drained[1].Text != "second" {
		t.Fatalf("drained = %+v, %v", drained, err)
	}
	if a := drained[0].Attribution; a == nil || a.SourceName != testSource || a.Kind != "notice" || a.Relation != "" {
		t.Errorf("attribution = %+v", a)
	}
	if again, _ := links.DrainSystemNotes(ctx, s.ID); len(again) != 0 {
		t.Errorf("second drain = %+v", again)
	}
	if counts, _ := links.DeferredCounts(ctx); counts[s.ID] != 0 || counts[other.ID] != 1 {
		t.Errorf("counts after = %v", counts)
	}
}

func TestSystemNoteDiscardRestorePurgeAndEvents(t *testing.T) {
	links, sessions, l := newLinkStore(t)
	ctx := context.Background()
	s := mkSession(t, sessions, contracts.Session{Name: "target"})
	a := queueNote(t, links, s.ID, "a")
	b := queueNote(t, links, s.ID, "b")

	if n, err := links.DiscardDigests(ctx, []int64{a}, "user"); err != nil || n != 1 {
		t.Fatalf("discard = %d, %v", n, err)
	}
	if c, _ := links.DeferredCounts(ctx); c[s.ID] != 1 {
		t.Errorf("count after discard = %v", c)
	}
	held, _ := links.HeldUpdates(ctx, s.ID)
	if len(held.Held) != 1 || held.Held[0].ID != b || len(held.Discarded) != 1 || held.Discarded[0].ID != a || !held.Discarded[0].System {
		t.Fatalf("lists = %+v", held)
	}
	var seen []string
	evs, err := l.Query(ctx, Filter{SessionID: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		seen = append(seen, string(e.Type))
	}
	if !strings.Contains(strings.Join(seen, " "), string(contracts.LinkDigestDiscarded)) {
		t.Errorf("events = %v, want a discard audit event", seen)
	}

	// A drain skips the discarded one and deletes it, so Undo has nothing.
	drained, _ := links.DrainSystemNotes(ctx, s.ID)
	if len(drained) != 1 || drained[0].Text != "b" {
		t.Fatalf("drained = %+v", drained)
	}
	if n, _ := links.RestoreDigests(ctx, []int64{a}, "user"); n != 0 {
		t.Errorf("restore after the drain = %d, want 0", n)
	}

	// Restore before a drain brings it back in its place.
	c := queueNote(t, links, s.ID, "c")
	d := queueNote(t, links, s.ID, "d")
	_, _ = links.DiscardDigests(ctx, []int64{c}, "user")
	if n, err := links.RestoreDigests(ctx, []int64{c}, "user"); err != nil || n != 1 {
		t.Fatalf("restore = %d, %v", n, err)
	}
	held, _ = links.HeldUpdates(ctx, s.ID)
	if len(held.Held) != 2 || held.Held[0].ID != c || held.Held[1].ID != d {
		t.Errorf("held after restore = %+v", held.Held)
	}

	// The 30-day purge (on the next discard) removes old discarded system rows.
	old := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(discardedAtFormat)
	if _, err := l.db.Exec(`UPDATE link_digests SET discarded_at = ? WHERE id = ?`, old, d); err != nil {
		t.Fatal(err)
	}
	if _, err := links.DiscardDigests(ctx, []int64{c}, "user"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := l.db.QueryRow(`SELECT COUNT(*) FROM link_digests WHERE id = ?`, d).Scan(&n); err != nil || n != 0 {
		t.Errorf("old discarded system row survived the purge (%d, %v)", n, err)
	}
}

func TestSystemNoteCapValidationAndSessionDelete(t *testing.T) {
	links, sessions, _ := newLinkStore(t)
	ctx := context.Background()
	s := mkSession(t, sessions, contracts.Session{Name: "target"})

	for i := 0; i < systemNoteCap+5; i++ {
		queueNote(t, links, s.ID, "n"+string(rune('A'+i%26))+string(rune('a'+i/26)))
	}
	held, _ := links.HeldUpdates(ctx, s.ID)
	if len(held.Held) != systemNoteCap {
		t.Fatalf("held = %d, want the cap %d", len(held.Held), systemNoteCap)
	}
	if held.Held[0].Text != "nFa" { // the oldest 5 went
		t.Errorf("oldest kept = %q", held.Held[0].Text)
	}

	for _, n := range []contracts.SystemNote{
		{Source: "footprint", Text: "x"},
		{Source: "mads-system-", Text: "x"},
		{Source: "mads-system-Foot", Text: "x"},
		{Source: "mads-system-footprint", Text: ""},
		{Source: "mads-system-footprint", Text: strings.Repeat("x", MaxSystemNoteText+1)},
	} {
		n := n
		var verr *contracts.ValidationError
		if err := links.QueueSystemNote(ctx, s.ID, &n); !errors.As(err, &verr) {
			t.Errorf("%q / %d bytes: err = %v, want validation error", n.Source, len(n.Text), err)
		}
	}
	missing := contracts.SystemNote{Source: testSource, Text: "x"}
	if err := links.QueueSystemNote(ctx, "ses_nope", &missing); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}

	if err := sessions.Delete(ctx, s.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if c, _ := links.DeferredCounts(ctx); c[s.ID] != 0 {
		t.Errorf("notes outlived their session: %v", c)
	}
}

// Link updates and system notes share a recipient: counts add, and a link's
// deferred drain leaves the notes alone.
func TestSystemNotesAlongsideLinkUpdates(t *testing.T) {
	links, sessions, _ := newLinkStore(t)
	ctx := context.Background()
	leader := mkSession(t, sessions, contracts.Session{Name: "leader"})
	worker := mkSession(t, sessions, contracts.Session{Name: "worker"})
	link := contracts.Link{GrantingSessionID: leader.ID, SubjectSessionID: worker.ID, Grants: []contracts.Grant{contracts.GrantRead}}
	if err := links.Create(ctx, &link, "user"); err != nil {
		t.Fatal(err)
	}
	if err := links.AppendDigest(ctx, link.ID, &contracts.LinkDigest{Text: "from worker", Deferred: true}); err != nil {
		t.Fatal(err)
	}
	queueNote(t, links, leader.ID, "note")
	if c, _ := links.DeferredCounts(ctx); c[leader.ID] != 2 {
		t.Fatalf("count = %v, want 2", c)
	}
	held, _ := links.HeldUpdates(ctx, leader.ID)
	if len(held.Held) != 2 {
		t.Fatalf("held = %+v", held.Held)
	}
	if got, _ := links.DrainDeferred(ctx, link.ID); len(got) != 1 {
		t.Errorf("link drain = %+v, want only the link update", got)
	}
	if c, _ := links.DeferredCounts(ctx); c[leader.ID] != 1 {
		t.Errorf("count after link drain = %v, want the note", c)
	}
}
