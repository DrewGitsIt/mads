package store

import (
	"context"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func checkOf(repo, key, central, name, answer string) contracts.FootprintBagCheck {
	return contracts.FootprintBagCheck{
		Repo: repo, BagKey: key, TipsHash: contracts.TipsHash(map[string]string{key: "abc"}),
		CentralSHA: central, Name: name, Answer: answer, Evidence: "ev", Model: "m",
	}
}

func TestFootprintChecksPutListUpsert(t *testing.T) {
	s := NewFootprintChecks(openMigratedDB(t))
	ctx := context.Background()

	got, err := s.Put(ctx, checkOf("/r1", "feat", "c1", "Sign in", contracts.AnswerYes))
	if err != nil || got.CheckedAt.IsZero() {
		t.Fatalf("put: %+v %v", got, err)
	}
	if _, err := s.Put(ctx, checkOf("/r1", "feat", "c2", "Sign in again", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, checkOf("/r2", "feat", "c1", "Other", contracts.AnswerNo)); err != nil {
		t.Fatal(err)
	}
	r1, err := s.List(ctx, "/r1")
	if err != nil || len(r1) != 1 || r1[0].CentralSHA != "c2" || r1[0].Name != "Sign in again" || r1[0].Answer != "" {
		t.Fatalf("upsert must replace: %+v %v", r1, err)
	}
	if all, _ := s.List(ctx, ""); len(all) != 2 {
		t.Fatalf("list all: %+v", all)
	}
	if none, err := s.List(ctx, "/nope"); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty list must be non-nil: %#v %v", none, err)
	}
	for name, c := range map[string]contracts.FootprintBagCheck{
		"bad answer": checkOf("/r", "k", "c", "n", "maybe"),
		"no content": checkOf("/r", "k", "c", "", ""),
		"no central": checkOf("/r", "k", "", "n", ""),
		"rel repo":   checkOf("r", "k", "c", "n", ""),
	} {
		if _, err := s.Put(ctx, c); err == nil {
			t.Errorf("%s: want validation error", name)
		}
	}
}
