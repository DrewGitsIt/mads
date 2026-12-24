package footprint

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// TestMain isolates git from the developer's config: a fixed identity, main
// as the default branch, no global or system config.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "footprint-test-home")
	if err != nil {
		panic(err)
	}
	cfg := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(cfg, []byte("[init]\n\tdefaultBranch = main\n[user]\n\tname = t\n\temail = t@t\n[advice]\n\tdetachedHead = false\n"), 0o644); err != nil {
		panic(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   cfg,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "t", "GIT_AUTHOR_EMAIL": "t@t",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	} {
		_ = os.Setenv(k, v)
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (in %s): %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeT(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitT writes file in dir and commits it, returning the new SHA.
func commitT(t *testing.T, dir, file, body, msg string) string {
	t.Helper()
	writeT(t, filepath.Join(dir, file), body)
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", msg)
	return gitT(t, dir, "rev-parse", "HEAD")
}

// newRepo makes a repo on main with one commit. withOrigin adds a bare
// origin with origin/HEAD set, like a clone.
func newRepo(t *testing.T, withOrigin bool) string {
	t.Helper()
	root := canonPath(t.TempDir())
	dir := filepath.Join(root, "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q")
	commitT(t, dir, "README.md", "one\ntwo\nthree\n", "init")
	if withOrigin {
		origin := filepath.Join(root, "origin.git")
		gitT(t, root, "init", "-q", "--bare", origin)
		gitT(t, dir, "remote", "add", "origin", origin)
		gitT(t, dir, "push", "-q", "-u", "origin", "main")
		gitT(t, dir, "remote", "set-head", "origin", "main")
	}
	return dir
}

func scanOne(t *testing.T, s *scanner, repo string, in Inputs) contracts.FootprintRepo {
	t.Helper()
	r := s.scanRepo(context.Background(), repo, in)
	if r.Error != "" {
		t.Fatalf("scan %s: %s", repo, r.Error)
	}
	return r
}

func item(t *testing.T, r contracts.FootprintRepo, branch string) contracts.FootprintItem {
	t.Helper()
	for _, it := range r.Items {
		if it.Branch == branch {
			return it
		}
	}
	t.Fatalf("no item %q in %v", branch, branchNames(r))
	return contracts.FootprintItem{}
}

func branchNames(r contracts.FootprintRepo) []string {
	var out []string
	for _, it := range r.Items {
		out = append(out, it.Branch)
	}
	return out
}

func check(v contracts.FootprintVerdict, id string) contracts.FootprintCheck {
	for _, c := range v.Checks {
		if c.ID == id {
			return c
		}
	}
	return contracts.FootprintCheck{}
}

func wantItem(t *testing.T, it contracts.FootprintItem, kind, safety string, reasons ...string) {
	t.Helper()
	if it.Verdict.Kind != kind || it.Safety != safety {
		t.Errorf("%s: kind/safety = %s/%s, want %s/%s (checks %+v)", it.Branch, it.Verdict.Kind, it.Safety, kind, safety, it.Verdict.Checks)
	}
	if len(reasons) == 0 {
		reasons = nil
	}
	if !reflect.DeepEqual(it.Reasons, reasons) {
		t.Errorf("%s: reasons = %v, want %v", it.Branch, it.Reasons, reasons)
	}
	var ids []string
	for _, c := range it.Verdict.Checks {
		ids = append(ids, c.ID)
		if c.Status != contracts.CheckPass && c.Status != contracts.CheckFail && c.Status != contracts.CheckNA {
			t.Errorf("%s: check %s has status %q", it.Branch, c.ID, c.Status)
		}
	}
	if !reflect.DeepEqual(ids, contracts.FootprintChecks) {
		t.Errorf("%s: checks %v, want %v", it.Branch, ids, contracts.FootprintChecks)
	}
}

// ladderRepo builds one repo exercising every rung of the ladder and every
// safety, and returns it with origin/main pushed.
func ladderRepo(t *testing.T) string {
	t.Helper()
	dir := newRepo(t, true)
	wt := filepath.Dir(dir)
	branch := func(name string) { gitT(t, dir, "checkout", "-q", "-b", name, "main") }
	back := func() { gitT(t, dir, "checkout", "-q", "main") }

	// merged: fast-forwarded into main.
	branch("merged")
	commitT(t, dir, "merged.txt", "m\n", "merged work")
	back()
	gitT(t, dir, "merge", "-q", "--ff-only", "merged")

	// squashed: two commits, squash-merged into main.
	branch("squashed")
	commitT(t, dir, "sq.txt", "a\n", "sq 1")
	commitT(t, dir, "sq.txt", "a\nb\n", "sq 2")
	back()
	gitT(t, dir, "merge", "-q", "--squash", "squashed")
	gitT(t, dir, "commit", "-q", "-m", "squash")

	// picked: cherry-picked onto main after main moved on.
	branch("picked")
	pick := commitT(t, dir, "picked.txt", "p\n", "picked work")
	back()
	commitT(t, dir, "other.txt", "o\n", "main moves")
	gitT(t, dir, "cherry-pick", pick)

	// conflict: edits README line two, as does main.
	branch("conflict")
	commitT(t, dir, "README.md", "one\nTWO-branch\nthree\n", "branch edit")
	// unlanded: a clean new file.
	branch("unlanded")
	gitT(t, dir, "reset", "-q", "--hard", "main")
	commitT(t, dir, "unlanded.txt", "u\n", "unlanded work")

	// keeper (dirty folder) keeps kept-a.
	branch("keeper")
	commitT(t, dir, "k.txt", "1\n", "k1")
	gitT(t, dir, "branch", "kept-a")
	commitT(t, dir, "k.txt", "1\n2\n", "k2")

	// div-chain: d0 (clean) → d1 (conflicts) → d2; kid2 at d0, kid1 at d1.
	branch("div2")
	commitT(t, dir, "d.txt", "d0\n", "d0")
	gitT(t, dir, "branch", "kid2")
	commitT(t, dir, "README.md", "one\nTWO-div\nthree\n", "d1")
	gitT(t, dir, "branch", "kid1")
	commitT(t, dir, "d.txt", "d0\nd2\n", "d2")

	// locked and gone: merged branches with worktree folders.
	branch("locked")
	branch("gone")
	back()
	commitT(t, dir, "README.md", "one\nTWO-main\nthree\n", "main edits README")
	gitT(t, dir, "push", "-q", "origin", "main")

	gitT(t, dir, "worktree", "add", "-q", filepath.Join(wt, "keeper-wt"), "keeper")
	writeT(t, filepath.Join(wt, "keeper-wt", "scratch.txt"), "uncommitted")
	gitT(t, dir, "worktree", "add", "-q", filepath.Join(wt, "locked-wt"), "locked")
	gitT(t, dir, "worktree", "lock", filepath.Join(wt, "locked-wt"))
	gitT(t, dir, "worktree", "add", "-q", filepath.Join(wt, "gone-wt"), "gone")
	if err := os.RemoveAll(filepath.Join(wt, "gone-wt")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestScanLadder(t *testing.T) {
	t.Parallel()
	dir := ladderRepo(t)
	s := newScanner()
	r := scanOne(t, s, dir, Inputs{MinAge: -1})

	if r.Central.Ref != "origin/main" || r.Central.Local != "main" || r.Central.Source != contracts.CentralOriginHead {
		t.Errorf("central = %+v", r.Central)
	}
	if r.CheckedOut != "main" {
		t.Errorf("checked out = %q", r.CheckedOut)
	}

	main := item(t, r, "main")
	wantItem(t, main, contracts.VerdictInMain, contracts.SafetyCheckout)
	if main.Folder == nil || !main.Folder.Primary || main.Folder.Path != dir {
		t.Errorf("main folder = %+v", main.Folder)
	}

	merged := item(t, r, "merged")
	wantItem(t, merged, contracts.VerdictInMain, contracts.SafetySafe)
	if merged.Owner.Kind != contracts.OwnerNone || merged.Folder != nil {
		t.Errorf("merged owner/folder = %+v / %+v", merged.Owner, merged.Folder)
	}
	if c := check(merged.Verdict, contracts.CheckLanded); c.Status != contracts.CheckNA || c.Detail != "unavailable" {
		t.Errorf("landed check = %+v", c)
	}

	sq := item(t, r, "squashed")
	wantItem(t, sq, contracts.VerdictEquivalent, contracts.SafetySafe)
	if check(sq.Verdict, contracts.CheckPatchID).Status != contracts.CheckFail || check(sq.Verdict, contracts.CheckSquash).Status != contracts.CheckPass || check(sq.Verdict, contracts.CheckMergeTree).Status != contracts.CheckNA {
		t.Errorf("squashed checks = %+v", sq.Verdict.Checks)
	}
	if sq.Verdict.Ahead != 2 {
		t.Errorf("squashed ahead = %d", sq.Verdict.Ahead)
	}

	picked := item(t, r, "picked")
	wantItem(t, picked, contracts.VerdictEquivalent, contracts.SafetySafe)
	if check(picked.Verdict, contracts.CheckPatchID).Status != contracts.CheckPass {
		t.Errorf("picked checks = %+v", picked.Verdict.Checks)
	}

	conflict := item(t, r, "conflict")
	wantItem(t, conflict, contracts.VerdictDiverged, contracts.SafetyReview, contracts.ReasonDiverged)
	if !reflect.DeepEqual(conflict.Verdict.Conflicts, []string{"README.md"}) {
		t.Errorf("conflicts = %v", conflict.Verdict.Conflicts)
	}

	wantItem(t, item(t, r, "unlanded"), contracts.VerdictNotInMain, contracts.SafetyKeep, contracts.ReasonUnlanded)

	keeper := item(t, r, "keeper")
	wantItem(t, keeper, contracts.VerdictNotInMain, contracts.SafetyKeep, contracts.ReasonUncommitted, contracts.ReasonUnlanded)
	if keeper.Folder == nil || keeper.Folder.Dirty != 1 {
		t.Errorf("keeper folder = %+v", keeper.Folder)
	}
	keptA := item(t, r, "kept-a")
	wantItem(t, keptA, contracts.VerdictKept, contracts.SafetySafe)
	if keptA.Verdict.KeptBy != "keeper" || keptA.Verdict.KeptByEnd != "keeper" {
		t.Errorf("kept-a kept by %q end %q", keptA.Verdict.KeptBy, keptA.Verdict.KeptByEnd)
	}

	wantItem(t, item(t, r, "div2"), contracts.VerdictDiverged, contracts.SafetyReview, contracts.ReasonDiverged)
	kid1 := item(t, r, "kid1")
	wantItem(t, kid1, contracts.VerdictKept, contracts.SafetyReview, contracts.ReasonKeptByReview)
	kid2 := item(t, r, "kid2")
	wantItem(t, kid2, contracts.VerdictKept, contracts.SafetyReview, contracts.ReasonKeptByReview)
	if kid1.Verdict.KeptBy != "div2" || kid2.Verdict.KeptBy != "kid1" || kid2.Verdict.KeptByEnd != "div2" {
		t.Errorf("chain: kid1→%s, kid2→%s (end %s)", kid1.Verdict.KeptBy, kid2.Verdict.KeptBy, kid2.Verdict.KeptByEnd)
	}

	locked := item(t, r, "locked")
	wantItem(t, locked, contracts.VerdictInMain, contracts.SafetyKeep, contracts.ReasonLocked)
	if !locked.Folder.Locked || locked.Owner.Kind != contracts.OwnerUnknown {
		t.Errorf("locked folder/owner = %+v / %+v", locked.Folder, locked.Owner)
	}

	gone := item(t, r, "gone")
	wantItem(t, gone, contracts.VerdictInMain, contracts.SafetySafe)
	if gone.Folder == nil || !gone.Folder.Missing || gone.Folder.Bytes != 0 {
		t.Errorf("gone folder = %+v", gone.Folder)
	}

	if want := dir + "#keeper"; keeper.ID != want {
		t.Errorf("id = %q, want %q", keeper.ID, want)
	}
	if r.History.MainStart.IsZero() {
		t.Error("main start not set")
	}
	for _, it := range r.Items {
		if it.TipAt.IsZero() || it.Subject == "" || len(it.Tip) != 40 {
			t.Errorf("%s: tip facts missing: %+v", it.Branch, it)
		}
	}

	tot := totals([]contracts.FootprintRepo{r})
	if tot.Checkout.Items != 1 || tot.Checkout.Folders != 1 || tot.Checkout.Bytes <= 0 {
		t.Errorf("checkout total = %+v", tot.Checkout)
	}
	// safe: merged squashed picked kept-a gone; review: conflict div2 kid1
	// kid2; keep: unlanded keeper locked.
	if tot.Safe.Items != 5 || tot.Review.Items != 4 || tot.Keep.Items != 3 {
		t.Errorf("totals = %+v", tot)
	}
	if tot.Safe.Folders != 1 || tot.Keep.Folders != 2 {
		t.Errorf("folder totals = %+v", tot)
	}
}

func TestScanLanded(t *testing.T) {
	t.Parallel()
	dir := ladderRepo(t)
	tip := gitT(t, dir, "rev-parse", "unlanded")
	r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1, Landed: map[string]bool{tip: true}})
	it := item(t, r, "unlanded")
	wantItem(t, it, contracts.VerdictInMain, contracts.SafetySafe)
	if check(it.Verdict, contracts.CheckLanded).Status != contracts.CheckPass {
		t.Errorf("landed = %+v", it.Verdict.Checks)
	}
	if c := check(item(t, r, "conflict").Verdict, contracts.CheckLanded); c.Status != contracts.CheckFail {
		t.Errorf("conflict landed = %+v", c)
	}
}

func TestVerdictCache(t *testing.T) {
	t.Parallel()
	dir := ladderRepo(t)
	s := newScanner()
	var mu sync.Mutex
	counts := map[string]int{}
	s.onGit = func(args []string) {
		mu.Lock()
		counts[args[0]]++
		mu.Unlock()
	}
	first := scanOne(t, s, dir, Inputs{MinAge: -1})
	if counts["cherry"] == 0 || counts["merge-tree"] == 0 {
		t.Fatalf("cold scan ran no content rungs: %v", counts)
	}
	mu.Lock()
	counts = map[string]int{}
	mu.Unlock()
	second := scanOne(t, s, dir, Inputs{MinAge: -1})
	if counts["cherry"] != 0 || counts["merge-tree"] != 0 || counts["rev-parse"] != 0 || counts["status"] != len(foldersOf(second)) {
		t.Errorf("warm scan git calls = %v", counts)
	}
	if !reflect.DeepEqual(first.Items, second.Items) {
		t.Error("warm scan differs from cold scan")
	}

	// Moving central invalidates.
	commitT(t, dir, "new.txt", "n\n", "central moves")
	gitT(t, dir, "push", "-q", "origin", "main")
	counts = map[string]int{}
	scanOne(t, s, dir, Inputs{MinAge: -1})
	if counts["merge-tree"] == 0 {
		t.Errorf("central moved but verdicts came from cache: %v", counts)
	}
}

// foldersOf lists the present folders (each gets one dirty check).
func foldersOf(r contracts.FootprintRepo) []string {
	var out []string
	for _, it := range r.Items {
		if it.Folder != nil && !it.Folder.Missing {
			out = append(out, it.Folder.Path)
		}
	}
	return out
}

func TestCounterpartExcluded(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	gitT(t, dir, "checkout", "-q", "-b", "feature")
	commitT(t, dir, "f.txt", "f\n", "feature")
	r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
	if got := branchNames(r); !reflect.DeepEqual(got, []string{"feature"}) {
		t.Errorf("items = %v, want [feature]", got)
	}
	f := item(t, r, "feature")
	if f.Safety != contracts.SafetyCheckout || f.Folder == nil || !f.Folder.Primary {
		t.Errorf("feature = %+v", f)
	}
	if r.CheckedOut != "feature" {
		t.Errorf("checked out = %q", r.CheckedOut)
	}
}

func TestCentralSources(t *testing.T) {
	t.Parallel()
	t.Run("guessed", func(t *testing.T) {
		dir := newRepo(t, true)
		gitT(t, dir, "remote", "set-head", "origin", "-d")
		commitT(t, dir, "x.txt", "x\n", "unpushed")
		r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
		if r.Central.Ref != "main" || r.Central.Local != "main" || r.Central.Source != contracts.CentralGuessed {
			t.Errorf("central = %+v", r.Central)
		}
	})
	t.Run("local_only", func(t *testing.T) {
		dir := newRepo(t, false)
		r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
		if r.Central.Ref != "main" || r.Central.Source != contracts.CentralLocalOnly || r.Central.FetchedAt != nil {
			t.Errorf("central = %+v", r.Central)
		}
	})
	t.Run("ahead_behind_fetched", func(t *testing.T) {
		dir := newRepo(t, true)
		commitT(t, dir, "x.txt", "x\n", "unpushed")
		gitT(t, dir, "fetch", "-q", "origin")
		r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
		if r.Central.Ahead != 1 || r.Central.Behind != 0 || r.Central.FetchedAt == nil {
			t.Errorf("central = %+v", r.Central)
		}
		if got := item(t, r, "main").Verdict.Ahead; got != 1 {
			t.Errorf("main ahead = %d", got)
		}
	})
	t.Run("none", func(t *testing.T) {
		dir := newRepo(t, false)
		gitT(t, dir, "branch", "-m", "main", "trunk")
		r := newScanner().scanRepo(context.Background(), dir, Inputs{MinAge: -1})
		if r.Error == "" || len(r.Items) != 0 {
			t.Errorf("want an error, got %+v", r)
		}
	})
}

func TestScanHistoryRewrite(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	commitT(t, dir, "base.txt", "b\n", "old trunk")
	gitT(t, dir, "checkout", "-q", "-b", "old")
	commitT(t, dir, "x.txt", "x\n", "old work, later kept")
	gitT(t, dir, "checkout", "-q", "-b", "old2")
	commitT(t, dir, "y.txt", "y\n", "old work, lost")
	// Rewrite main: a new root with the old trunk's files plus x.txt.
	gitT(t, dir, "checkout", "-q", "--orphan", "rewritten", "main")
	writeT(t, filepath.Join(dir, "x.txt"), "x\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "rewritten root")
	gitT(t, dir, "branch", "-f", "main", "rewritten")
	gitT(t, dir, "checkout", "-q", "main")
	gitT(t, dir, "branch", "-D", "rewritten")
	gitT(t, dir, "push", "-q", "-f", "origin", "main")

	r := scanOne(t, newScanner(), dir, Inputs{MinAge: -1})
	old := item(t, r, "old")
	wantItem(t, old, contracts.VerdictEquivalent, contracts.SafetySafe)
	if c := check(old.Verdict, contracts.CheckAncestor); c.Status != contracts.CheckFail || !strings.Contains(c.Detail, "no shared history") {
		t.Errorf("ancestor = %+v", c)
	}
	if c := check(old.Verdict, contracts.CheckPatchID); c.Status != contracts.CheckNA {
		t.Errorf("patch_id = %+v", c)
	}
	if c := check(old.Verdict, contracts.CheckMergeTree); c.Status != contracts.CheckPass {
		t.Errorf("merge_tree = %+v", c)
	}
	// old2's tip commit (y.txt) isn't in the rewritten main. (old2 contains
	// old, but old's own merge_tree rung passed first.)
	wantItem(t, item(t, r, "old2"), contracts.VerdictNotInMain, contracts.SafetyKeep, contracts.ReasonUnlanded)
}

func TestOwnersAndDisk(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	root := filepath.Dir(dir)
	home := filepath.Join(root, "madshome")
	writeT(t, filepath.Join(dir, ".gitignore"), "test-results/\n*.log\nnode_modules/\n.claude/\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "ignore")
	gitT(t, dir, "push", "-q", "origin", "main")

	add := func(path, branch string) string {
		gitT(t, dir, "worktree", "add", "-q", "-b", branch, path, "main")
		return canonPath(path)
	}
	add(filepath.Join(home, "worktrees", "sess-1", "t-1"), "mads/t-1")
	sess := add(filepath.Join(home, "session-worktrees", "sess-2"), "mads/session/sess-2")
	claude := add(filepath.Join(dir, ".claude", "worktrees", "agent-a"), "worktree-agent-a")
	hermes := add(filepath.Join(root, "elsewhere"), "hermes-x")
	plain := add(filepath.Join(root, "plain"), "plain")

	// A big file in the nested Claude worktree must not count toward the
	// main folder.
	writeT(t, filepath.Join(claude, "big.bin"), strings.Repeat("z", 1<<20))
	// Artifacts and rebuildables in plain.
	writeT(t, filepath.Join(plain, "test-results", "r.json"), strings.Repeat("r", 10000))
	writeT(t, filepath.Join(plain, "run.log"), strings.Repeat("l", 5000))
	writeT(t, filepath.Join(plain, "node_modules", "x", "index.js"), strings.Repeat("n", 20000))

	in := Inputs{MinAge: -1,
		MadsHome: home,
		Sessions: []SessionHint{
			{ID: "sess-1", Name: "pipeline one"},
			{ID: "sess-2", Name: "isolated", Active: true, Dirs: []string{sess}},
			{ID: "sess-3", Name: "in place", Dirs: []string{filepath.Join(dir, "ui")}},
		},
		Delegates: []DelegateHint{{SessionID: "sess-3", WorktreePath: hermes, Branch: "hermes-x"}},
	}
	r := scanOne(t, newScanner(), dir, in)

	if o := item(t, r, "mads/t-1").Owner; o.Kind != contracts.OwnerTask || o.SessionID != "sess-1" || o.SessionName != "pipeline one" {
		t.Errorf("task owner = %+v", o)
	}
	si := item(t, r, "mads/session/sess-2")
	if o := si.Owner; o.Kind != contracts.OwnerSession || o.SessionID != "sess-2" || !o.Active {
		t.Errorf("session owner = %+v", o)
	}
	wantItem(t, si, contracts.VerdictInMain, contracts.SafetyKeep, contracts.ReasonLiveSession)
	if o := item(t, r, "worktree-agent-a").Owner; o.Kind != contracts.OwnerSubagent {
		t.Errorf("claude owner = %+v", o)
	}
	if o := item(t, r, "hermes-x").Owner; o.Kind != contracts.OwnerSubagent || o.SessionID != "sess-3" || o.SessionName != "in place" {
		t.Errorf("delegate owner = %+v", o)
	}
	if o := item(t, r, "plain").Owner; o.Kind != contracts.OwnerUnknown {
		t.Errorf("plain owner = %+v", o)
	}
	main := item(t, r, "main")
	if o := main.Owner; o.Kind != contracts.OwnerSession || o.SessionID != "sess-3" {
		t.Errorf("main owner = %+v", o)
	}
	if main.Folder.Bytes >= 1<<20 {
		t.Errorf("main bytes %d include the nested worktree", main.Folder.Bytes)
	}
	if b := item(t, r, "worktree-agent-a").Folder.Bytes; b < 1<<20 {
		t.Errorf("nested worktree bytes = %d", b)
	}

	p := item(t, r, "plain")
	if p.Folder.RebuildableBytes < 20000 || p.Folder.Bytes < p.Folder.RebuildableBytes+15000 {
		t.Errorf("plain folder = %+v", p.Folder)
	}
	if p.Folder.Dirty != 0 {
		t.Errorf("ignored files counted dirty: %d", p.Folder.Dirty)
	}
	arts := map[string]contracts.FootprintArtifact{}
	for _, a := range p.Artifacts {
		arts[a.Path] = a
	}
	if a := arts["test-results/"]; a.Kind != contracts.ArtifactTestOutput || a.Bytes < 10000 {
		t.Errorf("test-results artifact = %+v (all %+v)", a, p.Artifacts)
	}
	if a := arts["run.log"]; a.Kind != contracts.ArtifactLog || a.Bytes < 5000 {
		t.Errorf("log artifact = %+v", a)
	}
}

func TestResolveRepos(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, false)
	root := filepath.Dir(dir)
	gitT(t, dir, "worktree", "add", "-q", "-b", "wt", filepath.Join(root, "linked"), "main")
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := newRepo(t, false)
	got := resolveRepos(context.Background(), []string{
		filepath.Join(root, "linked"),
		filepath.Join(dir, "sub", "deeper"),
		dir,
		filepath.Join(dir, ".git"),
		t.TempDir(), // not a repo
		filepath.Join(root, "missing"),
		other,
	})
	want := []string{dir, other}
	if want[0] > want[1] {
		want[0], want[1] = want[1], want[0]
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("resolveRepos = %v, want %v", got, want)
	}
}

func TestScanAll(t *testing.T) {
	t.Parallel()
	a := newRepo(t, true)
	b := newRepo(t, false)
	gitT(t, b, "branch", "side")
	fp := NewScanner().Scan(context.Background(), Inputs{MinAge: -1, Repos: []string{b, a, a}})
	if len(fp.Repos) != 2 || fp.ScannedAt.IsZero() {
		t.Fatalf("scan = %+v", fp)
	}
	if fp.Totals.Checkout.Items != 2 || fp.Totals.Safe.Items != 1 {
		t.Errorf("totals = %+v", fp.Totals)
	}
	// When History fails, each repo gets exactly one note about it.
	if _, _, err := History(context.Background(), a, "main", nil); err != nil {
		notes := 0
		for _, n := range fp.Notes {
			if strings.Contains(n, "history") {
				notes++
			}
		}
		if notes != 2 {
			t.Errorf("notes = %v", fp.Notes)
		}
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()
	dir := newRepo(t, true)
	if err := fetch(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "FETCH_HEAD")); err != nil {
		t.Errorf("no FETCH_HEAD after fetch: %v", err)
	}
	if err := fetch(context.Background(), newRepo(t, false)); err != nil {
		t.Errorf("fetch without a remote = %v", err)
	}
}
