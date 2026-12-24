package store

import (
	"context"
	"database/sql"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// upTo is the production migrations through version n.
func upTo(t *testing.T, n int) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	entries, err := fs.ReadDir(Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var v int
		for _, c := range e.Name()[:4] {
			v = v*10 + int(c-'0')
		}
		if v <= n {
			b, _ := fs.ReadFile(Migrations(), "migrations/"+e.Name())
			out["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
		}
	}
	return out
}

// 0040 rebuilds file_changes: rows survive with their ids, session_name is
// backfilled from the session, and deleting a session now orphans (not
// deletes) its rows.
func TestMigration0040KeepsLedgerRows(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db, upTo(t, 39)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO sessions (id, activity, data, created_at, updated_at) VALUES ('s1', 'inactive', '{"name":"Alpha"}', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/r/a.go", "/r/b.go"} {
		if _, err := db.Exec(`INSERT INTO file_changes (session_id, repo, path, change, origin, attributed, timestamp) VALUES ('s1', '/r', ?, 'modified', 'tool_use', 1, ?)`, p, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	var n int
	var name string
	if err := db.QueryRow(`SELECT COUNT(*), MIN(session_name) FROM file_changes WHERE session_id = 's1'`).Scan(&n, &name); err != nil || n != 2 || name != "Alpha" {
		t.Fatalf("after migrate: rows %d name %q err %v", n, name, err)
	}
	var idx int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('idx_file_changes_session','idx_file_changes_task')`).Scan(&idx); err != nil || idx != 2 {
		t.Errorf("indexes recreated: %d, want 2 (%v)", idx, err)
	}

	if _, err := db.Exec(`DELETE FROM sessions WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*), MIN(session_name) FROM file_changes WHERE session_id IS NULL`).Scan(&n, &name); err != nil || n != 2 || name != "Alpha" {
		t.Errorf("after delete: orphaned rows %d name %q err %v, want 2 'Alpha'", n, name, err)
	}

	// Down drops the orphans (the old CASCADE) and restores NOT NULL.
	if err := Rollback(db, Migrations(), 39); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM file_changes`).Scan(&n); err != nil || n != 0 {
		t.Errorf("after down: %d rows (%v)", n, err)
	}
	if _, err := db.Exec(`INSERT INTO file_changes (session_id, path, change, origin, attributed, timestamp) VALUES (NULL, 'x', 'modified', 'tool_use', 1, 't')`); err == nil {
		t.Error("after down: NULL session_id accepted")
	}
}

// ledgerIndexes lists file_changes' indexes by name and definition.
func ledgerIndexes(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name || ': ' || sql FROM sqlite_master WHERE type='index' AND tbl_name='file_changes' AND sql IS NOT NULL ORDER BY name`)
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

// A rebuild of file_changes must keep every index the earlier migrations
// gave it, up and down.
func TestMigration0040KeepsEveryIndex(t *testing.T) {
	ref := openTestDB(t)
	if err := Migrate(ref, upTo(t, 39)); err != nil {
		t.Fatal(err)
	}
	want := ledgerIndexes(t, ref)
	if len(want) < 3 {
		t.Fatalf("reference schema has %v", want)
	}
	db := openTestDB(t)
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	if got := ledgerIndexes(t, db); !slices.Equal(got, want) {
		t.Errorf("after up: indexes\n%v\nwant\n%v", got, want)
	}
	if err := Rollback(db, Migrations(), 39); err != nil {
		t.Fatal(err)
	}
	if got := ledgerIndexes(t, db); !slices.Equal(got, want) {
		t.Errorf("after down: indexes\n%v\nwant\n%v", got, want)
	}
}

func recordChange(t *testing.T, s *Sessions, sessionID, path string, origin contracts.ChangeOrigin, at time.Time) {
	t.Helper()
	if err := s.RecordFileChange(context.Background(), &contracts.FileChange{
		SessionID: sessionID, Path: path, Change: "modified", Origin: origin, Timestamp: at,
	}, sessionID); err != nil {
		t.Fatal(err)
	}
}

// Rows of a deleted session stay in the ledger and the reads skip them.
func TestDeletedSessionRowsAreSkippedByReads(t *testing.T) {
	s, _, l := newSessionStore(t)
	ctx := context.Background()
	gone := mkSession(t, s, contracts.Session{Name: "Gone", Isolation: contracts.IsolationCurrentDir})
	me := mkSession(t, s, contracts.Session{Name: "Me", Isolation: contracts.IsolationCurrentDir})
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	recordChange(t, s, gone.ID, "/r/old.go", contracts.OriginToolUse, t0)
	if err := s.Delete(ctx, gone.ID, "user"); err != nil {
		t.Fatal(err)
	}

	var name string
	if err := l.db.QueryRow(`SELECT session_name FROM file_changes WHERE session_id IS NULL`).Scan(&name); err != nil || name != "Gone" {
		t.Fatalf("orphan row name %q err %v", name, err)
	}
	if rows, err := s.FileChanges(ctx, gone.ID); err != nil || len(rows) != 0 {
		t.Errorf("FileChanges of deleted session = %v, %v", rows, err)
	}
	if rows, err := s.FileChanges(ctx, me.ID); err != nil || len(rows) != 0 {
		t.Errorf("FileChanges(me) = %v, %v", rows, err)
	}
	if got, err := s.PathTouchers(ctx, []string{"/r/old.go"}, me.ID); err != nil || len(got) != 0 {
		t.Errorf("PathTouchers named an orphan row: %v, %v", got, err)
	}
	// claimedByOthers: an orphan row is nobody's claim.
	res, err := s.RecordShellFileChanges(ctx, me.ID, []contracts.ShellFileChange{{
		Path: "/r/old.go", Change: "modified", Timestamp: t0.Add(time.Second), Since: t0, Until: t0.Add(5 * time.Second),
	}}, me.ID)
	if err != nil || len(res.Contested) != 0 || len(res.Recorded) != 1 {
		t.Errorf("shell change vs orphan row: %+v, %v", res, err)
	}
}

// A rename updates the name kept on the session's rows.
func TestRenameUpdatesLedgerName(t *testing.T) {
	s, _, l := newSessionStore(t)
	ctx := context.Background()
	sess := mkSession(t, s, contracts.Session{Name: "Before", Isolation: contracts.IsolationCurrentDir})
	recordChange(t, s, sess.ID, "/r/a.go", contracts.OriginToolUse, time.Now())
	sess.Name = "After"
	if err := s.Update(ctx, &sess, "user"); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := l.db.QueryRow(`SELECT session_name FROM file_changes`).Scan(&name); err != nil || name != "After" {
		t.Errorf("ledger name %q err %v, want After", name, err)
	}
}

func TestFolderOwners(t *testing.T) {
	s, _, _ := newSessionStore(t)
	ctx := context.Background()
	a := mkSession(t, s, contracts.Session{Name: "Alpha", Isolation: contracts.IsolationCurrentDir})
	b := mkSession(t, s, contracts.Session{Name: "Beta", Isolation: contracts.IsolationCurrentDir})
	gone := mkSession(t, s, contracts.Session{Name: "Gone", Isolation: contracts.IsolationCurrentDir})
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	// /r/main: Alpha 2 rows, Beta 1. Nested /r/main/wt: Beta 2 (these count
	// only for wt). /r/dead: the deleted session. /r/main-other must not
	// match /r/main by prefix. Observed rows (isolation in place) don't count.
	recordChange(t, s, a.ID, "/r/main/x.go", contracts.OriginToolUse, t0)
	recordChange(t, s, a.ID, "/r/main/y.go", contracts.OriginToolUse, t0.Add(time.Hour))
	recordChange(t, s, b.ID, "/r/main/z.go", contracts.OriginToolUse, t0)
	recordChange(t, s, b.ID, "/r/main/wt/p.go", contracts.OriginToolUse, t0)
	recordChange(t, s, b.ID, "/r/main/wt/q.go", contracts.OriginToolUse, t0.Add(2*time.Hour))
	recordChange(t, s, a.ID, "/r/main-other/o.go", contracts.OriginToolUse, t0)
	recordChange(t, s, b.ID, "/r/seen/s.go", contracts.OriginObserved, t0)
	recordChange(t, s, gone.ID, "/r/dead/d.go", contracts.OriginToolUse, t0)
	recordChange(t, s, gone.ID, "/r/dead/e.go", contracts.OriginToolUse, t0.Add(time.Minute))
	if err := s.Delete(ctx, gone.ID, "user"); err != nil {
		t.Fatal(err)
	}

	got, err := s.FolderOwners(ctx, []string{"/r/main", "/r/main/wt/", "/r/dead", "/r/seen", "/r/none", ""})
	if err != nil {
		t.Fatal(err)
	}
	want := []contracts.FolderOwner{
		{Folder: "/r/main", SessionID: a.ID, SessionName: "Alpha", Rows: 2, LastAt: t0.Add(time.Hour)},
		{Folder: "/r/main/wt", SessionID: b.ID, SessionName: "Beta", Rows: 2, LastAt: t0.Add(2 * time.Hour)},
		{Folder: "/r/dead", SessionID: "", SessionName: "Gone", Rows: 2, LastAt: t0.Add(time.Minute)},
	}
	if !slices.EqualFunc(got, want, func(x, y contracts.FolderOwner) bool {
		return x.Folder == y.Folder && x.SessionID == y.SessionID && x.SessionName == y.SessionName && x.Rows == y.Rows && x.LastAt.Equal(y.LastAt)
	}) {
		t.Errorf("FolderOwners = %+v\nwant %+v", got, want)
	}

	// The query is a range scan on the path index.
	var plan string
	rows, err := s.log.db.Query(`EXPLAIN QUERY PLAN SELECT 1 FROM file_changes fc WHERE fc.path = ? OR (fc.path >= ? AND fc.path < ?)`, "/r/main", "/r/main/", pathRangeEnd("/r/main/"))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a, b, c int
		var d string
		_ = rows.Scan(&a, &b, &c, &d)
		plan += d + ";"
	}
	_ = rows.Close()
	if !strings.Contains(plan, "idx_file_changes_path") {
		t.Errorf("plan %q doesn't use idx_file_changes_path", plan)
	}

	if got, err := s.FolderOwners(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("empty request = %v, %v", got, err)
	}
	if got, err := s.FolderOwners(ctx, []string{"/nowhere"}); err != nil || len(got) != 0 {
		t.Errorf("unknown folder = %v, %v", got, err)
	}
}
