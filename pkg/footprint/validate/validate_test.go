package validate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestParseDropFile(t *testing.T) {
	got, err := ParseDropFile(strings.NewReader("a abcdef1234\n\n# note\nbackup/b 1234567890\n"))
	if err != nil || len(got) != 2 || got[1].Branch != "backup/b" || got[1].SHA != "1234567890" {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := ParseDropFile(strings.NewReader("onlyname\n")); err == nil {
		t.Fatal("malformed line accepted")
	}
}

func TestBuildTruth(t *testing.T) {
	drops := []DropEntry{{"old-a", "aaaaaaa"}, {"delegate-runs", "bbbbbbb"}, {"backup/delegates-ux-pre-rebase", "ccccccc"}, {"backup/subagent-delegates-pre-rebase", "ddddddd"}}
	live := []string{"footprint", "synth-q", "mesh-shell-tests", "mesh-auth-b3", "f6-ui", "launchpad-pills", "background-reveal", "inbound-key", "main", "old-a"}
	groups := map[string]string{}
	for _, tr := range BuildTruth(drops, live) {
		if _, dup := groups[tr.Branch]; dup {
			t.Fatalf("%s twice", tr.Branch)
		}
		groups[tr.Branch] = tr.Group
	}
	want := map[string]string{
		"old-a": GroupInMain, "delegate-runs": GroupMerge, "backup/delegates-ux-pre-rebase": GroupDrop,
		"backup/subagent-delegates-pre-rebase": GroupInMain, "footprint": GroupFootprint, "synth-q": GroupAsIs,
		"mesh-shell-tests": GroupAsIs, "mesh-auth-b3": GroupMesh, "f6-ui": GroupMesh,
		"launchpad-pills": GroupPinned, "background-reveal": GroupPinned,
	}
	if len(groups) != len(want) {
		t.Fatalf("groups = %v", groups)
	}
	for b, g := range want {
		if groups[b] != g {
			t.Errorf("%s: %q, want %q", b, groups[b], g)
		}
	}
}

func item(branch, verdict, keptBy string) contracts.FootprintItem {
	return contracts.FootprintItem{ID: "r#" + branch, Branch: branch, Verdict: contracts.FootprintVerdict{Kind: verdict, KeptBy: keptBy}}
}

func TestPlacementsAndScore(t *testing.T) {
	snap := contracts.Footprint{Repos: []contracts.FootprintRepo{{Path: "r", Items: []contracts.FootprintItem{
		item("a", contracts.VerdictInMain, ""),
		item("b", contracts.VerdictNotInMain, ""),
		item("keeper", contracts.VerdictEquivalent, ""),
		item("kept", contracts.VerdictKept, "keeper"),
		item("diverge", contracts.VerdictDiverged, ""),
		item("pin", contracts.VerdictNotInMain, ""),
		item("live", contracts.VerdictNotInMain, ""),
	}}}}
	plan := contracts.FootprintPlan{Bags: []contracts.FootprintBag{
		{Key: "a", Members: []string{"r#a"}, Tier: contracts.TierT2},
		{Key: "b", Members: []string{"r#b"}, Tier: contracts.TierCard, Card: &contracts.FootprintCard{Kind: contracts.CardNobodyClaims, Evidence: "idle", Ask: contracts.FootprintAsk{Reason: "No session made this"}}},
		{Key: "keeper", Members: []string{"r#keeper", "r#kept"}, Tier: contracts.TierT2},
		{Key: "diverge", Members: []string{"r#diverge"}, Tier: contracts.TierCard, Card: &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true}},
		{Key: "t1:/x", Members: []string{"r#b"}, Tier: contracts.TierT1},
		{Key: "live", Members: []string{"r#live"}, Tier: contracts.TierAbsent, AbsentReason: "ses is running"},
	}}
	places := Placements(snap, plan)
	if places["b"].Tier != contracts.TierCard || places["b"].BagKey != "b" {
		t.Errorf("t1 bag overrode b: %+v", places["b"])
	}
	if places["kept"].Verdict != contracts.VerdictEquivalent {
		t.Errorf("kept verdict = %s", places["kept"].Verdict)
	}
	if places["pin"].Tier != contracts.TierAbsent {
		t.Errorf("unbagged branch tier = %s", places["pin"].Tier)
	}
	truth := []Truth{
		{Branch: "a", Group: GroupInMain},
		{Branch: "b", Group: GroupInMain},       // card, expected t2: fail
		{Branch: "gone", Group: GroupInMain},    // missing
		{Branch: "diverge", Group: GroupDrop},   // pending
		{Branch: "live", Group: GroupMerge},     // absent, owner running: pass
		{Branch: "b", Group: GroupMerge},        // card but Ask unavailable: fail
		{Branch: "kept", Group: GroupMesh},      // t2 but in main through keeper: pass
		{Branch: "pin", Group: GroupPinned},     // absent, expected card: fail
		{Branch: "diverge", Group: GroupAsIs},   // card: pass
		{Branch: "live", Group: GroupFootprint}, // absent: pass
	}
	res := Score(truth, places)
	want := map[string]int{"pass": 5, "fail": 3, "pending": 1, "missing": 1}
	got := map[string]int{"pass": res.Total.Pass, "fail": res.Total.Fail, "pending": res.Total.Pending, "missing": res.Total.Missing}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (rows %+v)", k, got[k], v, res.Rows)
		}
	}
	if g := res.Groups[indexOf(GroupInMain)]; g.Agreement() != 0.5 {
		t.Errorf("in_main agreement = %v (missing excluded)", g.Agreement())
	}
	if n := len(res.Mismatches()); n != 4 {
		t.Errorf("mismatches = %d, want 4", n)
	}
}

func TestInMainCards(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	plan := contracts.FootprintPlan{Bags: []contracts.FootprintBag{
		{Key: "untraced", Tier: contracts.TierT2, Action: contracts.CleanupRemove, Owner: contracts.FootprintOwner{Kind: contracts.OwnerNone}},
		{Key: "traced", Tier: contracts.TierT2, Action: contracts.CleanupRemove, Owner: contracts.FootprintOwner{SessionID: "s1"}},
		{Key: "deleted", Tier: contracts.TierT2, Owner: contracts.FootprintOwner{Deleted: true}},
		{Key: "old", Tier: contracts.TierCard, UntouchedSince: now.AddDate(0, 0, -20), Card: &contracts.FootprintCard{Kind: contracts.CardInMain}},
		{Key: "new", Tier: contracts.TierCard, UntouchedSince: now.AddDate(0, 0, -2), Card: &contracts.FootprintCard{Kind: contracts.CardInMain}},
		{Key: "going", Tier: contracts.TierCard, Card: &contracts.FootprintCard{Kind: contracts.CardStillGoing}},
	}}
	c := CountInMain(plan, now)
	if c.Cards != 3 || c.InMain != 2 || c.InMainIdle != 1 || c.InMainRecent != 1 || c.CardsAlt != 2 {
		t.Errorf("counts = %+v", c)
	}
}

func TestSplice(t *testing.T) {
	out, err := Splice("# T\n\nprose\n", "R1")
	if err != nil || !strings.Contains(out, "prose") || !strings.Contains(out, BlockBegin+"\n\nR1\n\n"+BlockEnd) {
		t.Fatalf("append: %q %v", out, err)
	}
	out, err = Splice(out+"\nafter\n", "R2")
	if err != nil || strings.Contains(out, "R1") || !strings.Contains(out, "R2") || !strings.Contains(out, "after") || strings.Count(out, BlockBegin) != 1 {
		t.Fatalf("replace: %q %v", out, err)
	}
	if _, err := Splice(BlockEnd+BlockBegin, "x"); err == nil {
		t.Error("malformed markers accepted")
	}
}

func TestCheckScratchPath(t *testing.T) {
	live := "/Users/drew/repo/mads"
	for _, bad := range []string{"", live, live + "/sub", "/Users/drew/repo", "/", "/private/tmp", "/private", "/Users/drew/footprint-validate", t.TempDir() + "/x", "relative/mads", "/private/tmp/../Users/drew/x"} {
		if _, err := CheckScratchPath(bad, live); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := CheckScratchPath("/private/tmp/footprint-validate/mads", "/private/tmp/footprint-validate/mads"); err == nil {
		t.Error("accepted scratch == live")
	}
	if _, err := CheckScratchPath("/private/tmp/footprint-validate/mads", "/private/tmp"); err == nil {
		t.Error("accepted scratch inside live")
	}
	if _, err := os.Stat("/private/tmp"); err != nil {
		t.Skip("no /private/tmp")
	}
	if p, err := CheckScratchPath("/private/tmp/footprint-validate-test/mads", live); err != nil || p != "/private/tmp/footprint-validate-test/mads" {
		t.Errorf("good path: %q %v", p, err)
	}
	// A symlink under /private/tmp that points out must not smuggle a path.
	dir, err := os.MkdirTemp("/private/tmp", "fvlink-")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckScratchPath(filepath.Join(dir, "out", "mads"), live); err == nil {
		t.Error("accepted a symlink escaping /private/tmp")
	}
}

func TestSetupRefusesBadPathsAndForeignDirs(t *testing.T) {
	ctx := context.Background()
	live := "/Users/drew/repo/mads"
	if _, err := Setup(ctx, live, live, nil); err == nil {
		t.Error("Setup accepted the live repo as scratch")
	}
	if _, err := Setup(ctx, t.TempDir()+"/mads", live, nil); err == nil {
		t.Error("Setup accepted a non-/private/tmp path")
	}
	if _, err := os.Stat("/private/tmp"); err != nil {
		t.Skip("no /private/tmp")
	}
	dir, err := os.MkdirTemp("/private/tmp", "fvforeign-")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	keep := filepath.Join(dir, "precious")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(ctx, dir, live, nil); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("Setup removed or accepted an unmarked dir: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("unmarked directory was modified")
	}
}

func TestLiveGitRefusesWrites(t *testing.T) {
	for _, args := range [][]string{{"branch", "x"}, {"fetch"}, {"gc"}, {"config", "a.b", "c"}, {"worktree", "add", "x"}, {"symbolic-ref", "HEAD", "refs/heads/x"}, {"update-ref", "x", "y"}, {}} {
		if _, err := LiveGit(context.Background(), "/nonexistent", args...); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("LiveGit(%v) = %v, want refusal", args, err)
		}
	}
}

func TestSetupRebuildsIdempotently(t *testing.T) {
	if _, err := os.Stat("/private/tmp"); err != nil {
		t.Skip("no /private/tmp")
	}
	ctx := context.Background()
	base, err := os.MkdirTemp("/private/tmp", "fvsetup-")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = os.RemoveAll(base) }()
	live := filepath.Join(base, "live")
	g := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(ctx, dir, "", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	g(live, "init", "-q", "-b", "main")
	g(live, "commit", "-q", "--allow-empty", "-m", "one")
	g(live, "remote", "add", "origin", "git@example.com:o/r.git")
	tip := g(live, "rev-parse", "HEAD")
	g(live, "update-ref", "refs/remotes/origin/main", tip)
	g(live, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	g(live, "branch", "livebranch")
	g(live, "checkout", "-q", "-b", "gone")
	g(live, "commit", "-q", "--allow-empty", "-m", "dropped work")
	gone := g(live, "rev-parse", "HEAD")
	g(live, "checkout", "-q", "main")
	g(live, "branch", "-D", "gone")
	drops := []DropEntry{{"gone", gone}, {"never", strings.Repeat("0", 40)}}
	refsBefore, _, err := LiveFingerprint(ctx, live)
	if err != nil {
		t.Fatal(err)
	}

	scratch := filepath.Join(base, "scratch", "mads")
	for i := 0; i < 2; i++ { // the second run replaces the first
		res, err := Setup(ctx, scratch, live, drops)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if len(res.Restored) != 1 || res.Restored[0] != "gone" || len(res.Missing) != 1 || res.Missing[0].Branch != "never" {
			t.Fatalf("restored %v missing %v", res.Restored, res.Missing)
		}
		if url := g(scratch, "config", "--get", "remote.origin.url"); url != "git@example.com:o/r.git" {
			t.Errorf("origin = %s", url)
		}
		if h := g(scratch, "symbolic-ref", "refs/remotes/origin/HEAD"); h != "refs/remotes/origin/main" {
			t.Errorf("origin/HEAD = %s", h)
		}
		if got := g(scratch, "rev-parse", "refs/heads/gone"); got != gone {
			t.Errorf("gone = %s", got)
		}
		if got := g(scratch, "rev-parse", "refs/heads/livebranch"); got != tip {
			t.Errorf("livebranch = %s", got)
		}
	}
	if refsAfter, _, err := LiveFingerprint(ctx, live); err != nil || refsAfter != refsBefore {
		t.Errorf("live refs changed: %v", err)
	}
}

func TestJudgeAsksCountAsHandledButNotAutomatic(t *testing.T) {
	asked := Placement{Present: true, Tier: contracts.TierCard, CardKind: contracts.CardNobodyClaims, InMainCard: true, Verdict: contracts.VerdictInMain}
	for _, g := range []string{GroupInMain, GroupDrop} {
		if st, _ := judge(g, asked, false); st != StatusPass {
			t.Errorf("%s: in-main nobody_claims card = %s, want pass (asked)", g, st)
		}
		if st, _ := judge(g, asked, true); st != StatusFail {
			t.Errorf("%s: automatic-only = %s, want fail", g, st)
		}
	}
	// A not-in-main nobody_claims card is not an in-main answer.
	notIn := asked
	notIn.InMainCard, notIn.Verdict = false, contracts.VerdictNotInMain
	if st, _ := judge(GroupInMain, notIn, false); st != StatusFail {
		t.Errorf("not-in-main card = %s, want fail", st)
	}
	t2 := Placement{Present: true, Tier: contracts.TierT2}
	if st, _ := judge(GroupInMain, t2, true); st != StatusPass {
		t.Errorf("t2 automatic = %s", st)
	}
}
