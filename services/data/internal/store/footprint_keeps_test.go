package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func keepOf(repo, key, sha string) contracts.FootprintKeep {
	return contracts.FootprintKeep{Repo: repo, BagKey: key, Tips: map[string]string{key: strings.Repeat(sha, 40)}, DecidedBy: "drew"}
}

func TestFootprintKeepsPutListDelete(t *testing.T) {
	s := NewFootprintKeeps(openMigratedDB(t))
	ctx := context.Background()

	got, err := s.Put(ctx, keepOf("/r1", "feat", "a"))
	if err != nil || got.DecidedAt.IsZero() {
		t.Fatalf("put: %+v %v", got, err)
	}
	if _, err := s.Put(ctx, keepOf("/r1", "other", "b")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, keepOf("/r2", "feat", "c")); err != nil {
		t.Fatal(err)
	}

	r1, err := s.List(ctx, "/r1")
	if err != nil || len(r1) != 2 || r1[0].BagKey != "feat" || r1[0].Tips["feat"] != strings.Repeat("a", 40) || r1[0].DecidedBy != "drew" {
		t.Fatalf("list r1: %+v %v", r1, err)
	}
	if all, _ := s.List(ctx, ""); len(all) != 3 {
		t.Fatalf("list all: %+v", all)
	}
	if none, err := s.List(ctx, "/nope"); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("list empty must be non-nil empty: %#v %v", none, err)
	}

	if err := s.Delete(ctx, "/r1", "feat"); err != nil {
		t.Fatal(err)
	}
	if r1, _ = s.List(ctx, "/r1"); len(r1) != 1 {
		t.Fatalf("after delete: %+v", r1)
	}
	if err := s.Delete(ctx, "/r1", "feat"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestFootprintKeepsUpsertReplaces(t *testing.T) {
	s := NewFootprintKeeps(openMigratedDB(t))
	ctx := context.Background()
	if _, err := s.Put(ctx, keepOf("/r", "feat", "a")); err != nil {
		t.Fatal(err)
	}
	moved := keepOf("/r", "feat", "d")
	moved.DecidedBy = "later"
	if _, err := s.Put(ctx, moved); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List(ctx, "/r")
	if len(list) != 1 || list[0].Tips["feat"] != strings.Repeat("d", 40) || list[0].DecidedBy != "later" {
		t.Fatalf("upsert should replace the one row: %+v", list)
	}
	// The unique key is real, not just the upsert's doing.
	_, err := s.log.db.Exec(`INSERT INTO footprint_keeps (repo, bag_key, tips, decided_at) VALUES ('/r', 'feat', '{}', '')`)
	if err == nil {
		t.Fatal("duplicate (repo, bag_key) insert should violate the unique key")
	}
}

func TestFootprintKeepsPutValidates(t *testing.T) {
	s := NewFootprintKeeps(openMigratedDB(t))
	_, err := s.Put(context.Background(), contracts.FootprintKeep{Repo: "rel", Tips: map[string]string{"b": "x"}})
	var verr *contracts.ValidationError
	if !errors.As(err, &verr) || len(verr.Errors) < 3 {
		t.Fatalf("want validation error with several fields: %v", err)
	}
}

func TestMigration0042Rollback(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	if err := Rollback(db, Migrations(), 39); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT 1 FROM footprint_keeps`); err == nil {
		t.Fatal("footprint_keeps should be gone after rollback")
	}
}
