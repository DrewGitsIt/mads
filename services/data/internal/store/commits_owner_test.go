package store

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// commitIndexes lists commits' indexes by name and definition.
func commitIndexes(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name || ': ' || sql FROM sqlite_master WHERE type='index' AND tbl_name='commits' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// commitColumns lists commits' column names in order.
func commitColumns(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('commits') ORDER BY cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// 0046 rebuilds commits: rows survive column for column, session_name is
// backfilled, deleting a session orphans (not deletes) its commits.
func TestMigration0046KeepsCommitRows(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db, upTo(t, 45)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO sessions (id, activity, data, created_at, updated_at) VALUES ('s1', 'inactive', '{"name":"Alpha"}', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"aaa", "bbb"} {
		if _, err := db.Exec(`INSERT INTO commits (hash, session_id, task_id, repo, message, author, linked_via, orphan, timestamp) VALUES (?, 's1', 't9', '/r', 'msg '||?, 'me', 'trailer', 1, ?)`, h, h, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	var (
		n                           int
		name, task, msg, author, lv string
		orphan                      int
		ts                          string
	)
	if err := db.QueryRow(`SELECT COUNT(*) FROM commits WHERE session_id = 's1'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows %d err %v", n, err)
	}
	if err := db.QueryRow(`SELECT session_name, task_id, message, author, linked_via, orphan, timestamp FROM commits WHERE hash = 'aaa'`).
		Scan(&name, &task, &msg, &author, &lv, &orphan, &ts); err != nil {
		t.Fatal(err)
	}
	if name != "Alpha" || task != "t9" || msg != "msg aaa" || author != "me" || lv != "trailer" || orphan != 1 || ts != now {
		t.Errorf("row changed: %q %q %q %q %q %d %q", name, task, msg, author, lv, orphan, ts)
	}
	wantCols := []string{"hash", "session_id", "session_name", "task_id", "repo", "message", "author", "linked_via", "orphan", "timestamp"}
	if got := commitColumns(t, db); !slices.Equal(got, wantCols) {
		t.Errorf("columns %v, want %v", got, wantCols)
	}

	if _, err := db.Exec(`DELETE FROM sessions WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*), MIN(session_name) FROM commits WHERE session_id IS NULL`).Scan(&n, &name); err != nil || n != 2 || name != "Alpha" {
		t.Errorf("after delete: orphaned %d name %q err %v", n, name, err)
	}

	// Down drops the orphans (the old CASCADE) and restores NOT NULL.
	if err := Rollback(db, Migrations(), 45); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM commits`).Scan(&n); err != nil || n != 0 {
		t.Errorf("after down: %d rows (%v)", n, err)
	}
	if _, err := db.Exec(`INSERT INTO commits (hash, session_id, message, timestamp) VALUES ('x', NULL, 'm', 't')`); err == nil {
		t.Error("after down: NULL session_id accepted")
	}
}

// A rebuild of commits must keep every index the earlier migrations gave it.
func TestMigration0046KeepsEveryIndex(t *testing.T) {
	ref := openTestDB(t)
	if err := Migrate(ref, upTo(t, 45)); err != nil {
		t.Fatal(err)
	}
	want := commitIndexes(t, ref)
	if len(want) < 2 {
		t.Fatalf("reference schema has %v", want)
	}
	db := openTestDB(t)
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	if got := commitIndexes(t, db); !slices.Equal(got, want) {
		t.Errorf("after up: indexes\n%v\nwant\n%v", got, want)
	}
	if err := Rollback(db, Migrations(), 45); err != nil {
		t.Fatal(err)
	}
	if got := commitIndexes(t, db); !slices.Equal(got, want) {
		t.Errorf("after down: indexes\n%v\nwant\n%v", got, want)
	}
}

func recordTestCommit(t *testing.T, s *Sessions, sessionID, hash string) {
	t.Helper()
	if _, err := s.RecordCommit(context.Background(), &CommitReport{Commit: contracts.Commit{
		Hash: hash, SessionID: sessionID, Message: "m " + hash, Repo: "/r",
	}}, "executor"); err != nil {
		t.Fatal(err)
	}
}

func TestCommitOwners(t *testing.T) {
	s, _, l := newSessionStore(t)
	ctx := context.Background()
	a := mkSession(t, s, contracts.Session{Name: "Alpha", Isolation: contracts.IsolationCurrentDir})
	gone := mkSession(t, s, contracts.Session{Name: "Gone", Isolation: contracts.IsolationCurrentDir})
	recordTestCommit(t, s, a.ID, "h1")
	recordTestCommit(t, s, gone.ID, "h2")

	var name string
	if err := l.db.QueryRow(`SELECT session_name FROM commits WHERE hash='h1'`).Scan(&name); err != nil || name != "Alpha" {
		t.Fatalf("session_name written on insert: %q %v", name, err)
	}
	if err := s.Delete(ctx, gone.ID, "user"); err != nil {
		t.Fatal(err)
	}
	got, err := s.CommitOwners(ctx, []string{"h1", "h2", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	want := []contracts.CommitOwner{
		{Hash: "h1", SessionID: a.ID, SessionName: "Alpha"},
		{Hash: "h2", SessionName: "Gone"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("owners = %+v, want %+v", got, want)
	}

	// A rename wins over the retained name, and updates it.
	a.Name = "Alpha2"
	if err := s.Update(ctx, &a, "user"); err != nil {
		t.Fatal(err)
	}
	if err := l.db.QueryRow(`SELECT session_name FROM commits WHERE hash='h1'`).Scan(&name); err != nil || name != "Alpha2" {
		t.Errorf("retained name after rename %q %v", name, err)
	}
	got, _ = s.CommitOwners(ctx, []string{"h1"})
	if len(got) != 1 || got[0].SessionName != "Alpha2" {
		t.Errorf("owners after rename = %+v", got)
	}

	if got, err := s.CommitOwners(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	// More hashes than one query chunk.
	many := make([]string, 1000)
	for i := range many {
		many[i] = "x" + string(rune('a'+i%26)) + time.Duration(i).String()
	}
	many = append(many, "h1")
	if got, err := s.CommitOwners(ctx, many); err != nil || len(got) != 1 {
		t.Errorf("chunked: %v %v", got, err)
	}
}

// Every reader of commits copes with an ownerless row.
func TestCommitReadersSurviveOwnerlessRows(t *testing.T) {
	s, _, _ := newSessionStore(t)
	ctx := context.Background()
	gone := mkSession(t, s, contracts.Session{Name: "Gone", Isolation: contracts.IsolationCurrentDir})
	me := mkSession(t, s, contracts.Session{Name: "Me", Isolation: contracts.IsolationCurrentDir})
	recordTestCommit(t, s, gone.ID, "g1")
	recordTestCommit(t, s, me.ID, "m1")
	if err := s.Delete(ctx, gone.ID, "user"); err != nil {
		t.Fatal(err)
	}
	// Commits(session): never returns the ownerless row.
	list, err := s.Commits(ctx, me.ID)
	if err != nil || len(list) != 1 || list[0].Hash != "m1" || list[0].SessionID != me.ID {
		t.Errorf("Commits(me) = %+v, %v", list, err)
	}
	if list, err := s.Commits(ctx, gone.ID); err != nil || len(list) != 0 {
		t.Errorf("Commits(gone) = %+v, %v", list, err)
	}
	// DeleteCommit: a session can't take back another's (ownerless) record.
	if err := s.DeleteCommit(ctx, me.ID, "g1", "user"); err == nil {
		t.Error("DeleteCommit removed an ownerless record")
	}
	// The same hash can't be recorded again under another session (primary key).
	if _, err := s.RecordCommit(ctx, &CommitReport{Commit: contracts.Commit{Hash: "g1", SessionID: me.ID, Message: "again"}}, "x"); err == nil {
		t.Error("re-recorded an ownerless hash")
	}
}
