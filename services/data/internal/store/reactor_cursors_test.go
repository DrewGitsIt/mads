package store

import (
	"context"
	"errors"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func cursorCount(t *testing.T, l *Log, key string) int {
	t.Helper()
	var n int
	if err := l.db.QueryRow(`SELECT COUNT(*) FROM reactor_cursors WHERE key = ?`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustCursor(t *testing.T, c *ReactorCursors, r contracts.Reactor, key string) int64 {
	t.Helper()
	cur, err := c.Get(context.Background(), r, key)
	if err != nil {
		t.Fatal(err)
	}
	return cur.ThroughSeq
}

// Migration 0039 seeds every existing link and session at the head, so no
// history is owed after the upgrade; an empty log seeds 0.
func TestMigration0039SeedsAtHead(t *testing.T) {
	for _, withEvents := range []bool{true, false} {
		db := openTestDB(t)
		if err := Migrate(db, Migrations()); err != nil {
			t.Fatal(err)
		}
		if err := Rollback(db, Migrations(), 38); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"ses_a", "ses_b"} {
			if _, err := db.Exec(`INSERT INTO sessions (id, activity, data, created_at, updated_at) VALUES (?, 'active', '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`INSERT INTO links (id, granting_session_id, subject_session_id, grants, cadence, implicit, orchestrate_status, orchestrate_error, created_at, updated_at)
			VALUES ('lnk_1', 'ses_a', 'ses_b', '["read"]', 'per_turn', 0, '', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO link_digests (link_id, text, created_at) VALUES ('lnk_1', 'held', '2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if withEvents {
			for range 3 {
				insertEvent(t, db, "session.turn_ended", "router", `{}`)
			}
		} else if _, err := db.Exec(`DELETE FROM events`); err != nil {
			t.Fatal(err)
		}
		var head int64
		if err := db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&head); err != nil {
			t.Fatal(err)
		}
		if withEvents == (head == 0) {
			t.Fatalf("withEvents %v: head %d", withEvents, head)
		}
		if err := Migrate(db, Migrations()); err != nil {
			t.Fatal(err)
		}
		c := NewReactorCursors(NewLog(db))
		for _, k := range []struct {
			r   contracts.Reactor
			key string
		}{
			{contracts.ReactorDigest, "lnk_1"}, {contracts.ReactorSignal, "lnk_1"},
			{contracts.ReactorFolderNotice, "ses_a"}, {contracts.ReactorSynthesis, "ses_a"},
			{contracts.ReactorFolderNotice, "ses_b"}, {contracts.ReactorSynthesis, "ses_b"},
		} {
			var got int64
			if err := db.QueryRow(`SELECT through_seq FROM reactor_cursors WHERE reactor = ? AND key = ?`, string(k.r), k.key).Scan(&got); err != nil {
				t.Fatalf("withEvents %v: %s/%s: %v", withEvents, k.r, k.key, err)
			}
			if got != head {
				t.Fatalf("withEvents %v: %s/%s at %d, want head %d", withEvents, k.r, k.key, got, head)
			}
			if mustCursor(t, c, k.r, k.key) != head {
				t.Fatalf("Get disagrees for %s/%s", k.r, k.key)
			}
		}
		// The held row is left alone, with zero anchors.
		var n, fromSeq, toSeq int64
		if err := db.QueryRow(`SELECT COUNT(*), MAX(from_seq), MAX(to_seq) FROM link_digests`).Scan(&n, &fromSeq, &toSeq); err != nil {
			t.Fatal(err)
		}
		if n != 1 || fromSeq != 0 || toSeq != 0 {
			t.Fatalf("link_digests: %d rows, anchors %d..%d", n, fromSeq, toSeq)
		}
	}
}

// A new link and a new session get their markers at the head, covering
// their own creation event; deleting them removes the markers.
func TestReactorCursorsSeededOnCreateRemovedOnDelete(t *testing.T) {
	links, sessions, l := newLinkStore(t)
	ctx := context.Background()
	c := NewReactorCursors(l)
	leader := mkSession(t, sessions, contracts.Session{Name: "leader"})
	head, _ := l.Head(ctx)
	if got := mustCursor(t, c, contracts.ReactorSynthesis, leader.ID); got != head {
		t.Fatalf("synthesis marker %d, want head %d", got, head)
	}
	subject := mkSession(t, sessions, contracts.Session{Name: "subject"})
	link := contracts.Link{GrantingSessionID: leader.ID, SubjectSessionID: subject.ID, Grants: []contracts.Grant{contracts.GrantRead}}
	if err := links.Create(ctx, &link, "user"); err != nil {
		t.Fatal(err)
	}
	head, _ = l.Head(ctx)
	for _, r := range []contracts.Reactor{contracts.ReactorDigest, contracts.ReactorSignal} {
		if got := mustCursor(t, c, r, link.ID); got != head {
			t.Fatalf("%s marker %d, want head %d", r, got, head)
		}
	}
	if n := cursorCount(t, l, link.ID); n != 2 {
		t.Fatalf("link has %d markers, want 2", n)
	}

	// The merge path (same pair again) rewrites the link but keeps its
	// markers where they are.
	if _, err := c.Advance(ctx, contracts.ReactorDigest, link.ID, head, head); err != nil {
		t.Fatal(err)
	}
	insertEvent(t, l.db, "session.turn_ended", "router", `{}`)
	again := contracts.Link{GrantingSessionID: leader.ID, SubjectSessionID: subject.ID, Grants: []contracts.Grant{contracts.GrantRead, contracts.GrantInject}}
	if err := links.Create(ctx, &again, "user"); err != nil {
		t.Fatal(err)
	}
	if again.ID != link.ID {
		t.Fatalf("merge made a new link %s", again.ID)
	}
	if got := mustCursor(t, c, contracts.ReactorDigest, link.ID); got != head {
		t.Fatalf("merge moved the digest marker to %d, want %d", got, head)
	}

	if err := links.Delete(ctx, link.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if n := cursorCount(t, l, link.ID); n != 0 {
		t.Fatalf("deleted link left %d markers", n)
	}
	if _, err := c.Get(ctx, contracts.ReactorDigest, link.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get on a deleted link: %v, want ErrNotFound (no marker recreated)", err)
	}
	if n := cursorCount(t, l, link.ID); n != 0 {
		t.Fatalf("Get recreated %d markers for a deleted link", n)
	}

	if err := sessions.Delete(ctx, leader.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if n := cursorCount(t, l, leader.ID); n != 0 {
		t.Fatalf("deleted session left %d markers", n)
	}
}

func TestImplicitHandRaiserMarkers(t *testing.T) {
	links, sessions, l := newLinkStore(t)
	ctx := context.Background()
	s := mkSession(t, sessions, contracts.Session{})
	link, err := links.CreateImplicitHandRaiser(ctx, s.ID, "system")
	if err != nil {
		t.Fatal(err)
	}
	if n := cursorCount(t, l, link.ID); n != 2 {
		t.Fatalf("hand-raiser has %d markers, want 2", n)
	}
	if err := links.RemoveImplicitHandRaiser(ctx, s.ID, "system"); err != nil {
		t.Fatal(err)
	}
	if n := cursorCount(t, l, link.ID); n != 0 {
		t.Fatalf("removed hand-raiser left %d markers", n)
	}
}

func TestReactorCursorAdvanceCompareAndSet(t *testing.T) {
	_, sessions, l := newLinkStore(t)
	ctx := context.Background()
	c := NewReactorCursors(l)
	s := mkSession(t, sessions, contracts.Session{})
	at := mustCursor(t, c, contracts.ReactorSynthesis, s.ID)

	cur, err := c.Advance(ctx, contracts.ReactorSynthesis, s.ID, at, at+5)
	if err != nil || cur.ThroughSeq != at+5 {
		t.Fatalf("advance: %+v %v", cur, err)
	}
	// A second reconcile still expecting the old place loses.
	_, err = c.Advance(ctx, contracts.ReactorSynthesis, s.ID, at, at+7)
	var moved *CursorMovedError
	if !errors.As(err, &moved) || !errors.Is(err, ErrCursorMoved) || moved.Current != at+5 {
		t.Fatalf("stale advance: %v", err)
	}
	if got := mustCursor(t, c, contracts.ReactorSynthesis, s.ID); got != at+5 {
		t.Fatalf("marker %d after a refused advance, want %d", got, at+5)
	}
	// The other session reactor is independent.
	if got := mustCursor(t, c, contracts.ReactorFolderNotice, s.ID); got != at {
		t.Fatalf("folder_notice moved to %d", got)
	}

	var verr *contracts.ValidationError
	if _, err := c.Advance(ctx, contracts.ReactorSynthesis, s.ID, at+5, at+4); !errors.As(err, &verr) {
		t.Fatalf("backwards advance: %v", err)
	}
	if _, err := c.Get(ctx, "nope", s.ID); !errors.As(err, &verr) {
		t.Fatalf("unknown reactor: %v", err)
	}
	if _, err := c.Advance(ctx, contracts.ReactorSynthesis, "ses_missing", 0, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

// A marker that has gone missing is recreated at the head, never read as 0.
func TestReactorCursorMissingIsCreatedAtHead(t *testing.T) {
	_, sessions, l := newLinkStore(t)
	ctx := context.Background()
	c := NewReactorCursors(l)
	s := mkSession(t, sessions, contracts.Session{})
	insertEvent(t, l.db, "session.turn_ended", "router", `{}`)
	if _, err := l.db.Exec(`DELETE FROM reactor_cursors WHERE key = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	head, _ := l.Head(ctx)
	if got := mustCursor(t, c, contracts.ReactorSynthesis, s.ID); got != head || head == 0 {
		t.Fatalf("recreated at %d, want head %d", got, head)
	}
}

func TestAppendDigestMovesMarkerAtomically(t *testing.T) {
	links, link := mkMailboxLink(t)
	ctx := context.Background()
	c := NewReactorCursors(links.log)
	at := mustCursor(t, c, contracts.ReactorDigest, link.ID)
	ptr := func(v int64) *int64 { return &v }

	d := contracts.LinkDigest{Text: "one", FromSeq: at + 1, ToSeq: at + 3, ExpectThrough: ptr(at), Through: ptr(at + 3)}
	if err := links.AppendDigest(ctx, link.ID, &d); err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 {
		t.Fatal("no row id returned")
	}
	if got := mustCursor(t, c, contracts.ReactorDigest, link.ID); got != at+3 {
		t.Fatalf("marker %d, want %d", got, at+3)
	}

	// A racing reconcile from the old marker writes nothing.
	stale := contracts.LinkDigest{Text: "dup", ExpectThrough: ptr(at), Through: ptr(at + 3)}
	if err := links.AppendDigest(ctx, link.ID, &stale); !errors.Is(err, ErrCursorMoved) {
		t.Fatalf("stale append: %v", err)
	}
	got, err := links.DrainDigests(ctx, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "one" || got[0].FromSeq != at+1 || got[0].ToSeq != at+3 {
		t.Fatalf("drained %+v", got)
	}

	// No marker fields: today's append, marker untouched.
	if err := links.AppendDigest(ctx, link.ID, &contracts.LinkDigest{Text: "plain"}); err != nil {
		t.Fatal(err)
	}
	if got := mustCursor(t, c, contracts.ReactorDigest, link.ID); got != at+3 {
		t.Fatalf("plain append moved the marker to %d", got)
	}

	var verr *contracts.ValidationError
	if err := links.AppendDigest(ctx, link.ID, &contracts.LinkDigest{Text: "half", Through: ptr(at + 9)}); !errors.As(err, &verr) {
		t.Fatalf("through without expect_through: %v", err)
	}
	if err := links.AppendDigest(ctx, link.ID, &contracts.LinkDigest{Text: "back", ExpectThrough: ptr(at + 3), Through: ptr(at)}); !errors.As(err, &verr) {
		t.Fatalf("backwards through: %v", err)
	}
	var n int
	if err := links.log.db.QueryRow(`SELECT COUNT(*) FROM link_digests WHERE link_id = ?`, link.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d rows after refused appends, want just the plain one", n)
	}
}

// List is every marker one reactor keeps — the keys a sweep visits —
// ordered by key; an unknown reactor is a validation error.
func TestReactorCursorsList(t *testing.T) {
	links, sessions, l := newLinkStore(t)
	ctx := context.Background()
	c := NewReactorCursors(l)
	if got, err := c.List(ctx, contracts.ReactorDigest); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty List = %#v, %v; want an empty list", got, err)
	}
	a := mkSession(t, sessions, contracts.Session{Name: "a"})
	b := mkSession(t, sessions, contracts.Session{Name: "b"})
	ab := contracts.Link{GrantingSessionID: a.ID, SubjectSessionID: b.ID, Grants: []contracts.Grant{contracts.GrantRead}}
	if err := links.Create(ctx, &ab, "user"); err != nil {
		t.Fatal(err)
	}
	at := mustCursor(t, c, contracts.ReactorDigest, ab.ID)
	if _, err := c.Advance(ctx, contracts.ReactorDigest, ab.ID, at, at+3); err != nil {
		t.Fatal(err)
	}

	digests, err := c.List(ctx, contracts.ReactorDigest)
	if err != nil || len(digests) != 1 || digests[0].Key != ab.ID || digests[0].ThroughSeq != at+3 || digests[0].Reactor != contracts.ReactorDigest {
		t.Fatalf("digest List = %+v, %v", digests, err)
	}
	synth, err := c.List(ctx, contracts.ReactorSynthesis)
	if err != nil || len(synth) != 2 || synth[0].Key > synth[1].Key {
		t.Fatalf("synthesis List = %+v, %v; want both sessions, by key", synth, err)
	}
	var verr *contracts.ValidationError
	if _, err := c.List(ctx, "bogus"); !errors.As(err, &verr) {
		t.Fatalf("unknown reactor: %v", err)
	}
}
