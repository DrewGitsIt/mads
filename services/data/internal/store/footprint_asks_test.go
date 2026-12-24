package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func askOf(repo, key, session string, at time.Time) contracts.FootprintAskRecord {
	return contracts.FootprintAskRecord{Repo: repo, BagKey: key, Work: "Sign in", TurnSeq: 7,
		FootprintAskState: contracts.FootprintAskState{Status: contracts.AskWaiting, SessionID: session, AskedAt: at}}
}

func TestFootprintAsksPutListReplaceResolve(t *testing.T) {
	s := NewFootprintAsks(openMigratedDB(t))
	ctx := context.Background()
	t0 := time.Now().UTC().Truncate(time.Millisecond)

	if _, err := s.Put(ctx, askOf("/r1", "feat", "s1", t0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, askOf("/r2", "feat", "s2", t0)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.List(ctx, AskFilter{SessionID: "s1", Status: contracts.AskWaiting}); len(got) != 1 || got[0].TurnSeq != 7 || !got[0].AskedAt.Equal(t0) {
		t.Fatalf("filter by session: %+v", got)
	}
	if none, err := s.List(ctx, AskFilter{Repo: "/nope"}); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty list must be non-nil: %#v %v", none, err)
	}

	// Resolve is compare-and-set on asked_at and waiting.
	res := contracts.FootprintAskResolve{Repo: "/r1", BagKey: "feat", AskedAt: t0, Status: contracts.AskReplied, ReplyAnswer: contracts.ReplyShip, ReplyText: "landed"}
	old := res
	old.AskedAt = t0.Add(-time.Hour)
	if _, err := s.Resolve(ctx, old); !errors.Is(err, ErrStale) {
		t.Fatalf("an older ask's resolve must be stale: %v", err)
	}
	got, err := s.Resolve(ctx, res)
	if err != nil || got.Status != contracts.AskReplied || got.ReplyAnswer != contracts.ReplyShip || got.SessionID != "s1" {
		t.Fatalf("resolve: %+v %v", got, err)
	}
	if _, err := s.Resolve(ctx, res); !errors.Is(err, ErrStale) {
		t.Fatalf("second resolve must lose: %v", err)
	}

	// A new ask replaces the old one, whatever its state.
	t1 := t0.Add(time.Minute)
	if _, err := s.Put(ctx, askOf("/r1", "feat", "s1", t1)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.List(ctx, AskFilter{Repo: "/r1"}); len(got) != 1 || got[0].Status != contracts.AskWaiting || got[0].ReplyAnswer != "" {
		t.Fatalf("replace: %+v", got)
	}

	if err := s.Delete(ctx, "/r1", "feat"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "/r1", "feat"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}

	bad := map[string]contracts.FootprintAskRecord{"rel repo": askOf("r", "k", "s", t0), "no session": askOf("/r", "k", "", t0)}
	b := askOf("/r", "k", "s", t0)
	b.Status = "maybe"
	bad["bad status"] = b
	b = askOf("/r", "k", "s", t0)
	b.Status = contracts.AskReplied
	b.ReplyAnswer = "later"
	bad["bad answer"] = b
	b = askOf("/r", "k", "s", t0)
	b.Status = contracts.AskFailed
	bad["failed without reason"] = b
	for name, a := range bad {
		if _, err := s.Put(ctx, a); err == nil {
			t.Errorf("%s: want validation error", name)
		}
	}
	if _, err := s.Resolve(ctx, contracts.FootprintAskResolve{Repo: "/r", BagKey: "k", AskedAt: t0, Status: contracts.AskWaiting}); err == nil {
		t.Error("resolving to waiting must be refused")
	}
}
