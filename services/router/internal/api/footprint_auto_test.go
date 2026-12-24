package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// The automation (footprint_auto.go) against real git repos in temp dirs, a
// real Data Service, and pkg/footprint's real scan and cleanup. Nothing here
// touches a real repo: every repo, worktree and MADS_HOME is a t.TempDir().
//
// The clock is pinned ten days ahead of the machine's, so the work these
// tests create seconds ago is idle, past the age guard and not live.

// recBackend wraps the real backend: it records every Execute request, can
// run a hook at the start of one (to change the repo between the plan and
// the act), and can gate Scan and the first Execute.
type recBackend struct {
	api.FootprintBackend

	mu       sync.Mutex
	reqs     []contracts.FootprintCleanupRequest
	hooks    map[string]func() // first item ID of a request -> run before it executes
	inExec   int
	maxExec  int
	execGate chan struct{} // the first Execute blocks until it is closed
	entered  chan struct{} // signalled when an Execute starts, when non-nil
	scanGate chan struct{} // Scan blocks until closed (closed = nil'd by the test)
	scans    int
	anyHook  func() // runs before any Execute (after its own hook)

	restoreGate chan struct{} // Restore blocks until closed
	inRestore   bool
}

func (b *recBackend) Restore(ctx context.Context, repo, ref string) (string, error) {
	b.mu.Lock()
	b.inRestore = true
	gate := b.restoreGate
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return b.FootprintBackend.Restore(ctx, repo, ref)
}

func (b *recBackend) Scan(ctx context.Context, in footprint.Inputs) contracts.Footprint {
	b.mu.Lock()
	b.scans++
	gate := b.scanGate
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return b.FootprintBackend.Scan(ctx, in)
}

func (b *recBackend) Execute(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, opts footprint.ExecOptions) contracts.FootprintCleanupResult {
	b.mu.Lock()
	b.reqs = append(b.reqs, req)
	b.inExec++
	b.maxExec = max(b.maxExec, b.inExec)
	hook := b.hooks[req.Items[0]]
	if b.anyHook != nil {
		hook = b.anyHook
	}
	gate := b.execGate
	b.execGate = nil // only the first one waits
	entered := b.entered
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.inExec--; b.mu.Unlock() }()
	if entered != nil {
		entered <- struct{}{}
	}
	if gate != nil {
		<-gate
	}
	if hook != nil {
		hook()
	}
	return b.FootprintBackend.Execute(ctx, repos, req, opts)
}

func (b *recBackend) requests() []contracts.FootprintCleanupRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]contracts.FootprintCleanupRequest(nil), b.reqs...)
}

func (b *recBackend) scanCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.scans
}

// syncBuf is a log sink safe to read while other goroutines still log.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type autoWorld struct {
	t    *testing.T
	repo string // the repo's main folder, on main
	home string // MADS_HOME
	data *dataclient.Client
	fp   *api.Footprint
	be   *recBackend
	srv  *httptest.Server
	ran  chan api.FootprintAutoReport
	// offset moves the clock ahead of the machine's.
	offset atomic.Int64
}

func (w *autoWorld) now() time.Time { return time.Now().Add(time.Duration(w.offset.Load())) }

// gitEnv isolates git from the developer's config.
func gitEnv(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, []byte("[init]\n\tdefaultBranch = main\n[user]\n\tname = t\n\temail = t@t\n[advice]\n\tdetachedHead = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@t")
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (in %s): %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitIn(t *testing.T, dir, file, body, msg string) string {
	t.Helper()
	p := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", msg)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type autoOpt func(*api.FootprintOptions)

func newAutoWorld(t *testing.T, opts ...autoOpt) *autoWorld {
	t.Helper()
	gitEnv(t)
	w := &autoWorld{t: t, ran: make(chan api.FootprintAutoReport, 64)}
	w.offset.Store(int64(10 * 24 * time.Hour))
	root := realPath(t, t.TempDir())
	w.repo, w.home = filepath.Join(root, "work"), filepath.Join(root, "home")
	for _, d := range []string{w.repo, w.home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, w.repo, "init", "-q")
	commitIn(t, w.repo, ".gitignore", "node_modules/\n", "init")

	w.data = dataclient.New(datatest.Start(t), "router")
	w.be = &recBackend{FootprintBackend: api.DefaultFootprintBackend(), hooks: map[string]func(){}}
	fo := api.FootprintOptions{
		Data: w.data, MadsHome: w.home, Backend: w.be, Now: w.now,
		Auto: api.FootprintAutoOptions{Debounce: 30 * time.Millisecond, Ran: func(r api.FootprintAutoReport) { w.ran <- r }},
	}
	for _, o := range opts {
		o(&fo)
	}
	w.fp = api.NewFootprint(fo)
	t.Cleanup(w.fp.Close)
	sup := supervisor.New(w.data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	ro := testOptions(t, w.data, sup)
	ro.Footprint = w.fp
	w.srv = httptest.NewServer(api.New(ro))
	t.Cleanup(w.srv.Close)

	return w
}

func (w *autoWorld) setFlag(on bool) {
	w.t.Helper()
	ctx := context.Background()
	cfg, err := w.data.Config(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	cfg.FeatureFlags.FootprintAutoCleanup = on
	if err := w.data.UpdateConfig(ctx, &cfg); err != nil {
		w.t.Fatal(err)
	}
}

// session creates a session working in the main folder; live ones stay
// active, idle ones are set inactive.
func (w *autoWorld) session(name string, live bool) *contracts.Session {
	w.t.Helper()
	ctx := context.Background()
	s := &contracts.Session{Name: name, Provider: "fake", Dir: w.repo}
	if err := w.data.CreateSession(ctx, s); err != nil {
		w.t.Fatal(err)
	}
	if !live {
		if err := w.data.SetSessionActivity(ctx, s.ID, contracts.SessionInactive); err != nil {
			w.t.Fatal(err)
		}
	}
	return s
}

// work makes a branch with its own folder under owner's session-worktrees
// (mads' layout, so the folder is the owner's), one commit on it, and with
// merged lands it in main with a merge commit. Returns the folder.
func (w *autoWorld) work(owner *contracts.Session, branch string, merged bool) string {
	w.t.Helper()
	folder := filepath.Join(w.home, "session-worktrees", owner.ID, branch)
	return w.workAt(folder, branch, merged)
}

func (w *autoWorld) workAt(folder, branch string, merged bool) string {
	w.t.Helper()
	gitIn(w.t, w.repo, "worktree", "add", "-q", "-b", branch, folder, "main")
	folder = realPath(w.t, folder)
	commitIn(w.t, folder, branch+".txt", branch+" work\n", branch+" work")
	if merged {
		gitIn(w.t, w.repo, "merge", "-q", "--no-ff", "-m", "merge "+branch, branch)
	}
	return folder
}

// branchOnly makes a branch without a folder at main's tip: in main already.
func (w *autoWorld) branchOnly(branch string) {
	w.t.Helper()
	gitIn(w.t, w.repo, "branch", branch, "main")
}

func (w *autoWorld) hasBranch(branch string) bool {
	w.t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = w.repo
	return cmd.Run() == nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// scan runs the first scan to completion.
func (w *autoWorld) scan() {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		s := w.fp.Snapshot(true)
		if !s.Scanning && !s.ScannedAt.IsZero() {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatal("no scan after 20s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (w *autoWorld) run() api.FootprintAutoReport {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return w.fp.RunAutoOnce(ctx, "test")
}

func (w *autoWorld) receipts() []contracts.FootprintReceipt {
	w.t.Helper()
	list, err := w.data.FootprintReceipts(context.Background(), time.Time{})
	if err != nil {
		w.t.Fatal(err)
	}
	return list
}

func (w *autoWorld) heldNotes(sessionID string) []contracts.HeldUpdate {
	w.t.Helper()
	h, err := w.data.HeldUpdates(context.Background(), sessionID)
	if err != nil {
		w.t.Fatal(err)
	}
	return h.Held
}

func (w *autoWorld) plan() contracts.FootprintPlan {
	w.t.Helper()
	resp, err := http.Get(w.srv.URL + "/footprint/plan") //nolint:gosec,noctx // local httptest server
	if err != nil {
		w.t.Fatal(err)
	}
	return decodeJSON[contracts.FootprintPlan](w.t, resp)
}

func (w *autoWorld) updatedEvents() int {
	w.t.Helper()
	evs, err := w.data.Events(context.Background(), 0, "", []string{string(contracts.FootprintUpdated)})
	if err != nil {
		w.t.Fatal(err)
	}
	return len(evs)
}

// assertAutoRequests: everything the automation asked pkg/footprint to do is
// a remove or clear_rebuildables of a bag's own members, with no override.
func (w *autoWorld) assertAutoRequests() {
	w.t.Helper()
	for _, r := range w.be.requests() {
		if r.ConfirmReview || r.DiscardUncommitted || len(r.UncommittedFingerprints) > 0 {
			w.t.Errorf("the automation asked to override a safety check: %+v", r)
		}
		if (r.Mode != contracts.CleanupRemove && r.Mode != contracts.CleanupClearRebuildables) || len(r.Items) == 0 {
			w.t.Errorf("unexpected request %+v", r)
		}
	}
}

func TestAutoFlagOffNothingActs(t *testing.T) {
	w := newAutoWorld(t)
	idle := w.session("Asleep", false)
	live := w.session("Busy", true)
	folderIdle := w.work(idle, "done-idle", true)
	folderLive := w.work(live, "done-live", true)
	// a t1 candidate: an unmerged work with an idle node_modules.
	cache := w.workAt(filepath.Join(w.home, "session-worktrees", idle.ID, "wip"), "wip", false)
	if err := os.MkdirAll(filepath.Join(cache, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "node_modules", "pkg", "i.js"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.scan()
	before, _ := json.Marshal(w.plan())
	scansBefore, eventsBefore := w.be.scanCount(), w.updatedEvents()

	logs := &syncBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	// Default config: the flag was never set, so it is on. Switch it off.
	cfg, err := w.data.Config(context.Background())
	if err != nil || !cfg.FeatureFlags.FootprintAutoCleanup {
		t.Fatalf("the flag must default to on: %v %+v", err, cfg.FeatureFlags)
	}
	w.setFlag(false)
	rep := w.run()
	if rep.Enabled || rep.Candidates < 3 || rep.Removed+rep.Cleared+rep.Notes+rep.Receipts != 0 {
		t.Fatalf("flag off: report %+v, want it to find work and do none", rep)
	}
	// And through the scheduler, as a trigger would.
	w.fp.TriggerAuto("delegate ended")
	select {
	case r := <-w.ran:
		if r.Enabled || r.Removed+r.Cleared != 0 {
			t.Fatalf("scheduled run with the flag off acted: %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the trigger never ran")
	}

	for _, p := range []string{folderIdle, folderLive, filepath.Join(cache, "node_modules", "pkg", "i.js")} {
		if !exists(p) {
			t.Errorf("%s was deleted with the flag off", p)
		}
	}
	if !w.hasBranch("done-idle") || !w.hasBranch("done-live") {
		t.Error("a branch was deleted with the flag off")
	}
	if n := len(w.be.requests()); n != 0 {
		t.Errorf("%d cleanup requests with the flag off", n)
	}
	if n := w.be.scanCount(); n != scansBefore {
		t.Errorf("flag-off runs scanned (%d -> %d)", scansBefore, n)
	}
	if n := w.updatedEvents(); n != eventsBefore {
		t.Errorf("flag-off runs announced footprint.updated (%d -> %d)", eventsBefore, n)
	}
	if got := w.receipts(); len(got) != 0 {
		t.Errorf("receipts with the flag off: %+v", got)
	}
	if len(w.heldNotes(live.ID)) != 0 || len(w.heldNotes(idle.ID)) != 0 {
		t.Error("a note was queued with the flag off")
	}
	if after, _ := json.Marshal(w.plan()); !bytes.Equal(before, after) {
		t.Errorf("the plan changed:\n%s\n%s", before, after)
	}
	if out := logs.String(); !strings.Contains(out, "flag off") || !strings.Contains(out, "would remove") || !strings.Contains(out, "would clear_rebuildables") {
		t.Errorf("no log of what it would do:\n%s", out)
	}
}

func TestAutoRemovesWorkInMainAndWritesReceipt(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Remote mads access research", false)
	folder := w.work(idle, "peer-lanes", true)
	tip := gitIn(t, w.repo, "rev-parse", "peer-lanes")
	w.branchOnly("worktree-agent-lonely") // traced by its harness name
	w.branchOnly("bookmark")              // nobody made it: asked about, never removed

	// Work that is not ours to remove: unmerged, a stranger's folder.
	w.work(idle, "unlanded", false)
	stranger := w.workAt(filepath.Join(realPath(t, t.TempDir()), "stranger"), "stranger", true)

	startedAt := w.now()
	rep := w.run()
	if !rep.Enabled || rep.Removed != 2 || rep.Receipts != 2 {
		t.Fatalf("report = %+v, want peer-lanes and worktree-agent-lonely removed", rep)
	}
	if exists(folder) || w.hasBranch("peer-lanes") || w.hasBranch("worktree-agent-lonely") {
		t.Error("the work in main wasn't removed")
	}
	if !w.hasBranch("unlanded") || !w.hasBranch("bookmark") || !w.hasBranch("stranger") || !exists(stranger) {
		t.Error("work that isn't ours to remove was touched")
	}
	// The stranger's folder is in main but nobody made it: the plan gives it a
	// card instead of t2, so it never becomes a candidate (the job's own
	// "isn't one mads made" check is the second line of defence).
	if rep.Candidates != 2 || len(rep.Skipped) != 0 {
		t.Errorf("candidates %d, skipped %v: want only the two traced bags, no skip", rep.Candidates, rep.Skipped)
	}

	got := map[string]contracts.FootprintReceipt{}
	for _, r := range w.receipts() {
		got[r.BagKey] = r
	}
	r, ok := got["peer-lanes"]
	if !ok || len(got) != 2 {
		t.Fatalf("receipts = %+v", got)
	}
	cleaned := w.now()
	if r.ID == 0 || r.Repo != w.repo || r.Name != "peer-lanes" || r.SessionID != idle.ID || r.SessionName != idle.Name ||
		r.Kind != contracts.ReceiptRemoved || r.Bytes <= 0 || r.UntouchedDays != 10 || len(r.ArchiveRefs) != 1 || r.UndoneAt != nil {
		t.Errorf("receipt = %+v", r)
	}
	if r.CleanedAt.Before(startedAt.Add(-time.Second)) || r.CleanedAt.After(cleaned.Add(time.Second)) {
		t.Errorf("cleaned_at %v, want between %v and %v (the clock during the run)", r.CleanedAt, startedAt, cleaned)
	}
	wantRef := contracts.FootprintArchivePrefix + cleaned.UTC().Format("2006-01-02") + "/peer-lanes"
	if len(r.ArchiveRefs) == 1 && r.ArchiveRefs[0] != wantRef {
		t.Errorf("archive ref %v, want %s", r.ArchiveRefs, wantRef)
	}
	if !r.UndoableUntil.After(r.CleanedAt.Add(29*24*time.Hour)) || r.UndoableUntil.After(r.CleanedAt.Add(30*24*time.Hour)) {
		t.Errorf("undoable_until %v is not within 29-30 days of %v", r.UndoableUntil, r.CleanedAt)
	}
	// found_in_main_at is the merge commit's time: made just now by real time.
	if r.FoundInMainAt == nil || time.Since(*r.FoundInMainAt) > time.Minute || time.Since(*r.FoundInMainAt) < -time.Minute {
		t.Errorf("found_in_main_at = %v, want about now (the merge)", r.FoundInMainAt)
	}
	if l := got["worktree-agent-lonely"]; l.SessionID != "" || l.Kind != contracts.ReceiptRemoved || len(l.ArchiveRefs) != 1 {
		t.Errorf("branch-only receipt = %+v", l)
	}
	// The tip is archived at the receipt's ref.
	if got := gitIn(t, w.repo, "rev-parse", wantRef); got != tip {
		t.Errorf("archive ref holds %s, want %s", got, tip)
	}
	// An idle owner gets no note.
	if len(w.heldNotes(idle.ID)) != 0 {
		t.Error("a note went to a session that wasn't live")
	}
	if w.updatedEvents() < 1 {
		t.Error("no footprint.updated after a run that did something")
	}
	w.assertAutoRequests()

	// GET /footprint/receipts?since=
	resp, err := http.Get(w.srv.URL + "/footprint/receipts?since=" + url.QueryEscape(w.now().Add(-time.Hour).Format(time.RFC3339))) //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if list := decodeJSON[[]contracts.FootprintReceipt](t, resp); len(list) != 2 {
		t.Errorf("GET receipts = %+v", list)
	}
	resp, _ = http.Get(w.srv.URL + "/footprint/receipts?since=" + url.QueryEscape(w.now().Add(time.Hour).Format(time.RFC3339))) //nolint:gosec,noctx // local httptest server
	if list := decodeJSON[[]contracts.FootprintReceipt](t, resp); list == nil || len(list) != 0 {
		t.Errorf("GET receipts since the future = %#v", list)
	}
	resp, _ = http.Get(w.srv.URL + "/footprint/receipts?since=nope") //nolint:gosec,noctx // local httptest server
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad since = %d", resp.StatusCode)
	}
}

func TestAutoClearsOnlyRebuildables(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	live := w.session("Busy", true)
	folder := w.workAt(filepath.Join(w.home, "session-worktrees", live.ID, "wip"), "wip", false)
	nm := filepath.Join(folder, "node_modules", "pkg")
	if err := os.MkdirAll(nm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nm, "i.js"), []byte(strings.Repeat("x", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(folder, "wip.txt")

	rep := w.run()
	if rep.Cleared != 1 || rep.Removed != 0 || rep.Notes != 0 {
		t.Fatalf("report = %+v, want one folder cleared and no note (silent)", rep)
	}
	if exists(filepath.Join(folder, "node_modules")) {
		t.Error("node_modules wasn't cleared")
	}
	if !exists(tracked) || !w.hasBranch("wip") {
		t.Error("clearing rebuildables touched the folder's work")
	}
	rs := w.receipts()
	if len(rs) != 1 || rs[0].Kind != contracts.ReceiptClearedRebuildables || rs[0].Bytes < 4096 || rs[0].Name != "Build caches" ||
		len(rs[0].ArchiveRefs) != 0 || !rs[0].UndoableUntil.IsZero() || rs[0].UntouchedDays < 9 || rs[0].SessionName != "" {
		t.Fatalf("receipts = %+v", rs)
	}
	if len(w.heldNotes(live.ID)) != 0 {
		t.Error("a T1 clear queued a note")
	}
	// Nothing to undo.
	resp := postJSON(t, w.srv.URL+"/footprint/receipts/undo", map[string]int64{"id": rs[0].ID})
	if resp.StatusCode != http.StatusConflict || decodeJSON[map[string]any](t, resp)["reason"] != "nothing_to_undo" {
		t.Errorf("undo of a cache receipt = %d", resp.StatusCode)
	}
	w.assertAutoRequests()
}

func TestAutoSkipsWhatExecuteRechecks(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)
	ok := w.work(idle, "fine", true)
	dirty := w.work(idle, "dirty", true)
	locked := w.work(idle, "locked", true)
	moved := w.work(idle, "moved", true)
	id := func(b string) string { return w.repo + "#" + b }

	// Each changes after the plan was made and re-checked, just before Execute.
	w.be.hooks[id("dirty")] = func() {
		if err := os.WriteFile(filepath.Join(dirty, "scratch.txt"), []byte("new"), 0o644); err != nil {
			t.Error(err)
		}
	}
	w.be.hooks[id("locked")] = func() { gitIn(t, w.repo, "worktree", "lock", locked) }
	w.be.hooks[id("moved")] = func() { commitIn(t, moved, "more.txt", "after the scan", "more") }

	rep := w.run()
	if rep.Removed != 1 {
		t.Fatalf("report = %+v, want only the untouched one removed", rep)
	}
	if exists(ok) || w.hasBranch("fine") {
		t.Error("the clean one wasn't removed")
	}
	for _, b := range []string{"dirty", "locked", "moved"} {
		if !w.hasBranch(b) {
			t.Errorf("%s was deleted", b)
		}
	}
	if !exists(filepath.Join(dirty, "scratch.txt")) || !exists(locked) || !exists(filepath.Join(moved, "more.txt")) {
		t.Error("a folder lost files")
	}
	joined := strings.Join(rep.Skipped, "\n")
	for _, want := range []string{"uncommitted", "locked", "changed since"} {
		if !strings.Contains(joined, want) {
			t.Errorf("skips %q lack %q", joined, want)
		}
	}
	if rs := w.receipts(); len(rs) != 1 || rs[0].BagKey != "fine" {
		t.Errorf("receipts = %+v, want one, for the removed work only", rs)
	}
	w.assertAutoRequests()
}

func TestAutoIneligibleWorkIsLeftAlone(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)

	dirty := w.work(idle, "dirty", true)
	if err := os.WriteFile(filepath.Join(dirty, "scratch.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	locked := w.work(idle, "locked", true)
	gitIn(t, w.repo, "worktree", "lock", locked)
	// A live session working inside the folder.
	inUse := w.work(idle, "inuse", true)
	user := &contracts.Session{Name: "Working there", Provider: "fake", Dir: inUse}
	if err := w.data.CreateSession(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	// Not in main.
	unlanded := w.work(idle, "unlanded", false)

	rep := w.run()
	if rep.Removed+rep.Cleared != 0 {
		t.Fatalf("report = %+v, want nothing cleaned", rep)
	}
	for _, b := range []string{"dirty", "locked", "inuse", "unlanded"} {
		if !w.hasBranch(b) {
			t.Errorf("%s was removed", b)
		}
	}
	if !exists(dirty) || !exists(locked) || !exists(inUse) || !exists(unlanded) {
		t.Error("an ineligible folder was removed")
	}
	if !exists(filepath.Join(dirty, "scratch.txt")) {
		t.Error("uncommitted file lost")
	}
	if len(w.receipts()) != 0 {
		t.Error("a receipt for work that wasn't cleaned")
	}
	w.assertAutoRequests()
}

func TestAutoRespectsTheAgeGuard(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	w.offset.Store(0) // the clock is the machine's: the work below moved seconds ago
	idle := w.session("Asleep", false)
	folder := w.work(idle, "fresh", true)
	rep := w.run()
	if rep.Candidates != 0 || rep.Removed != 0 || !exists(folder) || !w.hasBranch("fresh") {
		t.Fatalf("report = %+v: work that moved within the last day was cleaned", rep)
	}
	// A day and a bit later it is fair game.
	w.offset.Store(int64(25 * time.Hour))
	if rep := w.run(); rep.Removed != 1 {
		t.Errorf("report = %+v, want it removed once past the age guard", rep)
	}
}

func TestAutoQueuesOneNotePerLiveSession(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	live := w.session("Remote mads access research", true)
	other := w.session("Other live", true)
	w.work(live, "mads-peer-lanes", true)
	w.work(live, "mads-footprint", true)
	w.work(other, "solo", true)

	rep := w.run()
	if rep.Removed != 3 || rep.Notes != 2 {
		t.Fatalf("report = %+v, want 3 removed and 2 notes (one per live session)", rep)
	}
	notes := w.heldNotes(live.ID)
	if len(notes) != 1 {
		t.Fatalf("live session has %d notes, want one for both folders: %+v", len(notes), notes)
	}
	for _, want := range []string{"`mads-peer-lanes` (branch mads-peer-lanes)", "`mads-footprint` (branch mads-footprint)", "in main", "Undo within 30 days from Footprint."} {
		if !strings.Contains(notes[0].Text, want) {
			t.Errorf("note %q lacks %q", notes[0].Text, want)
		}
	}
	if !notes[0].System || notes[0].SourceName != "mads-system-footprint" {
		t.Errorf("note sender = %q (system %v)", notes[0].SourceName, notes[0].System)
	}
	solo := w.heldNotes(other.ID)
	want := "I cleaned up `solo` (branch solo); that work is in main. Undo within 30 days from Footprint."
	if len(solo) != 1 || solo[0].Text != want {
		t.Errorf("single-work note = %+v, want %q", solo, want)
	}
	// Queued, never sent: the sessions were not woken or messaged.
	for _, s := range []*contracts.Session{live, other} {
		got, err := w.data.Session(context.Background(), s.ID)
		if err != nil || got.Activity != contracts.SessionActive {
			t.Errorf("session %s = %+v (%v), want unchanged", s.Name, got.Activity, err)
		}
	}
	evs, err := w.data.Events(context.Background(), 0, "", []string{string(contracts.TurnEnded)})
	if err != nil || len(evs) != 0 {
		t.Errorf("turn events after a cleanup: %d (%v)", len(evs), err)
	}
	w.assertAutoRequests()
}

func TestAutoCapsBagsPerRun(t *testing.T) {
	w := newAutoWorld(t, func(o *api.FootprintOptions) { o.Auto.MaxBags = 2 })
	w.setFlag(true)
	idle := w.session("Asleep", false)
	for _, b := range []string{"a", "b", "c"} {
		w.work(idle, b, true)
	}
	rep := w.run()
	if rep.Removed != 2 || rep.Deferred != 1 || rep.Candidates != 3 {
		t.Fatalf("report = %+v, want 2 removed, 1 deferred", rep)
	}
	rep = w.run()
	if rep.Removed != 1 || rep.Deferred != 0 {
		t.Fatalf("second report = %+v, want the last one", rep)
	}
	if n := len(w.receipts()); n != 3 {
		t.Errorf("%d receipts, want 3", n)
	}
}

func TestAutoFlagSwitchedOffStopsARun(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)
	w.work(idle, "a", true)
	w.work(idle, "b", true)
	// After the first bag the user turns the flag off.
	first := true
	w.be.hooksAll(func() {
		if first {
			first = false
			w.setFlag(false)
		}
	})
	rep := w.run()
	if rep.Removed != 1 {
		t.Fatalf("report = %+v, want the run to stop after the flag went off", rep)
	}
}

func (b *recBackend) hooksAll(fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.anyHook = fn
}

func TestAutoUndo(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)
	folder := w.work(idle, "peer-lanes", true)
	tip := gitIn(t, w.repo, "rev-parse", "peer-lanes")
	w.work(idle, "second", true)
	w.run()
	rs := map[string]contracts.FootprintReceipt{}
	for _, r := range w.receipts() {
		rs[r.BagKey] = r
	}
	if len(rs) != 2 || w.hasBranch("peer-lanes") {
		t.Fatalf("setup: %+v", rs)
	}
	undo := func(id int64) (int, map[string]any) {
		resp := postJSON(t, w.srv.URL+"/footprint/receipts/undo", map[string]int64{"id": id})
		return resp.StatusCode, decodeJSON[map[string]any](t, resp)
	}

	// Undo restores the branch at its tip (the folder is not recreated).
	code, body := undo(rs["peer-lanes"].ID)
	if code != http.StatusOK {
		t.Fatalf("undo = %d %v", code, body)
	}
	if got := gitIn(t, w.repo, "rev-parse", "refs/heads/peer-lanes"); got != tip {
		t.Errorf("restored at %s, want %s", got, tip)
	}
	if exists(folder) {
		t.Error("undo recreated the folder")
	}
	got, err := w.data.FootprintReceipt(context.Background(), rs["peer-lanes"].ID)
	if err != nil || got.UndoneAt == nil {
		t.Fatalf("receipt after undo = %+v %v", got, err)
	}
	if code, body := undo(rs["peer-lanes"].ID); code != http.StatusConflict || body["reason"] != "already_undone" {
		t.Errorf("second undo = %d %v", code, body)
	}

	// A branch of that name exists again: refused, naming which, restoring nothing.
	gitIn(t, w.repo, "branch", "second", "main")
	code, body = undo(rs["second"].ID)
	if code != http.StatusConflict || body["reason"] != "name_taken" || !strings.Contains(body["error"].(string), "second") {
		t.Errorf("undo with the name taken = %d %v", code, body)
	}
	if again, _ := w.data.FootprintReceipt(context.Background(), rs["second"].ID); again.UndoneAt != nil {
		t.Error("a refused undo marked the receipt undone")
	}

	// Past undoable_until: refused.
	gitIn(t, w.repo, "branch", "-D", "second")
	w.offset.Add(int64(31 * 24 * time.Hour))
	if code, body := undo(rs["second"].ID); code != http.StatusConflict || body["reason"] != "expired" {
		t.Errorf("undo after expiry = %d %v", code, body)
	}
	if w.hasBranch("second") {
		t.Error("an expired undo restored the branch")
	}
	if code, _ := undo(99999); code != http.StatusNotFound {
		t.Errorf("undo of an unknown receipt = %d", code)
	}
	if resp := postJSON(t, w.srv.URL+"/footprint/receipts/undo", map[string]int64{}); resp.StatusCode != http.StatusUnprocessableEntity && resp.StatusCode != http.StatusBadRequest {
		t.Errorf("undo without an id = %d", resp.StatusCode)
	}
}

func TestAutoTriggersDebounceAndCoalesce(t *testing.T) {
	w := newAutoWorld(t, func(o *api.FootprintOptions) { o.Auto.Debounce = 200 * time.Millisecond })
	w.setFlag(false) // the first burst only times the scheduler
	// A burst is one run, after the debounce.
	start := time.Now()
	for range 5 {
		w.fp.TriggerAuto("delegate ended")
	}
	select {
	case <-w.ran:
		if d := time.Since(start); d < 150*time.Millisecond {
			t.Errorf("ran after %v, before the debounce", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the burst never ran")
	}
	select {
	case r := <-w.ran:
		t.Fatalf("the burst ran twice: %+v", r)
	case <-time.After(600 * time.Millisecond):
	}

	// A trigger during a run queues exactly one more.
	w.setFlag(true)
	gate := make(chan struct{})
	w.be.mu.Lock()
	w.be.scanGate = gate
	w.be.mu.Unlock()
	w.fp.TriggerAuto("sweep")
	deadline := time.Now().Add(10 * time.Second)
	for w.be.scanCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the run never started its scan")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 4 {
		w.fp.TriggerAuto("merge completed")
	}
	w.be.mu.Lock()
	w.be.scanGate = nil
	w.be.mu.Unlock()
	close(gate)
	for i := range 2 {
		select {
		case <-w.ran:
		case <-time.After(20 * time.Second):
			t.Fatalf("run %d of 2 never finished", i+1)
		}
	}
	select {
	case r := <-w.ran:
		t.Fatalf("a third run: %+v (triggers during a run must coalesce into one)", r)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestAutoFollowsEndingEventsAndSweeps(t *testing.T) {
	w := newAutoWorld(t, func(o *api.FootprintOptions) { o.Auto.SweepDelay = time.Hour })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.fp.RunAuto(ctx)

	appendEv := func(typ contracts.EventType, payload any) {
		raw, _ := json.Marshal(payload)
		if err := w.data.Append(context.Background(), &contracts.Envelope{Type: typ, Payload: raw}); err != nil {
			t.Fatal(err)
		}
	}
	waitRan := func(what string) api.FootprintAutoReport {
		t.Helper()
		select {
		case r := <-w.ran:
			return r
		case <-time.After(10 * time.Second):
			t.Fatalf("no run for %s", what)
			return api.FootprintAutoReport{}
		}
	}
	noRun := func(what string) {
		t.Helper()
		select {
		case r := <-w.ran:
			t.Fatalf("a run for %s: %+v", what, r)
		case <-time.After(400 * time.Millisecond):
		}
	}

	// Wait for the follower to be subscribed: probe until one lands.
	probe := time.After(15 * time.Second)
subscribed:
	for {
		appendEv(contracts.MergeCompleted, map[string]string{})
		select {
		case r := <-w.ran:
			if !strings.Contains(r.Why, "merge completed") {
				t.Fatalf("why = %q", r.Why)
			}
			break subscribed
		case <-probe:
			t.Fatal("merge.completed never triggered a run")
		case <-time.After(150 * time.Millisecond):
		}
	}
	for { // drain the probes' extra runs
		select {
		case <-w.ran:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}

	appendEv(contracts.SessionDelegateChanged, contracts.Delegate{ID: "d1", SessionID: "s", State: contracts.DelegateRunning})
	noRun("a delegate still running")
	appendEv(contracts.SessionDelegateChanged, contracts.Delegate{ID: "d1", SessionID: "s", State: contracts.DelegateCompleted})
	if r := waitRan("a delegate ending"); !strings.Contains(r.Why, "delegate ended") {
		t.Errorf("why = %q", r.Why)
	}
	appendEv(contracts.SessionDeleted, map[string]string{})
	if r := waitRan("session.deleted"); !strings.Contains(r.Why, "session deleted") {
		t.Errorf("why = %q", r.Why)
	}
	noRun("nothing")
}

func TestAutoPeriodicSweep(t *testing.T) {
	w := newAutoWorld(t, func(o *api.FootprintOptions) {
		o.Auto.SweepDelay = 50 * time.Millisecond
		o.Auto.SweepEvery = time.Hour
	})
	w.setFlag(false) // the flag defaults on; this checks the sweep fires, not what it does
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.fp.RunAuto(ctx)
	select {
	case r := <-w.ran:
		if r.Why != "sweep" || r.Enabled {
			t.Errorf("sweep run = %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no sweep")
	}
}

func TestAutoNeverOverlapsAManualCleanup(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)
	w.work(idle, "auto-work", true)
	w.work(idle, "unlanded", false)
	w.scan()

	gate := make(chan struct{})
	w.be.mu.Lock()
	w.be.execGate = gate
	w.be.entered = make(chan struct{}, 8)
	entered := w.be.entered
	w.be.mu.Unlock()

	// A manual cleanup (of work that isn't in main: Execute skips it) is
	// inside Execute, holding the cleanup lock.
	manualDone := make(chan int, 1)
	go func() {
		resp := postJSON(t, w.srv.URL+"/footprint/cleanup", contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: []string{w.repo + "#unlanded"}})
		manualDone <- resp.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the manual cleanup never reached Execute")
	}
	autoDone := make(chan api.FootprintAutoReport, 1)
	go func() { autoDone <- w.run() }()
	select {
	case <-autoDone:
		t.Fatal("the automation ran while a manual cleanup held the lock")
	case <-time.After(700 * time.Millisecond):
	}
	if n := len(w.be.requests()); n != 1 {
		t.Fatalf("%d Execute calls while the manual one is blocked, want 1", n)
	}
	close(gate)
	if code := <-manualDone; code != http.StatusOK {
		t.Errorf("manual cleanup = %d", code)
	}
	select {
	case rep := <-autoDone:
		if rep.Removed != 1 {
			t.Errorf("report = %+v", rep)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the automation never ran after the manual cleanup finished")
	}
	w.be.mu.Lock()
	maxExec := w.be.maxExec
	w.be.mu.Unlock()
	if maxExec != 1 {
		t.Errorf("%d Executes ran at once", maxExec)
	}
	if w.hasBranch("unlanded") == false {
		t.Error("the manual cleanup removed work that isn't in main")
	}
	// The manual request (it is the only one that is not the automation's)
	// carries no override either, but assert on the automation's: the last.
	reqs := w.be.requests()
	last := reqs[len(reqs)-1]
	if last.ConfirmReview || last.DiscardUncommitted || last.Mode != contracts.CleanupRemove {
		t.Errorf("the automation's request = %+v", last)
	}
}

func TestAutoNeverOverlapsARestore(t *testing.T) {
	w := newAutoWorld(t)
	w.setFlag(true)
	idle := w.session("Asleep", false)
	w.work(idle, "gone", true)
	w.run()
	w.work(idle, "next", true)
	w.scan()

	// Hold the cleanup lock through a restore whose Restore blocks.
	gate := make(chan struct{})
	w.be.mu.Lock()
	w.be.restoreGate = gate
	w.be.mu.Unlock()
	ref := ""
	for _, r := range w.receipts() {
		ref = r.ArchiveRefs[0]
	}
	restoreDone := make(chan int, 1)
	go func() {
		resp := postJSON(t, w.srv.URL+"/footprint/archive/restore", map[string]string{"repo": w.repo, "ref": ref})
		restoreDone <- resp.StatusCode
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		w.be.mu.Lock()
		in := w.be.inRestore
		w.be.mu.Unlock()
		if in {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the restore never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := len(w.be.requests())
	autoDone := make(chan api.FootprintAutoReport, 1)
	go func() { autoDone <- w.run() }()
	select {
	case <-autoDone:
		t.Fatal("the automation ran during a restore")
	case <-time.After(700 * time.Millisecond):
	}
	if n := len(w.be.requests()); n != before {
		t.Errorf("an Execute started during the restore")
	}
	close(gate)
	<-restoreDone
	if rep := <-autoDone; rep.Removed != 1 {
		t.Errorf("report = %+v", rep)
	}
}

func TestAutoWithoutDataServiceDoesNothing(t *testing.T) {
	fp := api.NewFootprint(api.FootprintOptions{Backend: api.DefaultFootprintBackend()})
	defer fp.Close()
	rep := fp.RunAutoOnce(context.Background(), "test")
	if rep.Enabled || rep.Removed+rep.Cleared != 0 {
		t.Errorf("report = %+v", rep)
	}
}

// A card's Clean up (a manual cleanup, flag off) leaves a receipt, so it is
// listed in Cleaned up and undone through the same route.
func TestManualCleanupWritesAReceiptUndoneTheSameWay(t *testing.T) {
	w := newAutoWorld(t)
	idle := w.session("Asleep", false)
	folder := w.work(idle, "by-hand", true)
	tip := gitIn(t, w.repo, "rev-parse", "by-hand")
	w.scan()

	resp := postJSON(t, w.srv.URL+"/footprint/cleanup", contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: []string{w.repo + "#by-hand"}})
	res := decodeJSON[contracts.FootprintCleanupResult](t, resp)
	if len(res.Done) != 1 || exists(folder) || w.hasBranch("by-hand") {
		t.Fatalf("cleanup = %+v", res)
	}
	rs := w.receipts()
	if len(rs) != 1 || rs[0].BagKey != "by-hand" || rs[0].Kind != contracts.ReceiptRemoved || rs[0].SessionName != "Asleep" || len(rs[0].ArchiveRefs) != 1 {
		t.Fatalf("receipts = %+v", rs)
	}
	resp = postJSON(t, w.srv.URL+"/footprint/receipts/undo", map[string]int64{"id": rs[0].ID})
	if resp.StatusCode != http.StatusOK || gitIn(t, w.repo, "rev-parse", "refs/heads/by-hand") != tip {
		t.Fatalf("undo = %d", resp.StatusCode)
	}
	if got := w.receipts(); got[0].UndoneAt == nil {
		t.Error("the receipt wasn't marked undone")
	}
}
