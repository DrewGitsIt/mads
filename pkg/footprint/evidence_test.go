package footprint

import (
	"context"
	"strings"
	"testing"
)

func TestGatherEvidence(t *testing.T) {
	repo := newRepo(t, false)
	gitT(t, repo, "checkout", "-q", "-b", "stack-1")
	commitT(t, repo, "landed.txt", "same\n", "Add landed file")
	commitT(t, repo, "rewritten.txt", "branch version\n", "Add rewritten file")
	commitT(t, repo, "missing.txt", "only here\n", "Add missing file")
	gitT(t, repo, "checkout", "-q", "-b", "stack-2")
	t2 := commitT(t, repo, "second.txt", "more\n", "Add second file")
	t1 := gitT(t, repo, "rev-parse", "stack-1")

	// Central gets landed.txt verbatim and a different rewritten.txt.
	gitT(t, repo, "checkout", "-q", "main")
	commitT(t, repo, "landed.txt", "same\n", "Land the file")
	commitT(t, repo, "rewritten.txt", "main version\n", "Rewrite elsewhere")

	ev, err := GatherEvidence(context.Background(), repo, "main", map[string]string{"stack-1": t1, "stack-2": t2}, EvidenceLimits{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range ev.Files {
		got[f.Path] = f.Status
	}
	want := map[string]string{
		"landed.txt": FileInCentral, "rewritten.txt": FileChanged, "missing.txt": FileAbsent, "second.txt": FileAbsent,
	}
	for p, s := range want {
		if got[p] != s {
			t.Errorf("%s = %q, want %q (all: %v)", p, got[p], s, got)
		}
	}
	if len(ev.Subjects) != 4 || ev.Subjects[0] != "Add second file" {
		t.Errorf("subjects newest first: %v", ev.Subjects)
	}
	if !strings.Contains(ev.DiffStat, "second.txt") {
		t.Errorf("diffstat: %q", ev.DiffStat)
	}
	for _, f := range ev.Files {
		if f.Path == "rewritten.txt" && !strings.Contains(f.Hunk, "branch version") {
			t.Errorf("changed-since file should carry a hunk: %q", f.Hunk)
		}
		if f.Path != "rewritten.txt" && f.Hunk != "" {
			t.Errorf("%s: unexpected hunk", f.Path)
		}
	}
}

func TestGatherEvidenceLimits(t *testing.T) {
	repo := newRepo(t, false)
	gitT(t, repo, "checkout", "-q", "-b", "big")
	for i := 0; i < 10; i++ {
		commitT(t, repo, "f"+string(rune('a'+i))+".txt", strings.Repeat("x", 100)+"\n", "A fairly long commit subject number "+string(rune('a'+i)))
	}
	tip := gitT(t, repo, "rev-parse", "big")
	gitT(t, repo, "checkout", "-q", "main")
	ev, err := GatherEvidence(context.Background(), repo, "main", map[string]string{"big": tip}, EvidenceLimits{Subjects: 3, Files: 4, StatB: 60})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Subjects) != 3 || len(ev.Files) != 4 || ev.MoreFiles != 6 || len(ev.DiffStat) > 60 {
		t.Errorf("limits not applied: %d subjects, %d files (+%d), stat %d bytes", len(ev.Subjects), len(ev.Files), ev.MoreFiles, len(ev.DiffStat))
	}
	if _, err := GatherEvidence(context.Background(), repo, "no-such-ref", map[string]string{"big": tip}, EvidenceLimits{}); err == nil {
		t.Error("unreadable central should error")
	}
}
