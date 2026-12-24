package footprint

import (
	"context"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	// main: m0. a: m0-a1-a2. b: a1-b1. orphan: c1 (no shared history).
	// landed: a1 (a second "central" that already has a1).
	r := newHistRepo(t)
	r.commit("m0")
	r.checkout("-b", "a")
	a1 := r.commit("a1")
	r.git("branch", "landed")
	r.commit("a2")
	r.checkout("-b", "b", "landed")
	r.commit("b1")
	r.checkout("--orphan", "orphan")
	r.commit("c1")
	a1sha := r.git("rev-parse", "landed")
	ctx := context.Background()

	got, err := Compare(ctx, r.dir, "main", "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if got.A != "a" || got.B != "b" || got.OnlyA != 1 || got.OnlyB != 1 || got.Shared != 1 || got.MergeBase != a1sha || got.PartAt == nil || !got.PartAt.Equal(a1) {
		t.Errorf("a vs b = %+v, want only_a 1 only_b 1 shared 1 merge_base %s part_at %s", got, a1sha, a1)
	}

	// Commits central has are not counted, even shared ones.
	got, err = Compare(ctx, r.dir, "landed", "refs/heads/a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if got.OnlyA != 1 || got.OnlyB != 1 || got.Shared != 0 || got.MergeBase != a1sha {
		t.Errorf("a vs b over landed = %+v, want 1/1/0 at %s", got, a1sha)
	}

	got, err = Compare(ctx, r.dir, "main", "a", "orphan")
	if err != nil {
		t.Fatal(err)
	}
	if got.OnlyA != 2 || got.OnlyB != 1 || got.Shared != 0 || got.MergeBase != "" || got.PartAt != nil {
		t.Errorf("a vs orphan = %+v, want 2/1/0 and no merge base", got)
	}

	got, err = Compare(ctx, r.dir, "main", "a", "a")
	if err != nil || got.OnlyA != 0 || got.OnlyB != 0 || got.Shared != 2 {
		t.Errorf("a vs a = %+v %v, want 0/0/2", got, err)
	}
}

func TestCompareRejects(t *testing.T) {
	r := newHistRepo(t)
	r.commit("m0")
	r.git("branch", "a")
	r.git("update-ref", "refs/remotes/origin/x", "HEAD")
	r.git("tag", "v1")
	ctx := context.Background()
	for _, bad := range []string{"", "-x", "--output=/tmp/pwned", "a..main", "a...main", "HEAD~1", "origin/x", "refs/remotes/origin/x", "v1", "refs/tags/v1", "nope", "a b", "a^{commit}", "@{-1}"} {
		if _, err := Compare(ctx, r.dir, "main", "a", bad); err == nil {
			t.Errorf("b=%q: want error", bad)
		}
		if _, err := Compare(ctx, r.dir, "main", bad, "a"); err == nil {
			t.Errorf("a=%q: want error", bad)
		}
	}
	if _, err := Compare(ctx, r.dir, "--output=/tmp/pwned", "a", "a"); err == nil || !strings.Contains(err.Error(), "resolve") {
		t.Errorf("option-like central: err = %v, want resolve error", err)
	}
}
