package footprint

import (
	"context"
	"strings"
	"testing"
	"time"
)

// commitAt commits file with the given committer date.
func commitAt(t *testing.T, dir, file, msg string, at time.Time) string {
	t.Helper()
	writeT(t, dir+"/"+file, msg)
	gitT(t, dir, "add", "-A")
	ts := at.Format(time.RFC3339)
	cmd := []string{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", msg, "--date=" + ts}
	t.Setenv("GIT_COMMITTER_DATE", ts)
	t.Setenv("GIT_AUTHOR_DATE", ts)
	gitT(t, dir, cmd...)
	return gitT(t, dir, "rev-parse", "HEAD")
}

func TestFoundInMainAt(t *testing.T) {
	repo := newRepo(t, false)
	ctx := context.Background()
	day := func(n int) time.Time { return time.Date(2026, 12, n, 12, 0, 0, 0, time.UTC) }

	// side branch work (Dec 2), merged into main with a merge commit (Dec 5).
	gitT(t, repo, "switch", "-q", "-c", "side")
	tip := commitAt(t, repo, "side.txt", "side work", day(2))
	gitT(t, repo, "switch", "-q", "main")
	commitAt(t, repo, "main.txt", "main moved", day(3))
	t.Setenv("GIT_COMMITTER_DATE", day(5).Format(time.RFC3339))
	gitT(t, repo, "merge", "-q", "--no-ff", "-m", "merge side", "side")

	got, ok := FoundInMainAt(ctx, repo, "main", tip)
	if !ok || !got.Equal(day(5)) {
		t.Errorf("merged work found at %v (%v), want the merge's time %v", got, ok, day(5))
	}

	// a fast-forwarded branch: found in main when its own tip landed.
	gitT(t, repo, "switch", "-q", "-c", "ff")
	ffTip := commitAt(t, repo, "ff.txt", "ff work", day(7))
	gitT(t, repo, "switch", "-q", "main")
	gitT(t, repo, "merge", "-q", "--ff-only", "ff")
	commitAt(t, repo, "later.txt", "later", day(9))
	if got, ok := FoundInMainAt(ctx, repo, "main", ffTip); !ok || !got.Equal(day(7)) {
		t.Errorf("fast-forwarded work found at %v (%v), want %v", got, ok, day(7))
	}

	// a squash landing has no commit containing the tip: unknown, not a guess.
	gitT(t, repo, "switch", "-q", "-c", "sq")
	sqTip := commitAt(t, repo, "sq.txt", "sq work", day(10))
	gitT(t, repo, "switch", "-q", "main")
	gitT(t, repo, "merge", "-q", "--squash", "sq")
	gitT(t, repo, "commit", "-q", "-m", "squashed sq")
	if _, ok := FoundInMainAt(ctx, repo, "main", sqTip); ok {
		t.Error("a squash-landed tip reported a found time")
	}
	if _, ok := FoundInMainAt(ctx, repo, "main", ""); ok {
		t.Error("an empty tip reported a found time")
	}
}

func TestArchiveExpiryAndPreflight(t *testing.T) {
	repo := newRepo(t, false)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

	ref := archiveRefName(at, 1, "feat")
	if exp, ok := ArchiveExpiry(ref); !ok || !exp.Equal(time.Date(2027, 1, 19, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("expiry = %v %v, want Jan 19 (30 days after the archive date)", exp, ok)
	}
	if _, ok := ArchiveExpiry("refs/heads/feat"); ok {
		t.Error("a non-archive ref has an expiry")
	}

	// archive two tips; one branch name is taken again, one ref's tip is gone.
	tip := gitT(t, repo, "rev-parse", "HEAD")
	refTaken, refFree, refGone := archiveRefName(at, 1, "taken"), archiveRefName(at, 1, "free"), archiveRefName(at, 1, "gone")
	gitT(t, repo, "update-ref", refTaken, tip)
	gitT(t, repo, "update-ref", refFree, tip)
	gitT(t, repo, "branch", "taken", tip)
	taken, missing := RestorePreflight(ctx, repo, []string{refTaken, refFree, refGone, "refs/heads/x"})
	if strings.Join(taken, ",") != "taken" || strings.Join(missing, ",") != refGone+",refs/heads/x" {
		t.Errorf("preflight taken=%v missing=%v", taken, missing)
	}
}
