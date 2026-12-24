package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func receiptOf(key string, at time.Time) contracts.FootprintReceipt {
	found := at.Add(-48 * time.Hour)
	return contracts.FootprintReceipt{
		Repo: "/r", BagKey: key, Name: "Work " + key, SessionID: "s1", SessionName: "Asleep",
		FoundInMainAt: &found, UntouchedDays: 9, Kind: contracts.ReceiptRemoved, Bytes: 1234, CleanedAt: at,
		ArchiveRefs:   []string{contracts.FootprintArchivePrefix + "2026-12-20/" + key},
		UndoableUntil: at.Add(contracts.FootprintArchiveRetention),
	}
}

func TestFootprintReceiptsAddListGet(t *testing.T) {
	s := NewFootprintReceipts(openMigratedDB(t))
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	a, err := s.Add(ctx, receiptOf("a", t0))
	if err != nil || a.ID == 0 {
		t.Fatalf("add: %+v %v", a, err)
	}
	b, err := s.Add(ctx, receiptOf("b", t0.Add(time.Hour)))
	if err != nil || b.ID == a.ID {
		t.Fatalf("add b: %+v %v", b, err)
	}
	cache := contracts.FootprintReceipt{Repo: "/r", BagKey: "t1:/r-wt", Kind: contracts.ReceiptClearedRebuildables, Bytes: 99, CleanedAt: t0.Add(2 * time.Hour)}
	if _, err := s.Add(ctx, cache); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, time.Time{})
	if err != nil || len(all) != 3 || all[0].BagKey != "t1:/r-wt" || all[2].BagKey != "a" {
		t.Fatalf("list newest first: %+v %v", all, err)
	}
	if all[0].ArchiveRefs == nil || all[0].FoundInMainAt != nil || !all[0].UndoableUntil.IsZero() {
		t.Errorf("cache receipt = %+v, want empty refs, no found time, nothing to undo", all[0])
	}
	since, _ := s.List(ctx, t0.Add(30*time.Minute))
	if len(since) != 2 {
		t.Errorf("since: %d receipts, want 2", len(since))
	}
	got, err := s.Get(ctx, a.ID)
	if err != nil || got.Name != "Work a" || got.SessionID != "s1" || got.UntouchedDays != 9 || got.FoundInMainAt == nil ||
		!got.FoundInMainAt.Equal(t0.Add(-48*time.Hour)) || len(got.ArchiveRefs) != 1 || got.UndoneAt != nil {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.Get(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("get missing: %v", err)
	}
}

func TestFootprintReceiptsMarkUndone(t *testing.T) {
	s := NewFootprintReceipts(openMigratedDB(t))
	ctx := context.Background()
	a, _ := s.Add(ctx, receiptOf("a", time.Now()))
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	got, err := s.MarkUndone(ctx, a.ID, at)
	if err != nil || got.UndoneAt == nil || !got.UndoneAt.Equal(at) {
		t.Fatalf("mark: %+v %v", got, err)
	}
	if _, err := s.MarkUndone(ctx, a.ID, at.Add(time.Hour)); !errors.Is(err, ErrStale) {
		t.Errorf("second undo: %v, want ErrStale", err)
	}
	if again, _ := s.Get(ctx, a.ID); !again.UndoneAt.Equal(at) {
		t.Errorf("the first undo time must stand, got %v", again.UndoneAt)
	}
	if _, err := s.MarkUndone(ctx, 999, at); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestFootprintReceiptsValidate(t *testing.T) {
	s := NewFootprintReceipts(openMigratedDB(t))
	ctx := context.Background()
	for name, r := range map[string]contracts.FootprintReceipt{
		"relative repo":    {Repo: "r", BagKey: "k", Kind: contracts.ReceiptClearedRebuildables},
		"no bag key":       {Repo: "/r", Kind: contracts.ReceiptClearedRebuildables},
		"bad kind":         {Repo: "/r", BagKey: "k", Kind: "poof"},
		"removed, no refs": {Repo: "/r", BagKey: "k", Kind: contracts.ReceiptRemoved},
		"removed, foreign": {Repo: "/r", BagKey: "k", Kind: contracts.ReceiptRemoved, ArchiveRefs: []string{"refs/heads/main"}},
		"cleared, foreign": {Repo: "/r", BagKey: "k", Kind: contracts.ReceiptClearedRebuildables, ArchiveRefs: []string{"refs/heads/main"}},
	} {
		if _, err := s.Add(ctx, r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFootprintReceiptsMigrationRollsBack(t *testing.T) {
	db := openTestDB(t)
	if err := Migrate(db, Migrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT 1 FROM footprint_receipts`); err != nil {
		t.Fatalf("table missing: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO footprint_receipts (repo, bag_key, kind, cleaned_at) VALUES ('/r', 'k', 'poof', '')`); err == nil {
		t.Error("an unknown kind was accepted")
	}
}
