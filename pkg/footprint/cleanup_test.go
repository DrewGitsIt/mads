package footprint

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// cfx is a real repo in a temp dir plus helpers to build the "fresh scan"
// cleanup takes (the scan itself is another workstream's; tests describe
// items by hand from the git state they set up).
type cfx struct {
	t    *testing.T
	root string // temp dir holding the repo and its worktree folders
	repo string // main folder
}

func newClRepo(t *testing.T) *cfx {
	t.Helper()
	root := canonicalPath(t.TempDir())
	f := &cfx{t: t, root: root, repo: filepath.Join(root, "repo")}
	if err := os.MkdirAll(f.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	f.git(f.repo, "init", "-q", "-b", "main")
	f.write(f.repo, "README.md", "hello\n")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "initial")
	return f
}

func (f *cfx) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *cfx) write(dir, rel, body string) {
	f.t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// worktree adds a folder for a new branch with one commit of its own.
func (f *cfx) worktree(branch string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, "wt-"+strings.ReplaceAll(branch, "/", "-"))
	f.git(f.repo, "worktree", "add", "-q", "-b", branch, dir, "main")
	f.write(dir, branch+".txt", branch+"\n")
	f.git(dir, "add", "-A")
	f.git(dir, "commit", "-q", "-m", "work on "+branch)
	return dir
}

func (f *cfx) tip(ref string) string { f.t.Helper(); return f.git(f.repo, "rev-parse", ref) }

func (f *cfx) hasRef(ref string) bool {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", ref)
	cmd.Dir = f.repo
	cmd.Env = gitEnv()
	return cmd.Run() == nil
}

// item describes branch as a scan would; folder "" means no folder.
func (f *cfx) item(branch, safety, folder string) contracts.FootprintItem {
	f.t.Helper()
	it := contracts.FootprintItem{
		ID:      f.repo + "#" + branch,
		Branch:  branch,
		Tip:     f.tip("refs/heads/" + branch),
		Safety:  safety,
		Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictInMain},
	}
	if folder != "" {
		it.Folder = &contracts.FootprintFolder{Path: folder, Bytes: -1, RebuildableBytes: -1}
	}
	return it
}

func (f *cfx) scan(items ...contracts.FootprintItem) []contracts.FootprintRepo {
	return []contracts.FootprintRepo{{
		Path:       f.repo,
		Name:       "repo",
		Central:    contracts.FootprintCentral{Ref: "main", Local: "main", Source: contracts.CentralLocalOnly},
		CheckedOut: "main",
		Items:      items,
	}}
}

var clNow = time.Date(2026, 11, 9, 15, 4, 5, 0, time.UTC)

func clPinned() time.Time { return clNow }

func clExists(p string) bool { _, err := os.Lstat(p); return err == nil }

func clSkips(s []contracts.FootprintSkip) map[string]string {
	m := map[string]string{}
	for _, x := range s {
		m[x.ID] = x.Reason
	}
	return m
}

// --- Plan -----------------------------------------------------------------

func clFakeRepo(items ...contracts.FootprintItem) contracts.FootprintRepo {
	return contracts.FootprintRepo{
		Path:       "/r",
		Central:    contracts.FootprintCentral{Ref: "origin/main", Local: "main", Source: contracts.CentralOriginHead},
		CheckedOut: "dev",
		Items:      items,
	}
}

func clFakeItem(branch, safety string, mut ...func(*contracts.FootprintItem)) contracts.FootprintItem {
	it := contracts.FootprintItem{ID: "/r#" + branch, Branch: branch, Tip: "t-" + branch, Safety: safety}
	for _, m := range mut {
		m(&it)
	}
	return it
}

func clWithFolder(path string, bytes int64) func(*contracts.FootprintItem) {
	return func(it *contracts.FootprintItem) {
		it.Folder = &contracts.FootprintFolder{Path: path, Bytes: bytes, RebuildableBytes: -1}
	}
}

func TestPlanRemoveSkipReasons(t *testing.T) {
	repo := clFakeRepo(
		clFakeItem("dirty", contracts.SafetyKeep, clWithFolder("/w/dirty", 10), func(it *contracts.FootprintItem) {
			it.Folder.Dirty = 3
			it.Reasons = []string{contracts.ReasonUncommitted, contracts.ReasonLiveSession}
		}),
		clFakeItem("live", contracts.SafetyKeep, func(it *contracts.FootprintItem) { it.Reasons = []string{contracts.ReasonLiveSession} }),
		clFakeItem("proc", contracts.SafetyKeep, func(it *contracts.FootprintItem) { it.Reasons = []string{contracts.ReasonLiveProcess} }),
		clFakeItem("locked", contracts.SafetyKeep, func(it *contracts.FootprintItem) { it.Reasons = []string{contracts.ReasonLocked} }),
		clFakeItem("unlanded", contracts.SafetyKeep, func(it *contracts.FootprintItem) { it.Reasons = []string{contracts.ReasonUnlanded} }),
		clFakeItem("review", contracts.SafetyReview),
		clFakeItem("dev", contracts.SafetyCheckout, clWithFolder("/r", 1000), func(it *contracts.FootprintItem) { it.Folder.Primary = true }),
		// Never items, but refused even if a scan slipped them in as safe.
		clFakeItem("main", contracts.SafetySafe),
		clFakeItem("primary", contracts.SafetySafe, clWithFolder("/r", 1000), func(it *contracts.FootprintItem) { it.Folder.Primary = true }),
	)
	repo.Items = append(repo.Items, clFakeItem("dev2", contracts.SafetySafe, func(it *contracts.FootprintItem) { it.Branch = "dev" }))
	ids := []string{"/r#gone"}
	for _, it := range repo.Items {
		ids = append(ids, it.ID)
	}
	p := Plan(context.Background(), []contracts.FootprintRepo{repo}, contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: ids})
	if len(p.Actions) != 0 {
		t.Fatalf("actions = %+v, want none", p.Actions)
	}
	want := map[string]string{
		"/r#gone":     "no longer exists",
		"/r#dirty":    "has 3 uncommitted files",
		"/r#live":     "a session is working in it",
		"/r#proc":     "a program is running in its folder",
		"/r#locked":   "its folder is locked",
		"/r#unlanded": "has work that isn't in main yet",
		"/r#review":   "needs a look — confirm to remove",
		"/r#dev":      "is checked out in the main folder",
		"/r#main":     "is main, the repo's main branch",
		"/r#primary":  "is checked out in the main folder",
		"/r#dev2":     "is checked out in the main folder",
	}
	if got := clSkips(p.Skipped); !reflect.DeepEqual(got, want) {
		t.Errorf("skips:\n got %v\nwant %v", got, want)
	}
}

func TestPlanUnknownMode(t *testing.T) {
	repo := clFakeRepo(clFakeItem("a", contracts.SafetySafe))
	p := Plan(context.Background(), []contracts.FootprintRepo{repo}, contracts.FootprintCleanupRequest{Mode: "shred", Items: []string{"/r#a", "/r#zz"}})
	got := clSkips(p.Skipped)
	if got["/r#a"] != "unknown mode" || got["/r#zz"] != "no longer exists" || len(p.Actions) != 0 {
		t.Errorf("plan = %+v", p)
	}
}

func TestPlanRemoveCountsAndDependents(t *testing.T) {
	kept := func(by, end string) func(*contracts.FootprintItem) {
		return func(it *contracts.FootprintItem) {
			it.Verdict = contracts.FootprintVerdict{Kind: contracts.VerdictKept, KeptBy: by, KeptByEnd: end}
		}
	}
	repo := clFakeRepo(
		clFakeItem("a", contracts.SafetySafe, clWithFolder("/w/a", 100)),
		clFakeItem("b", contracts.SafetyReview, func(it *contracts.FootprintItem) {
			it.Verdict = contracts.FootprintVerdict{Kind: contracts.VerdictDiverged, Ahead: 3}
		}),
		clFakeItem("c1", contracts.SafetySafe, clWithFolder("/w/c1", -1), kept("mid", "keeper")),
		clFakeItem("c2", contracts.SafetySafe, kept("keeper", "")),
		clFakeItem("c3", contracts.SafetySafe, clWithFolder("/w/c3", 50), kept("x", "")),
		clFakeItem("gone", contracts.SafetySafe, clWithFolder("/w/gone", 999), func(it *contracts.FootprintItem) { it.Folder.Missing = true }),
		// review but kept (by a review branch): its work isn't discarded.
		clFakeItem("rk", contracts.SafetyReview, kept("b", "b"), func(it *contracts.FootprintItem) { it.Verdict.Ahead = 7 }),
		// Not removed, kept by a (removed): loses its keeper.
		clFakeItem("d1", contracts.SafetySafe, kept("a", "")),
		clFakeItem("d2", contracts.SafetySafe, kept("q", "a")),
		clFakeItem("keeper", contracts.SafetyKeep),
		clFakeItem("mid", contracts.SafetySafe),
		clFakeItem("x", contracts.SafetySafe),
	)
	req := contracts.FootprintCleanupRequest{
		Mode:          contracts.CleanupRemove,
		Items:         []string{"/r#a", "/r#b", "/r#c1", "/r#c2", "/r#c3", "/r#gone", "/r#rk", "/r#x", "/r#a"},
		ConfirmReview: true,
	}
	p := Plan(context.Background(), []contracts.FootprintRepo{repo}, req)
	if len(p.Skipped) != 0 {
		t.Fatalf("skipped = %+v", p.Skipped)
	}
	if p.Branches != 8 || p.Folders != 3 || p.Bytes != 150 || p.Discards != 3 || p.Repos != 1 {
		t.Errorf("counts: branches=%d folders=%d bytes=%d discards=%d repos=%d", p.Branches, p.Folders, p.Bytes, p.Discards, p.Repos)
	}
	wantDeps := []contracts.FootprintDependent{{Keeper: "keeper", Count: 2}, {Keeper: "a", Count: 2}}
	if !reflect.DeepEqual(p.Dependents, wantDeps) {
		t.Errorf("dependents = %+v, want %+v", p.Dependents, wantDeps)
	}
	day := time.Now().UTC().Format("2006-01-02")
	if got, want := p.Actions[0].ArchiveRef, "refs/mads/archive/"+day+"/a"; got != want {
		t.Errorf("archive ref = %q, want %q", got, want)
	}
	if p.Actions[0].Folder != "/w/a" || p.Actions[1].Folder != "" {
		t.Errorf("folders = %q, %q", p.Actions[0].Folder, p.Actions[1].Folder)
	}
}

func TestPlanClearArtifacts(t *testing.T) {
	arts := func(it *contracts.FootprintItem) {
		it.Artifacts = []contracts.FootprintArtifact{
			{Path: "x.log", Kind: contracts.ArtifactLog, Bytes: 5},
			{Path: "test-results/", Kind: contracts.ArtifactTestOutput, Bytes: 7},
		}
	}
	repo := clFakeRepo(
		clFakeItem("dev", contracts.SafetyCheckout, clWithFolder("/r", 1), func(it *contracts.FootprintItem) { it.Folder.Primary = true }, arts),
		clFakeItem("k", contracts.SafetyKeep, clWithFolder("/w/k", 1), arts),
		clFakeItem("none", contracts.SafetySafe, clWithFolder("/w/none", 1)),
		clFakeItem("nofolder", contracts.SafetySafe),
		clFakeItem("missing", contracts.SafetySafe, clWithFolder("/w/m", 1), func(it *contracts.FootprintItem) { it.Folder.Missing = true }),
	)
	p := Plan(context.Background(), []contracts.FootprintRepo{repo}, contracts.FootprintCleanupRequest{
		Mode: contracts.CleanupClearArtifacts, Items: []string{"/r#dev", "/r#k", "/r#none", "/r#nofolder", "/r#missing"},
	})
	if len(p.Actions) != 2 || p.Bytes != 24 || p.Branches != 0 {
		t.Fatalf("plan = %+v", p)
	}
	if want := []string{"x.log", "test-results/"}; !reflect.DeepEqual(p.Actions[0].Paths, want) {
		t.Errorf("paths = %v", p.Actions[0].Paths)
	}
	want := map[string]string{
		"/r#none":     "has no logs or test output to clear",
		"/r#nofolder": "has no folder",
		"/r#missing":  "its folder is gone",
	}
	if got := clSkips(p.Skipped); !reflect.DeepEqual(got, want) {
		t.Errorf("skips = %v", got)
	}
}

func TestPlanClearRebuildables(t *testing.T) {
	f := newClRepo(t)
	f.write(f.repo, ".gitignore", "node_modules/\n")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "ignore")
	wt := f.worktree("feat")
	f.write(wt, "node_modules/x/index.js", "x")
	f.write(f.repo, "node_modules/y/index.js", "y")
	bare := f.worktree("bare")

	feat := f.item("feat", contracts.SafetyKeep, wt)
	feat.Folder.RebuildableBytes = 42
	main := f.item("main", contracts.SafetyCheckout, f.repo)
	main.Folder.Primary = true
	repos := f.scan(feat, main, f.item("bare", contracts.SafetySafe, bare))
	p := Plan(context.Background(), repos, contracts.FootprintCleanupRequest{
		Mode: contracts.CleanupClearRebuildables, Items: []string{feat.ID, main.ID, f.repo + "#bare"},
	})
	if len(p.Actions) != 1 || !reflect.DeepEqual(p.Actions[0].Paths, []string{"node_modules"}) || p.Bytes != 42 {
		t.Fatalf("plan = %+v", p)
	}
	want := map[string]string{
		main.ID:          "is the repo's main folder — rebuildables are only cleared in extra folders",
		f.repo + "#bare": "has nothing rebuildable to clear",
	}
	if got := clSkips(p.Skipped); !reflect.DeepEqual(got, want) {
		t.Errorf("skips = %v", got)
	}
}

// --- Execute: remove ------------------------------------------------------

func clRemoveReq(ids ...string) contracts.FootprintCleanupRequest {
	return contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: ids}
}

func TestExecuteRemoveHappyPath(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat/x")
	// Ignored content (info/exclude is shared by all worktrees) keeps the
	// folder clean but still counts toward the bytes freed.
	f.write(f.repo, ".git/info/exclude", "node_modules/\n")
	f.write(wt, "node_modules/big.bin", strings.Repeat("z", 1000))
	noFolder := "plain"
	f.git(f.repo, "branch", noFolder, "main")

	it := f.item("feat/x", contracts.SafetySafe, wt)
	tip := it.Tip
	plain := f.item(noFolder, contracts.SafetySafe, "")
	res := Execute(context.Background(), f.scan(it, plain), clRemoveReq(it.ID, plain.ID), ExecOptions{Now: clPinned})
	if len(res.Skipped) != 0 || len(res.Done) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if clExists(wt) {
		t.Error("folder still clExists")
	}
	if f.hasRef("refs/heads/feat/x") || f.hasRef("refs/heads/plain") {
		t.Error("branch still clExists")
	}
	ref := "refs/mads/archive/2026-11-09/feat/x"
	if res.Done[0].ArchiveRef != ref || f.tip(ref) != tip {
		t.Errorf("archive ref %q → want %s at %s", res.Done[0].ArchiveRef, ref, tip)
	}
	if res.Done[0].Bytes < 1000 || res.Bytes != res.Done[0].Bytes {
		t.Errorf("bytes = %d (total %d), want ≥ 1000", res.Done[0].Bytes, res.Bytes)
	}
	if !f.hasRef("refs/mads/archive/2026-11-09/plain") {
		t.Error("plain not archived")
	}
}

func TestExecuteRemoveBranchMoved(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	f.write(wt, "more.txt", "more")
	f.git(wt, "add", "-A")
	f.git(wt, "commit", "-q", "-m", "more")
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "changed since you looked" || len(res.Done) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !clExists(wt) || !f.hasRef("refs/heads/feat") || f.hasRef("refs/mads/archive/2026-11-09/feat") {
		t.Error("something was touched")
	}
}

func TestExecuteRemoveGotDirty(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	f.write(wt, "new-work.go", "package x")
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "has 1 uncommitted file" {
		t.Fatalf("result = %+v", res)
	}
	if !clExists(filepath.Join(wt, "new-work.go")) || !f.hasRef("refs/heads/feat") {
		t.Error("dirty folder was touched")
	}
}

func TestExecuteRemoveLocked(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	f.git(f.repo, "worktree", "lock", "--reason", "busy", wt)
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "its folder is locked" || !clExists(wt) {
		t.Fatalf("result = %+v", res)
	}
}

func TestExecuteRemoveLiveSession(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	var asked string
	live := func(folder string) bool { asked = folder; return true }
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned, LiveFolder: live})
	if got := clSkips(res.Skipped)[it.ID]; got != "a session is working in it" || !clExists(wt) || asked != wt {
		t.Fatalf("result = %+v (asked %q)", res, asked)
	}
}

func TestExecuteRemoveLiveProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no live-process detection on " + runtime.GOOS)
	}
	f := newClRepo(t)
	wt := f.worktree("feat")
	f.write(wt, "sub/keep.txt", "x")
	f.git(wt, "add", "-A")
	f.git(wt, "commit", "-q", "-m", "sub")
	it := f.item("feat", contracts.SafetySafe, wt)
	cmd := exec.Command("sleep", "30")
	cmd.Dir = filepath.Join(wt, "sub")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	start := time.Now()
	live, err := liveProcessIn(context.Background(), wt)
	if err != nil || !live {
		t.Fatalf("liveProcessIn = %v, %v", live, err)
	}
	// One process-table scan (lsof on darwin) normally takes ~0.2 s, but on a
	// loaded machine it has measured over 1 s. The bound catches a scan that
	// hangs or walks something it shouldn't, not ordinary scheduling delay.
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("liveProcessIn took %v", d)
	}
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "a program is running in its folder" || !clExists(wt) {
		t.Fatalf("result = %+v", res)
	}
	if live, err := liveProcessIn(context.Background(), f.root+"/elsewhere"); err != nil || live {
		t.Errorf("unrelated folder live = %v, %v", live, err)
	}
}

func TestExecuteRemoveMissingFolderPrunes(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	it.Folder.Missing = true
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if len(res.Done) != 1 || res.Done[0].Bytes != 0 {
		t.Fatalf("result = %+v", res)
	}
	if f.hasRef("refs/heads/feat") || strings.Contains(f.git(f.repo, "worktree", "list"), "wt-feat") {
		t.Error("branch or worktree registration left behind")
	}
}

func TestExecuteRemoveFolderFailureKeepsBranch(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix permissions as a non-root user")
	}
	f := newClRepo(t)
	// The folder sits in a parent we then make read-only: git can't unlink
	// the folder itself, so worktree remove fails.
	parent := filepath.Join(f.root, "ro")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(parent, "feat")
	f.git(f.repo, "worktree", "add", "-q", "-b", "feat", wt, "main")
	it := f.item("feat", contracts.SafetySafe, wt)
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	reason := clSkips(res.Skipped)[it.ID]
	if !strings.HasPrefix(reason, "couldn't remove its folder, so the branch was kept") || len(res.Done) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !f.hasRef("refs/heads/feat") {
		t.Error("branch deleted despite folder failure")
	}
	if f.tip("refs/mads/archive/2026-11-09/feat") != it.Tip {
		t.Error("archive ref missing")
	}
}

func TestExecuteRemoveNestedRepo(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	f.write(f.repo, ".git/info/exclude", "inner/\n")
	inner := filepath.Join(wt, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	f.git(inner, "init", "-q")
	it := f.item("feat", contracts.SafetySafe, wt)
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "has another repo or worktree inside it" || !clExists(inner) {
		t.Fatalf("result = %+v", res)
	}
}

func TestExecuteRemoveReviewAndCancel(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetyReview, wt)
	res := Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "needs a look — confirm to remove" {
		t.Fatalf("result = %+v", res)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := clRemoveReq(it.ID)
	req.ConfirmReview = true
	res = Execute(ctx, f.scan(it), req, ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "cancelled before it ran" || !clExists(wt) {
		t.Fatalf("cancelled result = %+v", res)
	}
	res = Execute(context.Background(), f.scan(it), req, ExecOptions{Now: clPinned})
	if len(res.Done) != 1 || clExists(wt) {
		t.Fatalf("confirmed result = %+v", res)
	}
}

func TestArchiveTipCollision(t *testing.T) {
	f := newClRepo(t)
	ctx := context.Background()
	first := f.tip("main")
	ref, err := archiveTip(ctx, f.repo, clNow, "fix", first)
	if err != nil || ref != "refs/mads/archive/2026-11-09/fix" {
		t.Fatalf("first = %q, %v", ref, err)
	}
	// The same tip again reuses the ref.
	if again, err := archiveTip(ctx, f.repo, clNow, "fix", first); err != nil || again != ref {
		t.Fatalf("again = %q, %v", again, err)
	}
	f.write(f.repo, "b.txt", "b")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "b")
	second := f.tip("main")
	ref2, err := archiveTip(ctx, f.repo, clNow, "fix", second)
	if err != nil || ref2 != "refs/mads/archive/2026-11-09-2/fix" || f.tip(ref2) != second || f.tip(ref) != first {
		t.Fatalf("second = %q, %v", ref2, err)
	}
	// A directory/file clash ("fix" clExists, now "fix/sub") moves on too.
	ref3, err := archiveTip(ctx, f.repo, clNow, "fix/sub", second)
	if err != nil || ref3 != "refs/mads/archive/2026-11-09-3/fix/sub" {
		t.Fatalf("clash = %q, %v", ref3, err)
	}
}

// --- Execute: clear -------------------------------------------------------

func TestExecuteClearArtifacts(t *testing.T) {
	f := newClRepo(t)
	f.write(f.repo, ".gitignore", "*.log\ntest-results/\nlogs\n")
	f.write(f.repo, "tracked.log.txt", "tracked")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "ignores")
	f.write(f.repo, "debug.log", strings.Repeat("d", 100))
	f.write(f.repo, "ui/test-results/r.json", strings.Repeat("r", 50))
	f.write(f.repo, "untracked.txt", "mine")
	// Outside the repo: must survive whatever is linked to it.
	outside := filepath.Join(f.root, "outside")
	f.write(outside, "real.log", "precious")
	f.write(outside, "a.log", "precious too")
	if err := os.Symlink(filepath.Join(outside, "real.log"), filepath.Join(f.repo, "link.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.repo, "logs")); err != nil {
		t.Fatal(err)
	}
	it := f.item("main", contracts.SafetyCheckout, f.repo)
	it.Folder.Primary = true
	it.Artifacts = []contracts.FootprintArtifact{
		{Path: "debug.log", Kind: contracts.ArtifactLog},
		{Path: "ui/test-results/", Kind: contracts.ArtifactTestOutput},
		{Path: "link.log", Kind: contracts.ArtifactLog},
		// Not from a scan: tracked, untracked, escaping, through a link.
		{Path: "tracked.log.txt", Kind: contracts.ArtifactLog},
		{Path: "untracked.txt", Kind: contracts.ArtifactLog},
		{Path: "../outside/a.log", Kind: contracts.ArtifactLog},
		{Path: "logs/a.log", Kind: contracts.ArtifactLog},
	}
	res := Execute(context.Background(), f.scan(it), contracts.FootprintCleanupRequest{Mode: contracts.CleanupClearArtifacts, Items: []string{it.ID}}, ExecOptions{})
	if len(res.Done) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if want := []string{"debug.log", "ui/test-results/", "link.log"}; !reflect.DeepEqual(res.Done[0].Paths, want) {
		t.Errorf("cleared %v, want %v", res.Done[0].Paths, want)
	}
	if res.Bytes != 150 {
		t.Errorf("bytes = %d, want 150", res.Bytes)
	}
	for _, gone := range []string{"debug.log", "ui/test-results", "link.log"} {
		if clExists(filepath.Join(f.repo, gone)) {
			t.Errorf("%s survived", gone)
		}
	}
	for _, kept := range []string{
		filepath.Join(f.repo, "tracked.log.txt"), filepath.Join(f.repo, "untracked.txt"),
		filepath.Join(f.repo, "README.md"), filepath.Join(outside, "real.log"), filepath.Join(outside, "a.log"),
	} {
		if !clExists(kept) {
			t.Errorf("%s was deleted", kept)
		}
	}
}

func TestExecuteClearRebuildables(t *testing.T) {
	f := newClRepo(t)
	f.write(f.repo, ".gitignore", "node_modules/\n")
	f.write(f.repo, "dist/keep.js", "tracked dist")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "setup")
	wt := f.worktree("feat")
	f.write(wt, "node_modules/pkg/index.js", strings.Repeat("n", 200))
	f.write(wt, "ui/node_modules/x.js", strings.Repeat("u", 20))
	it := f.item("feat", contracts.SafetyKeep, wt)
	res := Execute(context.Background(), f.scan(it), contracts.FootprintCleanupRequest{Mode: contracts.CleanupClearRebuildables, Items: []string{it.ID}}, ExecOptions{})
	if len(res.Done) != 1 || res.Bytes != 220 {
		t.Fatalf("result = %+v", res)
	}
	if clExists(filepath.Join(wt, "node_modules")) || clExists(filepath.Join(wt, "ui/node_modules")) {
		t.Error("node_modules survived")
	}
	for _, kept := range []string{"dist/keep.js", "feat.txt", ".gitignore", "README.md"} {
		if !clExists(filepath.Join(wt, kept)) {
			t.Errorf("tracked %s was deleted", kept)
		}
	}
	if st := f.git(wt, "status", "--porcelain"); st != "" {
		t.Errorf("folder dirty after clear: %q", st)
	}
	// The live guard applies to clearing too.
	f.write(wt, "node_modules/again.js", "a")
	res = Execute(context.Background(), f.scan(it), contracts.FootprintCleanupRequest{Mode: contracts.CleanupClearRebuildables, Items: []string{it.ID}},
		ExecOptions{LiveFolder: func(string) bool { return true }})
	if got := clSkips(res.Skipped)[it.ID]; got != "a session is working in it" || !clExists(filepath.Join(wt, "node_modules/again.js")) {
		t.Fatalf("live result = %+v", res)
	}
}

func TestPathInFolder(t *testing.T) {
	root := canonicalPath(t.TempDir())
	outside := canonicalPath(t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	for rel, ok := range map[string]bool{
		"a/b":           true,
		"a/b/":          true,
		"a/x.log":       true,
		"out":           true, // the link itself (RemoveAll deletes the link)
		"out/x.log":     false,
		"../x":          false,
		"a/../../x":     false,
		"/etc/passwd":   false,
		".":             false,
		"":              false,
		".git":          false,
		"a/.git":        false,
		"missing/x.log": false,
	} {
		if _, got := pathInFolder(root, rel); got != ok {
			t.Errorf("pathInFolder(%q) ok = %v, want %v", rel, got, ok)
		}
	}
}

// --- DiscardUncommitted: a card's Clean up on work with uncommitted files ---

// clDiscardReq is what a card sends: the items, and the fingerprints of the
// uncommitted state each was scanned with.
func clDiscardReq(its ...contracts.FootprintItem) contracts.FootprintCleanupRequest {
	r := contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, ConfirmReview: true, DiscardUncommitted: true, UncommittedFingerprints: map[string]string{}}
	for _, it := range its {
		r.Items = append(r.Items, it.ID)
		if it.Folder != nil && it.Folder.DirtyFingerprint != "" {
			r.UncommittedFingerprints[it.ID] = it.Folder.DirtyFingerprint
		}
	}
	return r
}

// clDirty is a worktree item the scan classed keep because of uncommitted
// files (as safety.go does), with n uncommitted files written.
func clDirty(f *cfx, branch string, n int) (string, contracts.FootprintItem) {
	wt := f.worktree(branch)
	for i := 0; i < n; i++ {
		f.write(wt, fmt.Sprintf("scratch%d.txt", i), "uncommitted")
	}
	it := f.item(branch, contracts.SafetyKeep, wt)
	it.Folder.Dirty = n
	fp, err := UncommittedFingerprint(context.Background(), wt)
	if err != nil {
		f.t.Fatal(err)
	}
	it.Folder.DirtyFingerprint = fp
	it.Reasons = []string{contracts.ReasonUncommitted, contracts.ReasonUnlanded}
	return wt, it
}

func TestDiscardUncommittedRemovesDirtyFolderAndArchivesTip(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 2)
	tip := it.Tip
	p := Plan(context.Background(), f.scan(it), clDiscardReq(it))
	if len(p.Actions) != 1 || p.DiscardsUncommitted != 2 || p.Actions[0].DiscardsUncommitted != 2 {
		t.Fatalf("plan = %+v", p)
	}
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if len(res.Skipped) != 0 || len(res.Done) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if res.Done[0].DiscardsUncommitted != 2 {
		t.Errorf("done discards = %d, want 2", res.Done[0].DiscardsUncommitted)
	}
	if clExists(wt) || f.hasRef("refs/heads/feat") {
		t.Error("folder or branch still there")
	}
	// The committed tip is archived; the uncommitted files are simply gone.
	if got := f.tip("refs/mads/archive/2026-11-09/feat"); got != tip {
		t.Errorf("archive at %s, want %s", got, tip)
	}
	if out := f.git(f.repo, "log", "--all", "--format=%H", "--", "scratch0.txt"); out != "" {
		t.Errorf("uncommitted file reached history: %q", out)
	}
}

func TestDiscardUncommittedNeedsTheFlag(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	req := clRemoveReq(it.ID)
	req.ConfirmReview = true // covers "unlanded", not the dirty folder
	p := Plan(context.Background(), f.scan(it), req)
	if got := clSkips(p.Skipped)[it.ID]; got != "has 1 uncommitted file" {
		t.Fatalf("plan skips = %v", p.Skipped)
	}
	res := Execute(context.Background(), f.scan(it), req, ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "has 1 uncommitted file" || len(res.Done) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !clExists(filepath.Join(wt, "scratch0.txt")) || !f.hasRef("refs/heads/feat") {
		t.Error("dirty folder was touched")
	}
}

// Only what the user saw may be discarded: anything that changed in the
// folder after the scan is skipped and left untouched.
func TestDiscardUncommittedOnlyWhatWasSeen(t *testing.T) {
	cases := map[string]func(f *cfx, wt string){
		"a new file":         func(f *cfx, wt string) { f.write(wt, "late.txt", "x") },
		"a modified file":    func(f *cfx, wt string) { f.write(wt, "scratch0.txt", "edited after the card was drawn") },
		"a tracked edit":     func(f *cfx, wt string) { f.write(wt, "feat.txt", "changed tracked file") },
		"a newly staged one": func(f *cfx, wt string) { f.git(wt, "add", "scratch0.txt") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newClRepo(t)
			wt, it := clDirty(f, "feat", 1)
			change(f, wt)
			req := clDiscardReq(it)
			for what, res := range map[string]contracts.FootprintCleanupResult{
				"execute": Execute(context.Background(), f.scan(it), req, ExecOptions{Now: clPinned}),
			} {
				if got := clSkips(res.Skipped)[it.ID]; got != "changed since you looked: new uncommitted changes" || len(res.Done) != 0 {
					t.Fatalf("%s: result = %+v", what, res)
				}
			}
			if !clExists(wt) || !f.hasRef("refs/heads/feat") || f.hasRef("refs/mads/archive/2026-11-09/feat") {
				t.Error("the folder, branch or archive was touched")
			}
		})
	}
}

func TestDiscardUncommittedUnchangedIsRemoved(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 2)
	// A second look finds the same state: the fingerprint is stable.
	again, err := UncommittedFingerprint(context.Background(), wt)
	if err != nil || again != it.Folder.DirtyFingerprint {
		t.Fatalf("fingerprint changed between looks: %q vs %q (%v)", again, it.Folder.DirtyFingerprint, err)
	}
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if len(res.Done) != 1 || clExists(wt) {
		t.Fatalf("result = %+v", res)
	}
}

// A folder that was clean at the scan has no approved fingerprint, so dirt
// that appeared since is never discarded.
func TestDiscardUncommittedCleanAtScanThenDirty(t *testing.T) {
	f := newClRepo(t)
	wt := f.worktree("feat")
	it := f.item("feat", contracts.SafetySafe, wt)
	f.write(wt, "late.txt", "x")
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "changed since you looked: new uncommitted changes" || len(res.Done) != 0 || !clExists(filepath.Join(wt, "late.txt")) {
		t.Fatalf("result = %+v", res)
	}
}

// The request can't approve what the scan never saw: a missing or wrong
// fingerprint skips the item in Plan too.
func TestDiscardUncommittedNeedsTheSeenFingerprint(t *testing.T) {
	f := newClRepo(t)
	_, it := clDirty(f, "feat", 1)
	for name, fps := range map[string]map[string]string{"none": nil, "wrong": {it.ID: "deadbeef"}} {
		req := clDiscardReq(it)
		req.UncommittedFingerprints = fps
		p := Plan(context.Background(), f.scan(it), req)
		if got := clSkips(p.Skipped)[it.ID]; got != "changed since you looked: new uncommitted changes" || len(p.Actions) != 0 {
			t.Errorf("%s: plan = %+v", name, p)
		}
	}
}

func TestDiscardUncommittedNeverOverridesLiveness(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned, LiveFolder: func(string) bool { return true }})
	if got := clSkips(res.Skipped)[it.ID]; got != "a session is working in it" || !clExists(filepath.Join(wt, "scratch0.txt")) {
		t.Fatalf("live session: %+v", res)
	}

	// The scan's own live reasons refuse too, in Plan.
	for reason, want := range map[string]string{
		contracts.ReasonLiveSession: "a session is working in it",
		contracts.ReasonLiveProcess: "a program is running in its folder",
		contracts.ReasonLocked:      "its folder is locked",
	} {
		li := it
		li.Reasons = []string{contracts.ReasonUncommitted, reason}
		p := Plan(context.Background(), f.scan(li), clDiscardReq(li))
		if got := clSkips(p.Skipped)[li.ID]; got != want || len(p.Actions) != 0 {
			t.Errorf("%s: plan = %+v", reason, p)
		}
	}
}

func TestDiscardUncommittedLockedAtExecution(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	f.git(f.repo, "worktree", "lock", "--reason", "busy", wt)
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "its folder is locked" || !clExists(filepath.Join(wt, "scratch0.txt")) {
		t.Fatalf("result = %+v", res)
	}
}

func TestDiscardUncommittedLiveProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no live-process detection on " + runtime.GOOS)
	}
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	cmd := exec.Command("sleep", "30")
	cmd.Dir = wt
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "a program is running in its folder" || !clExists(filepath.Join(wt, "scratch0.txt")) {
		t.Fatalf("result = %+v", res)
	}
}

func TestDiscardUncommittedTipMovedSinceTheScan(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	f.write(wt, "more.txt", "more")
	f.git(wt, "add", "more.txt")
	f.git(wt, "commit", "-q", "-m", "more")
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "changed since you looked" || !clExists(filepath.Join(wt, "scratch0.txt")) || f.hasRef("refs/mads/archive/2026-11-09/feat") {
		t.Fatalf("result = %+v", res)
	}
}

func TestDiscardUncommittedNestedRepoStillRefused(t *testing.T) {
	f := newClRepo(t)
	wt, it := clDirty(f, "feat", 1)
	inner := filepath.Join(wt, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	f.git(inner, "init", "-q")
	res := Execute(context.Background(), f.scan(it), clDiscardReq(it), ExecOptions{Now: clPinned})
	if got := clSkips(res.Skipped)[it.ID]; got != "has another repo or worktree inside it" || !clExists(inner) {
		t.Fatalf("result = %+v", res)
	}
}

func TestDiscardUncommittedNeverTouchesCheckoutOrCentral(t *testing.T) {
	f := newClRepo(t)
	main := f.item("main", contracts.SafetyKeep, "")
	main.Reasons = []string{contracts.ReasonUncommitted}
	p := Plan(context.Background(), f.scan(main), clDiscardReq(main))
	if len(p.Actions) != 0 || len(p.Skipped) != 1 {
		t.Fatalf("plan = %+v", p)
	}
}

// A running owner alone refuses a removal session-wide (manual cleanup), but
// with FolderLiveness (the automation, after BuildPlan judged the folder
// idle) only its folder's own liveness counts (B-live).
func TestExecuteFolderLivenessOwnerRunningAlone(t *testing.T) {
	ownerRunning := func(it *contracts.FootprintItem) {
		it.Reasons = []string{contracts.ReasonLiveSession}
	}
	run := func(opts ExecOptions) (*cfx, string, contracts.FootprintCleanupResult) {
		f := newClRepo(t)
		wt := f.worktree("feat")
		it := f.item("feat", contracts.SafetyKeep, wt)
		ownerRunning(&it)
		opts.Now = clPinned
		return f, wt, Execute(context.Background(), f.scan(it), clRemoveReq(it.ID), opts)
	}

	// Default: refused, as before.
	f, wt, res := run(ExecOptions{})
	if got := clSkips(res.Skipped)[f.repo+"#feat"]; got != "a session is working in it" || !clExists(wt) {
		t.Fatalf("default: %+v", res)
	}
	// Per folder, and the folder is idle: removed (archived first).
	f, wt, res = run(ExecOptions{FolderLiveness: true, LiveFolder: func(string) bool { return false }})
	if len(res.Done) != 1 || clExists(wt) || f.hasRef("refs/heads/feat") || res.Done[0].ArchiveRef == "" || !f.hasRef(res.Done[0].ArchiveRef) {
		t.Fatalf("per-folder, idle: %+v", res)
	}
	// Per folder, and a session works in that folder: still refused.
	f, wt, res = run(ExecOptions{FolderLiveness: true, LiveFolder: func(string) bool { return true }})
	if got := clSkips(res.Skipped)[f.repo+"#feat"]; got != "a session is working in it" || !clExists(wt) || !f.hasRef("refs/heads/feat") {
		t.Fatalf("per-folder, live: %+v", res)
	}
	// FolderLiveness relaxes nothing else: a dirty folder with it is refused.
	f2 := newClRepo(t)
	wt2 := f2.worktree("dirty")
	f2.write(wt2, "scratch.txt", "x")
	it := f2.item("dirty", contracts.SafetyKeep, wt2)
	it.Reasons = []string{contracts.ReasonLiveSession, contracts.ReasonUncommitted}
	res = Execute(context.Background(), f2.scan(it), clRemoveReq(it.ID), ExecOptions{Now: clPinned, FolderLiveness: true})
	if got := clSkips(res.Skipped)[it.ID]; !strings.Contains(got, "uncommitted") || !clExists(wt2) {
		t.Fatalf("dirty with FolderLiveness: %+v", res)
	}
}
