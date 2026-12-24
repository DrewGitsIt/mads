package footprint

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestSquashRung(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	gitT(t, dir, "checkout", "-q", "-b", "big", "main")
	for i, body := range []string{"a\n", "a\nb\n", "a\nb\nc\n"} {
		commitT(t, dir, "big.txt", body, "big "+string(rune('1'+i)))
	}
	// A branch with a second file edit after the squashed part.
	gitT(t, dir, "checkout", "-q", "-b", "partial", "main")
	commitT(t, dir, "p.txt", "1\n", "p1")
	gitT(t, dir, "branch", "partial-half")
	commitT(t, dir, "p.txt", "1\n2\n", "p2")
	gitT(t, dir, "checkout", "-q", "main")
	commitT(t, dir, "m1.txt", "x\n", "main before")
	gitT(t, dir, "merge", "-q", "--squash", "big")
	gitT(t, dir, "commit", "-q", "-m", "squash big")
	commitT(t, dir, "m2.txt", "y\n", "main after")
	gitT(t, dir, "merge", "-q", "--squash", "partial-half")
	gitT(t, dir, "commit", "-q", "-m", "squash half of partial")
	gitT(t, dir, "push", "-q", "origin", "main")

	var mu sync.Mutex
	var calls []string
	s := newScanner()
	s.onGit = func(args []string) {
		mu.Lock()
		calls = append(calls, strings.Join(args, " "))
		mu.Unlock()
	}
	r := scanOne(t, s, dir, Inputs{MinAge: -1})

	big := item(t, r, "big")
	wantItem(t, big, contracts.VerdictEquivalent, contracts.SafetySafe)
	if check(big.Verdict, contracts.CheckPatchID).Status != contracts.CheckFail || check(big.Verdict, contracts.CheckSquash).Status != contracts.CheckPass {
		t.Errorf("big checks = %+v", big.Verdict.Checks)
	}
	// Only half of partial's work is squashed: the whole-branch patch has no match.
	partial := item(t, r, "partial")
	if check(partial.Verdict, contracts.CheckSquash).Status != contracts.CheckFail || partial.Verdict.Kind == contracts.VerdictEquivalent {
		t.Errorf("partial = %s, checks %+v", partial.Verdict.Kind, partial.Verdict.Checks)
	}
	wantItem(t, item(t, r, "partial-half"), contracts.VerdictEquivalent, contracts.SafetySafe)

	// Central's per-commit patch-ids are cached: a rescan computes none.
	mu.Lock()
	calls = nil
	mu.Unlock()
	scanOne(t, s, dir, Inputs{MinAge: -1})
	for _, c := range calls {
		if strings.Contains(c, "diff-tree") || strings.Contains(c, "patch-id") || strings.Contains(c, " diff ") {
			t.Errorf("rescan ran git %s", c)
		}
	}
	if len(s.patchIDs) == 0 {
		t.Error("patch-id cache empty")
	}
}

func TestSquashCherryPickStillPatchID(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	gitT(t, dir, "checkout", "-q", "-b", "picked", "main")
	pick := commitT(t, dir, "picked.txt", "p\n", "picked work")
	gitT(t, dir, "checkout", "-q", "main")
	commitT(t, dir, "other.txt", "o\n", "main moves")
	gitT(t, dir, "cherry-pick", pick)
	gitT(t, dir, "push", "-q", "origin", "main")
	r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
	it := item(t, r, "picked")
	wantItem(t, it, contracts.VerdictEquivalent, contracts.SafetySafe)
	if check(it.Verdict, contracts.CheckPatchID).Status != contracts.CheckPass || check(it.Verdict, contracts.CheckSquash).Status != contracts.CheckNA {
		t.Errorf("checks = %+v", it.Verdict.Checks)
	}
}

func TestMinAgeGuard(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	gitT(t, dir, "branch", "fresh", "main") // fresh off main: looks merged
	s := newScanner()

	now := time.Now()
	r := scanOne(t, s, dir, Inputs{Now: func() time.Time { return now.Add(time.Minute) }})
	fresh := item(t, r, "fresh")
	wantItem(t, fresh, contracts.VerdictInMain, contracts.SafetyKeep, contracts.ReasonTooNew)
	if d := now.Sub(fresh.MovedAt); d < -5*time.Second || d > time.Minute {
		t.Errorf("moved_at = %v (now %v)", fresh.MovedAt, now)
	}

	later := now.Add(25 * time.Hour)
	r = scanOne(t, s, dir, Inputs{Now: func() time.Time { return later }})
	wantItem(t, item(t, r, "fresh"), contracts.VerdictInMain, contracts.SafetySafe)

	// A custom guard, and a rebase an hour ago puts it back inside.
	r = scanOne(t, s, dir, Inputs{MinAge: 2 * time.Hour, Now: func() time.Time { return now.Add(3 * time.Hour) }})
	wantItem(t, item(t, r, "fresh"), contracts.VerdictInMain, contracts.SafetySafe)
	r = scanOne(t, s, dir, Inputs{MinAge: 2 * time.Hour, Now: func() time.Time { return now.Add(time.Hour) }})
	wantItem(t, item(t, r, "fresh"), contracts.VerdictInMain, contracts.SafetyKeep, contracts.ReasonTooNew)
}

func TestMovedAtFallbacks(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, false)
	gitT(t, dir, "branch", "wt", "main")
	wt := filepath.Join(filepath.Dir(dir), "wt")
	gitT(t, dir, "worktree", "add", "-q", wt, "wt")
	// No reflog (as after a clone or expiry): admin dir mtime, then tip time.
	gitT(t, dir, "reflog", "expire", "--expire=now", "--all")
	r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
	it := item(t, r, "wt")
	if it.MovedAt.IsZero() || time.Since(it.MovedAt) > time.Hour {
		t.Errorf("moved_at = %v, want the admin dir's recent mtime", it.MovedAt)
	}
	// A branch with no reflog and no worktree falls back to the tip time.
	gitT(t, dir, "branch", "plain", "main")
	gitT(t, dir, "reflog", "expire", "--expire=now", "--all")
	it = item(t, scanOne(t, newScanner(), dir, Inputs{MinAge: -1}), "plain")
	if !it.MovedAt.Equal(it.TipAt) {
		t.Errorf("moved_at = %v, want tip time %v", it.MovedAt, it.TipAt)
	}
}

func TestShallowGuard(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	origin := filepath.Join(filepath.Dir(dir), "origin.git")
	gitT(t, dir, "checkout", "-q", "-b", "feat", "main")
	feat := commitT(t, dir, "x.txt", "x\n", "feat work")
	gitT(t, dir, "checkout", "-q", "main")
	commitT(t, dir, "y.txt", "y\n", "main moves")
	gitT(t, dir, "cherry-pick", feat)
	gitT(t, dir, "push", "-q", "origin", "main", "feat")

	clone := filepath.Join(filepath.Dir(dir), "clone")
	gitT(t, filepath.Dir(dir), "clone", "-q", "--depth", "1", "file://"+origin, clone)
	gitT(t, clone, "fetch", "-q", "--depth", "1", "origin", "feat:feat")
	gitT(t, clone, "branch", "same", "main")

	fp := NewScanner().Scan(context.Background(), Inputs{Repos: []string{clone}, MinAge: -1})
	if len(fp.Repos) != 1 || fp.Repos[0].Error != "" {
		t.Fatalf("scan = %+v", fp)
	}
	r := fp.Repos[0]
	if !r.Shallow {
		t.Fatal("repo not marked shallow")
	}
	found := false
	for _, n := range fp.Notes {
		found = found || strings.Contains(n, "clone is a shallow clone: verdicts beyond ancestry are unreliable until it's unshallowed")
	}
	if !found {
		t.Errorf("no shallow note in %v", fp.Notes)
	}
	// Ancestry still applies.
	wantItem(t, item(t, r, "same"), contracts.VerdictInMain, contracts.SafetySafe)
	// The cherry-picked branch would pass patch_id in a full clone; here no
	// content rung may pass.
	f := item(t, r, "feat")
	if f.Safety != contracts.SafetyKeep || len(f.Reasons) == 0 || f.Reasons[0] != contracts.ReasonShallow {
		t.Errorf("feat safety %s reasons %v", f.Safety, f.Reasons)
	}
	for _, id := range []string{contracts.CheckPatchID, contracts.CheckSquash, contracts.CheckMergeTree} {
		if c := check(f.Verdict, id); c.Status != contracts.CheckNA || c.Detail != "shallow clone" {
			t.Errorf("%s = %+v", id, c)
		}
	}
	if f.Verdict.Kind != contracts.VerdictUnknown {
		t.Errorf("feat verdict = %s, want unknown (we can't tell in a shallow clone)", f.Verdict.Kind)
	}
	if len(f.Reasons) != 1 {
		t.Errorf("feat reasons = %v, want only shallow", f.Reasons)
	}
}

func TestSquashIgnoresUserDiffConfig(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	gitT(t, dir, "checkout", "-q", "-b", "big", "main")
	commitT(t, dir, "dir/sp ace.txt", "a\n", "b1")
	commitT(t, dir, "dir/sp ace.txt", "a\nb\n", "b2")
	commitT(t, dir, "dir/ünï.txt", "c\n", "b3")
	gitT(t, dir, "checkout", "-q", "main")
	gitT(t, dir, "merge", "-q", "--squash", "big")
	gitT(t, dir, "commit", "-q", "-m", "squash big")
	gitT(t, dir, "push", "-q", "origin", "main")
	for k, v := range map[string]string{
		"diff.noprefix": "true", "diff.mnemonicPrefix": "true", "core.quotePath": "false",
		"diff.external": "/bin/false", "diff.renames": "copies", "color.ui": "always", "diff.context": "9",
	} {
		gitT(t, dir, "config", k, v)
	}
	gitT(t, dir, "config", "diff.algorithm", "patience")
	it := item(t, scanOne(t, newScanner(), dir, Inputs{MinAge: -1}), "big")
	wantItem(t, it, contracts.VerdictEquivalent, contracts.SafetySafe)
	if check(it.Verdict, contracts.CheckSquash).Status != contracts.CheckPass {
		t.Errorf("checks = %+v", it.Verdict.Checks)
	}
}
