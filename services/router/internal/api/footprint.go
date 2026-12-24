package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/pkg/footprintdata"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
	"github.com/drewkidwell/mads/services/session/shadow"
)

// The Footprint surface (docs/FOOTPRINT-DESIGN.md): what agents left on
// this machine, across repos.
//
//	GET  /footprint                 last snapshot (instant)
//	POST /footprint/refresh         {fetch} → 202; fetch + rescan in the background
//	GET  /footprint/plan            → contracts.FootprintPlan (read-only: what passive cleanup would do)
//	GET  /footprint/compare         ?repo&a&b → contracts.FootprintCompare
//	POST /footprint/cleanup/plan    contracts.FootprintCleanupRequest → Plan
//	POST /footprint/cleanup         contracts.FootprintCleanupRequest → Result
//	GET  /footprint/archive         []contracts.FootprintArchived
//	POST /footprint/archive/restore {repo, ref} → {branch}
//
// Every verdict, safety class and git mutation is pkg/footprint's; the
// Router gathers its Inputs from the Data Service (pkg/footprintdata),
// holds the last snapshot (persisted to $MADS_HOME/footprint.json so the
// page opens instantly after a restart), runs refreshes as one coalesced
// background job, and announces every new snapshot as footprint.updated.

// FootprintBackend is what the Router needs from pkg/footprint — a seam so
// handler tests run against a fake. DefaultFootprintBackend is the real one.
type FootprintBackend interface {
	Scan(ctx context.Context, in footprint.Inputs) contracts.Footprint
	ScanRepo(ctx context.Context, repo string, in footprint.Inputs) contracts.FootprintRepo
	ResolveRepos(ctx context.Context, paths []string) []string
	Fetch(ctx context.Context, repo string) error
	Totals(repos []contracts.FootprintRepo) contracts.FootprintTotals
	Plan(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest) contracts.FootprintCleanupPlan
	Execute(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, opts footprint.ExecOptions) contracts.FootprintCleanupResult
	Compare(ctx context.Context, repo, central, a, b string) (contracts.FootprintCompare, error)
	ListArchive(ctx context.Context, repos []string) []contracts.FootprintArchived
	Restore(ctx context.Context, repo, ref string) (string, error)
	SweepArchive(ctx context.Context, repos []string, now time.Time) (int, error)
}

// DefaultFootprintBackend is pkg/footprint, over one long-lived Scanner (its
// verdict and size caches are what make a rescan cheap).
func DefaultFootprintBackend() FootprintBackend {
	return footprintPkg{sc: footprint.NewScanner()}
}

type footprintPkg struct{ sc *footprint.Scanner }

func (b footprintPkg) Scan(ctx context.Context, in footprint.Inputs) contracts.Footprint {
	return b.sc.Scan(ctx, in)
}

func (b footprintPkg) ScanRepo(ctx context.Context, repo string, in footprint.Inputs) contracts.FootprintRepo {
	return b.sc.ScanRepo(ctx, repo, in)
}

func (footprintPkg) ResolveRepos(ctx context.Context, paths []string) []string {
	return footprint.ResolveRepos(ctx, paths)
}

func (footprintPkg) Fetch(ctx context.Context, repo string) error { return footprint.Fetch(ctx, repo) }

func (footprintPkg) Totals(repos []contracts.FootprintRepo) contracts.FootprintTotals {
	return footprint.Totals(repos)
}

func (footprintPkg) Plan(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest) contracts.FootprintCleanupPlan {
	return footprint.Plan(ctx, repos, req)
}

func (footprintPkg) Execute(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, opts footprint.ExecOptions) contracts.FootprintCleanupResult {
	return footprint.Execute(ctx, repos, req, opts)
}

func (footprintPkg) Compare(ctx context.Context, repo, central, a, b string) (contracts.FootprintCompare, error) {
	return footprint.Compare(ctx, repo, central, a, b)
}

func (footprintPkg) ListArchive(ctx context.Context, repos []string) []contracts.FootprintArchived {
	return footprint.ListArchive(ctx, repos)
}

func (footprintPkg) Restore(ctx context.Context, repo, ref string) (string, error) {
	return footprint.Restore(ctx, repo, ref)
}

func (footprintPkg) SweepArchive(ctx context.Context, repos []string, now time.Time) (int, error) {
	return footprint.SweepArchive(ctx, repos, now)
}

// Footprint timing defaults.
const (
	// footprintFetchParallel bounds concurrent `git fetch`es in a refresh;
	// each is bounded by pkg/footprint.Fetch's own timeout.
	footprintFetchParallel = 8
	// footprintJobTimeout bounds one whole refresh (fetch + scan).
	footprintJobTimeout = 10 * time.Minute
	// footprintCheckTimeout bounds one T3 sweep (up to 10 model calls).
	footprintCheckTimeout = 10 * time.Minute
	// footprintSweepDelay is how long after boot the first archive
	// retention sweep runs (out of the way of the boot's own work).
	footprintSweepDelay = 2 * time.Minute
	footprintSweepEvery = 24 * time.Hour
	// footprintFile is the persisted snapshot, under MadsHome.
	footprintFile = "footprint.json"
)

// FootprintOptions configures NewFootprint.
type FootprintOptions struct {
	Data *dataclient.Client
	// Sup reports pipeline runs (a running pipeline's folders are live).
	// Nil: none are.
	Sup *supervisor.Supervisor
	// MadsHome is $MADS_HOME: session/task worktree layout for ownership,
	// and where footprint.json persists. Empty disables persistence.
	MadsHome string
	// Providers answers "can this session still resume?" for the plan's Ask
	// the session (provider.Registry.CanResume). Nil: every conversation
	// counts as available.
	Providers *provider.Registry
	// Backend defaults to DefaultFootprintBackend().
	Backend FootprintBackend
	// Checker is the T3 job (P8), run in the background after every
	// completed refresh. Nil: cards keep needing their check.
	Checker FootprintChecker
	// AskClassifier is the plain-text fallback of Ask the session (P10): it
	// reads the asked session's reply turn. Nil: such a reply is unclear.
	AskClassifier FootprintAskClassifier
	// AskPoll paces the sweep of waiting asks (zero: 5 s).
	AskPoll time.Duration
	// SweepDelay / SweepEvery pace RunRetention (zero: 2 min / 24 h).
	SweepDelay, SweepEvery time.Duration
	// Now is the clock (tests pin it); nil means time.Now.
	Now func() time.Time

	// Automation (footprint_auto.go). All optional; zero values take the
	// defaults.
	Auto FootprintAutoOptions
}

// FootprintChecker is the T3 job as the service sees it (job.FootprintChecker
// satisfies it): one sweep over the plan, which names work and answers
// "is it already in main?" cards into the Data Service's cache.
type FootprintChecker interface {
	Run(ctx context.Context, plan contracts.FootprintPlan, snap contracts.Footprint) (job.FootprintCheckResult, error)
}

// Footprint holds the Router's Footprint snapshot and runs its refreshes.
// Safe for concurrent use. Build it with NewFootprint; Close it at shutdown.
type Footprint struct {
	data                   *dataclient.Client
	sup                    *supervisor.Supervisor
	madsHome               string
	resume                 footprintdata.ResumeFunc
	backend                FootprintBackend
	checker                FootprintChecker
	classifier             FootprintAskClassifier
	now                    func() time.Time
	sweepDelay, sweepEvery time.Duration
	auto                   autoState

	base   context.Context
	cancel context.CancelFunc
	jobs   sync.WaitGroup

	// cleanupMu serializes cleanups and restores: each rescans what it
	// touched and swaps it into the snapshot.
	cleanupMu sync.Mutex

	mu   sync.Mutex
	snap contracts.Footprint // Scanning is derived from running, never stored
	have bool                // a snapshot exists (scanned or loaded)
	// Refresh coalescing: running is the one job; runFetch whether it
	// fetches; again asks it to run once more when it ends (againFetch:
	// with a fetch). See refresh.
	running, runFetch, again, againFetch bool
	// sender wakes sessions for Ask the session (BindAskSender).
	sender FootprintAskSender
	// askRunning: the ask sweep loop is live; askAgain: a kick arrived while it was deciding to stop.
	askRunning, askAgain bool
	askPoll              time.Duration
	// askSweep admits one SweepAsks at a time.
	askSweep sync.Mutex
	// T3 sweeps: checking is the one sweep in flight; checkAgain asks for
	// one more when it ends (a refresh finished meanwhile).
	checking, checkAgain bool
}

// NewFootprint builds the service and loads the persisted snapshot, if any.
// It starts nothing: refreshes start on demand, RunRetention when called.
func NewFootprint(opts FootprintOptions) *Footprint {
	f := &Footprint{
		data: opts.Data, sup: opts.Sup, madsHome: opts.MadsHome, backend: opts.Backend, checker: opts.Checker, classifier: opts.AskClassifier, now: opts.Now,
		sweepDelay: opts.SweepDelay, sweepEvery: opts.SweepEvery,
	}
	if f.backend == nil {
		f.backend = DefaultFootprintBackend()
	}
	if opts.Providers != nil {
		f.resume = func(ctx context.Context, name, ref string) (footprint.ResumeState, error) {
			st, err := opts.Providers.CanResume(ctx, name, ref)
			if err != nil {
				return footprint.ResumeState{}, err
			}
			return footprint.ResumeState{Status: st.Status, ExpiresAt: st.ExpiresAt}, nil
		}
	}
	if f.now == nil {
		f.now = time.Now
	}
	if f.sweepDelay <= 0 {
		f.sweepDelay = footprintSweepDelay
	}
	if f.sweepEvery <= 0 {
		f.sweepEvery = footprintSweepEvery
	}
	f.base, f.cancel = context.WithCancel(context.Background())
	f.auto.init(opts.Auto)
	f.load()
	f.askPoll = opts.AskPoll
	if f.askPoll <= 0 {
		f.askPoll = footprintAskPoll
	}
	if f.data != nil {
		f.kickAsks() // one pass at boot: resumes asks a previous Router left waiting
	}
	return f
}

// footprintCloseWait bounds how long Close waits for a cancelled refresh.
const footprintCloseWait = 5 * time.Second

// Close cancels any running refresh and waits (briefly) for it to stop, so
// shutdown is never held up by a slow git.
func (f *Footprint) Close() {
	f.cancel()
	f.auto.stop()
	done := make(chan struct{})
	go func() { f.jobs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(footprintCloseWait):
	}
}

func (f *Footprint) snapshotPath() string {
	if f.madsHome == "" {
		return ""
	}
	return filepath.Join(f.madsHome, footprintFile)
}

// load reads the persisted snapshot. A missing or unreadable file is a
// never-scanned Router (the first GET scans).
func (f *Footprint) load() {
	path := f.snapshotPath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("router: footprint: read %s: %v", path, err)
		}
		return
	}
	var snap contracts.Footprint
	if err := json.Unmarshal(raw, &snap); err != nil {
		log.Printf("router: footprint: parse %s: %v (ignored)", path, err)
		return
	}
	snap.Scanning = false
	f.snap, f.have = snap, true
}

// persistLocked writes the snapshot atomically (temp file + rename). Called
// with f.mu held, so writes land in snapshot order. Best effort.
func (f *Footprint) persistLocked() {
	path := f.snapshotPath()
	if path == "" {
		return
	}
	snap := f.snap
	snap.Scanning = false
	raw, err := json.Marshal(snap)
	if err != nil {
		log.Printf("router: footprint: encode snapshot: %v", err)
		return
	}
	if err := writeFileAtomic(path, raw); err != nil {
		log.Printf("router: footprint: persist: %v", err)
	}
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return errors.Join(werr, cerr)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Snapshot returns the current snapshot with Scanning set. With kick, a
// Router that has never had one starts a scan (no fetch) first.
func (f *Footprint) Snapshot(kick bool) contracts.Footprint {
	if kick {
		f.mu.Lock()
		never := !f.have && !f.running
		f.mu.Unlock()
		if never {
			f.Refresh(false)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := f.snap
	snap.Scanning = f.running
	if snap.Repos == nil {
		snap.Repos = []contracts.FootprintRepo{}
	}
	return snap
}

// Refresh starts a background refresh (fetch when asked, then a full scan)
// and returns at once. Concurrent calls coalesce into the running job; the
// one exception is a fetch asked for while a no-fetch job runs, which
// queues exactly one more run, with a fetch, after it. A footprint.updated
// event follows each finished run.
func (f *Footprint) Refresh(fetch bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running {
		if fetch && !f.runFetch {
			f.again, f.againFetch = true, true
		}
		return
	}
	f.running, f.runFetch = true, fetch
	f.jobs.Add(1)
	go f.runJobs(fetch)
}

func (f *Footprint) runJobs(fetch bool) {
	defer f.jobs.Done()
	for {
		f.runOnce(fetch)
		f.mu.Lock()
		if !f.again || f.base.Err() != nil {
			f.running, f.runFetch, f.again, f.againFetch = false, false, false, false
			f.mu.Unlock()
			return
		}
		fetch = f.againFetch
		f.runFetch, f.again, f.againFetch = fetch, false, false
		f.mu.Unlock()
	}
}

// runOnce is one refresh: gather inputs, fetch (optionally), scan, swap the
// snapshot in, persist, announce.
func (f *Footprint) runOnce(fetch bool) {
	ctx, cancel := context.WithTimeout(f.base, footprintJobTimeout)
	defer cancel()
	in, notes := f.inputs(ctx)
	var fetchErrs map[string]error
	if fetch {
		fetchErrs = f.fetchAll(ctx, f.backend.ResolveRepos(ctx, in.Repos))
	}
	snap := f.backend.Scan(ctx, in)
	if ctx.Err() != nil && f.base.Err() != nil {
		return // shutting down: keep the last snapshot rather than a cut-off one
	}
	if snap.ScannedAt.IsZero() {
		snap.ScannedAt = f.now()
	}
	f.mu.Lock()
	prev := fetchErrorsOf(f.snap.Repos)
	f.mu.Unlock()
	for i := range snap.Repos {
		r := &snap.Repos[i]
		if fetch {
			if err := fetchErrs[r.Path]; err != nil {
				r.Central.FetchError = err.Error()
				notes = append(notes, fmt.Sprintf("fetch failed for %s: %v", repoName(*r), err))
			}
		} else if r.Central.FetchError == "" {
			r.Central.FetchError = prev[r.Path] // no fetch this time: the last one's outcome stands
		}
	}
	snap.Notes = append(snap.Notes, notes...)
	f.mu.Lock()
	f.snap, f.have = snap, true
	f.persistLocked()
	f.mu.Unlock()
	f.emitUpdated(snap.ScannedAt)
	f.kickChecks()
}

// kickChecks starts a T3 sweep in the background after a completed refresh.
// It never blocks the refresh and never runs two at once: a request made
// while one is in flight is coalesced into exactly one more sweep after it.
func (f *Footprint) kickChecks() {
	if f.checker == nil {
		return
	}
	f.mu.Lock()
	if f.checking {
		f.checkAgain = true
		f.mu.Unlock()
		return
	}
	f.checking = true
	f.mu.Unlock()
	f.jobs.Add(1)
	go func() {
		defer f.jobs.Done()
		for {
			f.sweepChecks()
			f.mu.Lock()
			if !f.checkAgain || f.base.Err() != nil {
				f.checking, f.checkAgain = false, false
				f.mu.Unlock()
				return
			}
			f.checkAgain = false
			f.mu.Unlock()
		}
	}()
}

// sweepChecks is one T3 sweep over the current snapshot's plan. New results
// announce themselves as footprint.updated so open pages re-read the plan.
func (f *Footprint) sweepChecks() {
	ctx, cancel := context.WithTimeout(f.base, footprintCheckTimeout)
	defer cancel()
	snap := f.Snapshot(false)
	plan, _ := f.plan(ctx, snap)
	res, err := f.checker.Run(ctx, plan, snap)
	if err != nil && f.base.Err() == nil {
		log.Printf("router: footprint: T3 check: %v", err)
	}
	if res.Checked > 0 {
		f.emitUpdated(snap.ScannedAt)
	}
}

func repoName(r contracts.FootprintRepo) string {
	if r.Name != "" {
		return r.Name
	}
	return filepath.Base(r.Path)
}

func fetchErrorsOf(repos []contracts.FootprintRepo) map[string]string {
	out := map[string]string{}
	for _, r := range repos {
		if r.Central.FetchError != "" {
			out[r.Path] = r.Central.FetchError
		}
	}
	return out
}

// fetchAll fetches repos in parallel (bounded); the map holds failures.
func (f *Footprint) fetchAll(ctx context.Context, repos []string) map[string]error {
	var (
		mu   sync.Mutex
		errs = map[string]error{}
		wg   sync.WaitGroup
		sem  = make(chan struct{}, footprintFetchParallel)
	)
	for _, repo := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := f.backend.Fetch(ctx, repo); err != nil {
				mu.Lock()
				errs[repo] = err
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errs
}

// inputs gathers the scan's Inputs from the Data Service. A session with a
// running pipeline counts as active: its folders are in use.
func (f *Footprint) inputs(ctx context.Context) (footprint.Inputs, []string) {
	if f.data == nil {
		return footprint.Inputs{MadsHome: f.madsHome, Now: f.now}, nil
	}
	in, notes := footprintdata.Gather(ctx, f.data, f.madsHome)
	in.Now = f.now
	if f.sup != nil {
		for i := range in.Sessions {
			if !in.Sessions[i].Active && f.sup.HasPipeline(in.Sessions[i].ID) {
				in.Sessions[i].Active = true
			}
		}
	}
	return in, notes
}

// liveFolder is cleanup's ExecOptions.LiveFolder, from a fresh session
// listing: a folder is live when an active session's dir, cwd or
// worktree_dir is in it, or — folderKeepers' pipeline rule — a session with
// a running pipeline has it as its worktree, or it is one of that run's
// task worktrees (<MadsHome>/worktrees/<session>/…). A failed listing makes
// every folder live: a Data Service blip never costs anyone a folder.
func (f *Footprint) liveFolder(ctx context.Context) func(string) bool {
	if f.data == nil {
		return func(string) bool { return false }
	}
	sessions, err := f.data.Sessions(ctx, "")
	if err != nil {
		log.Printf("router: footprint: list sessions for liveness: %v (treating every folder as live)", err)
		return func(string) bool { return true }
	}
	var inside, under []string // folder contains one of inside; folder is under one of under
	for _, s := range sessions {
		pipeline := f.sup != nil && f.sup.HasPipeline(s.ID)
		if s.Activity == contracts.SessionActive || pipeline {
			for _, d := range []string{s.Dir, s.Cwd, s.WorktreeDir} {
				if d != "" {
					inside = append(inside, shadow.RealPath(d))
				}
			}
		}
		if pipeline && f.madsHome != "" {
			under = append(under, shadow.RealPath(filepath.Join(f.madsHome, "worktrees", s.ID)))
		}
	}
	return func(folder string) bool {
		if folder == "" {
			return false
		}
		folder = shadow.RealPath(folder)
		for _, p := range inside {
			if within(folder, p) {
				return true
			}
		}
		for _, root := range under {
			if within(root, folder) {
				return true
			}
		}
		return false
	}
}

// emitUpdated appends footprint.updated to the Data Service's event log —
// the UI's /events stream. Best effort.
func (f *Footprint) emitUpdated(at time.Time) {
	if f.data == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.data.Append(ctx, &contracts.Envelope{
		Type:    contracts.FootprintUpdated,
		Payload: mustJSON(contracts.FootprintUpdatedPayload{ScannedAt: at}),
	}); err != nil {
		log.Printf("router: footprint: append %s: %v", contracts.FootprintUpdated, err)
	}
}

// knownRepos is the repos the endpoints may touch: the snapshot's, else
// (never scanned) the resolved Inputs.
func (f *Footprint) knownRepos(ctx context.Context) []string {
	f.mu.Lock()
	have, repos := f.have, f.snap.Repos
	f.mu.Unlock()
	if have {
		out := make([]string, 0, len(repos))
		for _, r := range repos {
			out = append(out, r.Path)
		}
		return out
	}
	in, _ := f.inputs(ctx)
	return f.backend.ResolveRepos(ctx, in.Repos)
}

func (f *Footprint) snapshotRepo(path string) (contracts.FootprintRepo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.snap.Repos {
		if r.Path == path {
			return r, true
		}
	}
	return contracts.FootprintRepo{}, false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// rescan scans repos afresh (with fresh Inputs), swaps them into the
// snapshot, recomputes Totals, persists and announces. A refresh running
// meanwhile started from older state, so it is asked to run again.
func (f *Footprint) rescan(ctx context.Context, repos []string) {
	f.emitUpdated(f.rescanQuiet(ctx, repos))
}

// rescanQuiet is rescan without the announcement; it returns the snapshot's
// new scan time for the caller to announce (the automation announces once
// per run, not once per piece of work).
func (f *Footprint) rescanQuiet(ctx context.Context, repos []string) time.Time {
	in, _ := f.inputs(ctx)
	fresh := map[string]contracts.FootprintRepo{}
	for _, repo := range repos {
		fresh[repo] = f.backend.ScanRepo(ctx, repo, in)
	}
	f.mu.Lock()
	next := make([]contracts.FootprintRepo, len(f.snap.Repos))
	for i, r := range f.snap.Repos {
		next[i] = r
		if nr, ok := fresh[r.Path]; ok {
			if nr.Central.FetchError == "" {
				nr.Central.FetchError = r.Central.FetchError
			}
			next[i] = nr
		}
	}
	f.snap.Repos = next
	f.snap.Totals = f.backend.Totals(next)
	f.snap.ScannedAt = f.now()
	at := f.snap.ScannedAt
	if f.running {
		f.again = true
	}
	f.persistLocked()
	f.mu.Unlock()
	return at
}

// RunRetention sweeps archived branch tips past retention
// (pkg/footprint.SweepArchive) after a boot delay and then daily, until
// ctx ends. Run it in its own goroutine.
func (f *Footprint) RunRetention(ctx context.Context) {
	t := time.NewTimer(f.sweepDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.sweep(ctx)
		t.Reset(f.sweepEvery)
	}
}

func (f *Footprint) sweep(ctx context.Context) {
	repos := f.knownRepos(ctx)
	n, err := f.backend.SweepArchive(ctx, repos, f.now())
	switch {
	case err != nil:
		log.Printf("router: footprint: archive sweep over %d repos: %d removed, %v", len(repos), n, err)
	case n > 0:
		log.Printf("router: footprint: archive sweep removed %d expired tips across %d repos", n, len(repos))
	}
}

// --- handlers ---

func (f *Footprint) handleGet(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, f.Snapshot(true))
}

// handlePlan serves GET /footprint/plan: the last snapshot judged by
// footprint.BuildPlan against fresh session liveness, Keeps and resume
// states. Read-only; nothing it describes has been done.
func (f *Footprint) handlePlan(w http.ResponseWriter, r *http.Request) {
	plan, snap := f.plan(r.Context(), f.Snapshot(true))
	if snap.Scanning && snap.ScannedAt.IsZero() {
		plan.Notes = append(plan.Notes, "still scanning for the first time: ask again shortly")
	}
	writeJSON(w, http.StatusOK, plan)
}

// plan judges snap against fresh session liveness, Keeps, resume states and
// the T3 job's cached checks.
func (f *Footprint) plan(ctx context.Context, snap contracts.Footprint) (contracts.FootprintPlan, contracts.Footprint) {
	in, notes := f.inputs(ctx)
	footprintdata.ResumeStates(ctx, snap, &in, f.resume)
	plan := footprint.BuildPlan(ctx, snap, in)
	plan.Notes = append(plan.Notes, notes...)
	f.applyAsks(ctx, &plan, snap)
	return plan, snap
}

type footprintRefreshRequest struct {
	Fetch bool `json:"fetch"`
}

func (f *Footprint) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req footprintRefreshRequest
	// An empty body is {fetch: false}.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	f.Refresh(req.Fetch)
	writeJSON(w, http.StatusAccepted, map[string]bool{"scanning": true})
}

func (f *Footprint) handleCompare(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repoPath, a, b := q.Get("repo"), q.Get("a"), q.Get("b")
	var v contracts.ValidationError
	for field, val := range map[string]string{"repo": repoPath, "a": a, "b": b} {
		if val == "" {
			v.Add(field, "required")
		}
	}
	if !v.Empty() {
		writeError(w, &v)
		return
	}
	repo, ok := f.snapshotRepo(repoPath)
	if !ok {
		v.Add("repo", "not a repo in the footprint")
		writeError(w, &v)
		return
	}
	branches := map[string]bool{}
	for _, it := range repo.Items {
		branches[it.Branch] = true
	}
	for field, br := range map[string]string{"a": a, "b": b} {
		if !branches[br] {
			v.Add(field, fmt.Sprintf("no branch %q in %s", br, repoName(repo)))
		}
	}
	if !v.Empty() {
		writeError(w, &v)
		return
	}
	cmp, err := f.backend.Compare(r.Context(), repo.Path, repo.Central.Ref, a, b)
	if err != nil {
		writeFootprintErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cmp)
}

func writeFootprintErr(w http.ResponseWriter, err error) {
	if errors.Is(err, footprint.ErrNotImplemented) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
		return
	}
	writeError(w, err)
}

// cleanupRepos validates req and maps its items onto the snapshot's repos
// (an ID is "<repo path>#<branch>"; the longest matching repo path wins, so
// a '#' in either half is fine). Every item must belong to a known repo.
func (f *Footprint) cleanupRepos(req contracts.FootprintCleanupRequest) ([]string, *contracts.ValidationError) {
	var v contracts.ValidationError
	switch req.Mode {
	case contracts.CleanupRemove, contracts.CleanupClearArtifacts, contracts.CleanupClearRebuildables:
	default:
		v.Add("mode", fmt.Sprintf("must be %s, %s or %s", contracts.CleanupRemove, contracts.CleanupClearArtifacts, contracts.CleanupClearRebuildables))
	}
	if len(req.Items) == 0 {
		v.Add("items", "required")
	}
	f.mu.Lock()
	known := make([]string, 0, len(f.snap.Repos))
	for _, r := range f.snap.Repos {
		known = append(known, r.Path)
	}
	f.mu.Unlock()
	var repos []string
	for _, id := range req.Items {
		best := ""
		for _, p := range known {
			if strings.HasPrefix(id, p+"#") && len(id) > len(p)+1 && len(p) > len(best) {
				best = p
			}
		}
		if best == "" {
			v.Add("items", fmt.Sprintf("%q is not an item of a repo in the footprint", id))
			continue
		}
		if !contains(repos, best) {
			repos = append(repos, best)
		}
	}
	if !v.Empty() {
		return nil, &v
	}
	return repos, nil
}

// freshRepos scans the affected repos now, so plan and execute judge
// current state, not the snapshot's.
func (f *Footprint) freshRepos(ctx context.Context, repos []string) []contracts.FootprintRepo {
	in, _ := f.inputs(ctx)
	out := make([]contracts.FootprintRepo, 0, len(repos))
	for _, repo := range repos {
		out = append(out, f.backend.ScanRepo(ctx, repo, in))
	}
	return out
}

func (f *Footprint) handleCleanupPlan(w http.ResponseWriter, r *http.Request) {
	var req contracts.FootprintCleanupRequest
	if !decode(w, r, &req) {
		return
	}
	repos, verr := f.cleanupRepos(req)
	if verr != nil {
		writeError(w, verr)
		return
	}
	plan := f.backend.Plan(r.Context(), f.freshRepos(r.Context(), repos), req)
	if plan.Actions == nil {
		plan.Actions = []contracts.FootprintCleanupStep{}
	}
	if plan.Skipped == nil {
		plan.Skipped = []contracts.FootprintSkip{}
	}
	writeJSON(w, http.StatusOK, plan)
}

func (f *Footprint) handleCleanup(w http.ResponseWriter, r *http.Request) {
	var req contracts.FootprintCleanupRequest
	if !decode(w, r, &req) {
		return
	}
	repos, verr := f.cleanupRepos(req)
	if verr != nil {
		writeError(w, verr)
		return
	}
	// The cleanup runs to completion even if the client goes away: a
	// half-applied cleanup the snapshot never hears about is worse.
	ctx := context.WithoutCancel(r.Context())
	f.cleanupMu.Lock()
	fresh := f.freshRepos(ctx, repos)
	// The work the request names, as the plan knows it, so a card's Clean up
	// leaves a receipt like the automation's (listed in Cleaned up, undone the
	// same way). Removals of anything the plan doesn't list leave none.
	var works []contracts.FootprintBag
	if req.Mode == contracts.CleanupRemove && f.data != nil {
		works = f.requestedWork(ctx, req)
	}
	res := f.backend.Execute(ctx, fresh, req, footprint.ExecOptions{Now: f.now, LiveFolder: f.liveFolder(ctx)})
	f.rescan(ctx, repos)
	f.manualReceipts(ctx, works, fresh, res)
	f.cleanupMu.Unlock()
	if res.Done == nil {
		res.Done = []contracts.FootprintCleanupStep{}
	}
	if res.Skipped == nil {
		res.Skipped = []contracts.FootprintSkip{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (f *Footprint) handleArchive(w http.ResponseWriter, r *http.Request) {
	list := f.backend.ListArchive(r.Context(), f.knownRepos(r.Context()))
	if list == nil {
		list = []contracts.FootprintArchived{}
	}
	writeJSON(w, http.StatusOK, list)
}

type footprintRestoreRequest struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
}

type footprintRestoreResponse struct {
	Branch string `json:"branch"`
}

func (f *Footprint) handleRestore(w http.ResponseWriter, r *http.Request) {
	var req footprintRestoreRequest
	if !decode(w, r, &req) {
		return
	}
	var v contracts.ValidationError
	if req.Repo == "" {
		v.Add("repo", "required")
	} else if !contains(f.knownRepos(r.Context()), req.Repo) {
		v.Add("repo", "not a repo in the footprint")
	}
	if !strings.HasPrefix(req.Ref, contracts.FootprintArchivePrefix) || len(req.Ref) == len(contracts.FootprintArchivePrefix) {
		v.Add("ref", "must be an archive ref ("+contracts.FootprintArchivePrefix+"…)")
	}
	if !v.Empty() {
		writeError(w, &v)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	f.cleanupMu.Lock()
	defer f.cleanupMu.Unlock()
	branch, err := f.backend.Restore(ctx, req.Repo, req.Ref)
	if err != nil {
		if errors.Is(err, footprint.ErrNotImplemented) {
			writeFootprintErr(w, err)
			return
		}
		// Restore refuses a branch name that exists, or a ref that doesn't:
		// both are the request against current state, not a server fault.
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if _, ok := f.snapshotRepo(req.Repo); ok {
		f.rescan(ctx, []string{req.Repo})
	}
	writeJSON(w, http.StatusOK, footprintRestoreResponse{Branch: branch})
}

// requestedWork is the plan's work bags (not t1 folder entries) whose members
// the request names in full.
func (f *Footprint) requestedWork(ctx context.Context, req contracts.FootprintCleanupRequest) []contracts.FootprintBag {
	asked := map[string]bool{}
	for _, id := range req.Items {
		asked[id] = true
	}
	plan, _ := f.plan(ctx, f.Snapshot(false))
	var out []contracts.FootprintBag
	for _, b := range plan.Bags {
		if b.Tier == contracts.TierT1 || len(b.Members) == 0 {
			continue
		}
		all := true
		for _, m := range b.Members {
			all = all && asked[m]
		}
		if all {
			out = append(out, b)
		}
	}
	return out
}

// manualReceipts writes a receipt for each requested work that a manual
// cleanup removed at least one member of (the done steps carry their archive
// refs).
func (f *Footprint) manualReceipts(ctx context.Context, works []contracts.FootprintBag, fresh []contracts.FootprintRepo, res contracts.FootprintCleanupResult) {
	for _, bag := range works {
		member := map[string]bool{}
		for _, m := range bag.Members {
			member[m] = true
		}
		sub := contracts.FootprintCleanupResult{}
		for _, d := range res.Done {
			if member[d.ID] && d.ArchiveRef != "" {
				sub.Done = append(sub.Done, d)
				sub.Bytes += d.Bytes
			}
		}
		if len(sub.Done) == 0 {
			continue
		}
		var repo contracts.FootprintRepo
		for _, r := range fresh {
			if r.Path == bag.Repo {
				repo = r
			}
		}
		f.autoReceipt(ctx, bag, repo, sub, f.now())
	}
}
