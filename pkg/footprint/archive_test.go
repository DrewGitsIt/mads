package footprint

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestParseArchiveRef(t *testing.T) {
	day := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	for ref, want := range map[string]struct {
		branch string
		n      int
		ok     bool
	}{
		"refs/mads/archive/2026-11-09/fix":           {"fix", 1, true},
		"refs/mads/archive/2026-11-09/fix-2":         {"fix-2", 1, true}, // a branch really named fix-2
		"refs/mads/archive/2026-11-09-2/fix":         {"fix", 2, true},
		"refs/mads/archive/2026-11-09-13/a/b/c":      {"a/b/c", 13, true},
		"refs/mads/archive/2026-11-09-1/fix":         {"", 0, false},
		"refs/mads/archive/2026-11-09-02/fix":        {"", 0, false},
		"refs/mads/archive/2026-11-09x/fix":          {"", 0, false},
		"refs/mads/archive/2026-13-09/fix":           {"", 0, false},
		"refs/mads/archive/2026-11-09":               {"", 0, false},
		"refs/mads/archive/2026-11-09/":              {"", 0, false},
		"refs/heads/2026-11-09/fix":                  {"", 0, false},
		"refs/mads/archive/someone-else/thing/there": {"", 0, false},
	} {
		branch, at, n, ok := parseArchiveRef(ref)
		if ok != want.ok || branch != want.branch || n != want.n || (ok && !at.Equal(day)) {
			t.Errorf("parseArchiveRef(%q) = %q, %v, %d, %v; want %+v", ref, branch, at, n, ok, want)
		}
	}
	if got := archiveRefName(time.Date(2026, 11, 9, 23, 30, 0, 0, time.FixedZone("x", -8*3600)), 1, "a/b"); got != "refs/mads/archive/2026-11-10/a/b" {
		t.Errorf("archiveRefName uses UTC: got %q", got)
	}
}

func TestListRestoreSweepArchive(t *testing.T) {
	f := newClRepo(t)
	ctx := context.Background()
	other := newClRepo(t)
	first := f.tip("main")
	f.write(f.repo, "b.txt", "b")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "second commit")
	second := f.tip("main")

	f.git(f.repo, "update-ref", "refs/mads/archive/2026-10-01/old/topic", first)
	f.git(f.repo, "update-ref", "refs/mads/archive/2026-11-08/fix", first)
	f.git(f.repo, "update-ref", "refs/mads/archive/2026-11-08-2/fix", second)
	f.git(f.repo, "update-ref", "refs/mads/archive/not-ours", first)
	other.git(other.repo, "update-ref", "refs/mads/archive/2026-11-09/feat", other.tip("main"))

	list := ListArchive(ctx, []string{f.repo, other.repo, f.repo, "/does/not/exist"})
	var got []string
	for _, a := range list {
		got = append(got, a.Branch+"@"+a.ArchivedAt.Format("2006-01-02"))
	}
	if want := "feat@2026-11-09 fix@2026-11-08 fix@2026-11-08 old/topic@2026-10-01"; strings.Join(got, " ") != want {
		t.Fatalf("list = %v, want %s", got, want)
	}
	if a := list[1]; a.Ref != "refs/mads/archive/2026-11-08-2/fix" || a.Tip != second || a.Subject != "second commit" || a.Repo != f.repo {
		t.Errorf("newest fix = %+v", a)
	}
	if a := list[3]; !a.ExpiresAt.Equal(a.ArchivedAt.Add(contracts.FootprintArchiveRetention)) {
		t.Errorf("expires = %v", a.ExpiresAt)
	}

	// Restore.
	if _, err := Restore(ctx, f.repo, "refs/heads/main"); err == nil {
		t.Error("restored a non-archive ref")
	}
	if _, err := Restore(ctx, f.repo, "refs/mads/archive/2026-11-07/nope"); err == nil {
		t.Error("restored a missing archive")
	}
	b, err := Restore(ctx, f.repo, "refs/mads/archive/2026-11-08-2/fix")
	if err != nil || b != "fix" || f.tip("refs/heads/fix") != second {
		t.Fatalf("restore = %q, %v", b, err)
	}
	if !f.hasRef("refs/mads/archive/2026-11-08-2/fix") {
		t.Error("restore deleted the archive ref")
	}
	_, err = Restore(ctx, f.repo, "refs/mads/archive/2026-11-08/fix")
	if err == nil || err.Error() != "a branch named fix already exists" {
		t.Errorf("restore over existing = %v", err)
	}
	if f.tip("refs/heads/fix") != second {
		t.Error("existing branch was moved")
	}
	if b, err := Restore(ctx, f.repo, "refs/mads/archive/2026-10-01/old/topic"); err != nil || b != "old/topic" {
		t.Errorf("restore slashed = %q, %v", b, err)
	}

	// Sweep: 2026-10-01 expires 2026-10-31; 2026-11-08 on 2026-12-08.
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	n, err := SweepArchive(ctx, []string{f.repo, other.repo}, now)
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if f.hasRef("refs/mads/archive/2026-10-01/old/topic") || !f.hasRef("refs/mads/archive/2026-11-08/fix") {
		t.Error("sweep removed the wrong refs")
	}
	if !f.hasRef("refs/mads/archive/not-ours") || !f.hasRef("refs/heads/old/topic") {
		t.Error("sweep touched refs that aren't archives")
	}
	// Exactly at expiry nothing goes; just after, the 11-08 pair does.
	if n, err := SweepArchive(ctx, []string{f.repo}, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)); err != nil || n != 0 {
		t.Errorf("sweep at expiry = %d, %v", n, err)
	}
	if n, err := SweepArchive(ctx, []string{f.repo}, time.Date(2026, 12, 8, 0, 0, 1, 0, time.UTC)); err != nil || n != 2 {
		t.Errorf("sweep after expiry = %d, %v", n, err)
	}
	if left := ListArchive(ctx, []string{f.repo}); len(left) != 0 {
		t.Errorf("left = %+v", left)
	}
}

// End to end: a removed branch shows up in the archive and comes back.
func TestRemoveThenRestore(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if len(res.Done) != 1 {
		t.Fatalf("result = %+v", res)
	}
	list := ListArchive(context.Background(), []string{f.repo})
	if len(list) != 1 || list[0].Branch != "feat" || list[0].Tip != it.Tip || list[0].Subject != "work on feat" {
		t.Fatalf("archive = %+v", list)
	}
	if b, err := Restore(context.Background(), f.repo, list[0].Ref); err != nil || b != "feat" || f.tip("refs/heads/feat") != it.Tip {
		t.Fatalf("restore = %q, %v", b, err)
	}
}
