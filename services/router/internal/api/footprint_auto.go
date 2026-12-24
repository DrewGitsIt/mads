package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
)

// Footprint's automation (docs/FOOTPRINT-DESIGN.md, Passive cleanup, P11):
// after work ends, and on a periodic sweep, clear rebuildable folders (T1)
// and remove work already in main (T2: tip archived, folder and branch
// removed), write a receipt for each, and queue a note to a live session
// whose idle folder was cleaned.
//
// It deletes folders and branches, so it is built to refuse:
//
//   - It is behind feature_flags.footprint_auto_cleanup (on by default, off in Settings). The
//     flag is read from the Data Service's config on every run and before
//     every piece of work, so switching it off stops a run in flight. With
//     it off a run only judges the current snapshot and logs what it would
//     do: no scan, no cleanup, no receipt, no note.
//   - It only ever sends pkg/footprint's Execute the t2 and t1 bags of a
//     plan, as mode remove / clear_rebuildables over the bag's own member
//     items. It never sets ConfirmReview or DiscardUncommitted (autoRequest
//     builds the request; run refuses one that has either), so every
//     existing re-check applies: anything dirty, locked, live, too new, with
//     a moved tip, or nested is skipped, never forced.
//   - Before each bag it scans that repo afresh, builds the plan again over
//     the fresh scan and acts only if the bag is still the same tier with
//     exactly the same member tips. A plan that went stale is dropped.
//   - It leaves alone a folder mads didn't make (owner kind "unknown"):
//     "only what mads created or can trace".
//   - It does at most FootprintAutoOptions.MaxBags bags per run, oldest idle
//     first, and holds cleanupMu around each one, so it never overlaps a
//     manual cleanup, restore or Undo.

// Automation timing defaults.
const (
	// footprintAutoDebounce: a trigger waits this long for others to join
	// it (a delegate burst is one run).
	footprintAutoDebounce = 2 * time.Minute
	// footprintAutoSweepDelay is the first periodic sweep after boot.
	footprintAutoSweepDelay = 10 * time.Minute
	footprintAutoSweepEvery = 6 * time.Hour
	// footprintAutoMaxBags caps one run's work.
	footprintAutoMaxBags = 20
	// footprintAutoTimeout bounds one run.
	footprintAutoTimeout = 30 * time.Minute
	// footprintNoteSender is the held-updates sender of Footprint's notes
	// (docs/FOOTPRINT-DESIGN.md, "Notes from cleanup: queued, never sent").
	footprintNoteSender = "mads-system-footprint"
	// footprintAutoRefreshPoll is how often a run waits on its scan.
	footprintAutoRefreshPoll = 20 * time.Millisecond
	// footprintAutoMaxReasons bounds the trigger reasons kept for the log.
	footprintAutoMaxReasons = 20
)

// FootprintEvents is the Data Service's log as the automation follows it.
// *dataclient.Client satisfies it.
type FootprintEvents interface {
	EventsHead(ctx context.Context) (int64, error)
	Stream(ctx context.Context, since int64, sessionID string, types []string) (<-chan contracts.Envelope, error)
}

// FootprintAutoOptions tunes the automation (zero values take the defaults).
type FootprintAutoOptions struct {
	Debounce               time.Duration
	SweepDelay, SweepEvery time.Duration
	// MaxBags caps the bags one run cleans.
	MaxBags int
	// Events is followed for the triggers; nil means the Data Service client.
	Events FootprintEvents
	// Ran is told about every finished run (tests).
	Ran func(FootprintAutoReport)
}

// FootprintAutoReport is what one run did.
type FootprintAutoReport struct {
	// Why lists what triggered it ("delegate ended", "sweep", ...).
	Why string
	// Enabled is the flag as the run read it. Off: nothing below but
	// Candidates is set.
	Enabled bool
	// Candidates is how many t2 and t1 bags the plan holds.
	Candidates int
	// Deferred is how many were left for the next run (the cap).
	Deferred int
	// Removed and Cleared count bags acted on (at least one item done).
	Removed, Cleared int
	// Bytes freed.
	Bytes int64
	// Skipped is one line per bag or item not cleaned, with the reason.
	Skipped []string
	// Notes is how many queued notes went out (one per live session).
	Notes int
	// Receipts is how many receipts were written.
	Receipts int
}

func (r FootprintAutoReport) didSomething() bool { return r.Removed+r.Cleared > 0 }

// autoState is the scheduler: one coalescing run at a time.
type autoState struct {
	opts FootprintAutoOptions

	// runMu makes runs strictly one at a time, whoever starts them.
	runMu sync.Mutex

	mu      sync.Mutex
	timer   *time.Timer // the debounce wait, nil when none
	running bool
	again   bool // a trigger arrived during the run: one more follows
	reasons []string
	closed  bool
}

func (a *autoState) init(o FootprintAutoOptions) {
	if o.Debounce <= 0 {
		o.Debounce = footprintAutoDebounce
	}
	if o.SweepDelay <= 0 {
		o.SweepDelay = footprintAutoSweepDelay
	}
	if o.SweepEvery <= 0 {
		o.SweepEvery = footprintAutoSweepEvery
	}
	if o.MaxBags <= 0 {
		o.MaxBags = footprintAutoMaxBags
	}
	a.opts = o
}

func (a *autoState) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

// TriggerAuto asks for an automation run. Triggers coalesce: the first one
// of a burst starts the debounce wait, the ones that follow join it, and one
// run happens when it ends. A trigger during a run queues exactly one more
// run after it. Never blocks; never runs two at once.
func (f *Footprint) TriggerAuto(reason string) {
	a := &f.auto
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || f.base.Err() != nil {
		return
	}
	if len(a.reasons) < footprintAutoMaxReasons {
		a.reasons = append(a.reasons, reason)
	}
	switch {
	case a.running:
		a.again = true
	case a.timer == nil:
		a.timer = time.AfterFunc(a.opts.Debounce, f.autoFire)
	}
}

// autoFire ends a debounce wait and starts the run loop.
func (f *Footprint) autoFire() {
	a := &f.auto
	a.mu.Lock()
	a.timer = nil
	if a.closed || f.base.Err() != nil {
		a.mu.Unlock()
		return
	}
	if a.running {
		a.again = true
		a.mu.Unlock()
		return
	}
	a.running = true
	why := a.takeReasons()
	f.jobs.Add(1)
	a.mu.Unlock()
	go func() {
		defer f.jobs.Done()
		for {
			f.runAutoScheduled(why)
			a.mu.Lock()
			if !a.again || a.closed || f.base.Err() != nil {
				a.running, a.again = false, false
				a.mu.Unlock()
				return
			}
			a.again = false
			why = a.takeReasons()
			a.mu.Unlock()
		}
	}()
}

// takeReasons returns and clears the pending reasons as one line. Caller
// holds a.mu.
func (a *autoState) takeReasons() string {
	seen := map[string]bool{}
	var uniq []string
	for _, r := range a.reasons {
		if !seen[r] {
			seen[r] = true
			uniq = append(uniq, r)
		}
	}
	a.reasons = nil
	return strings.Join(uniq, ", ")
}

func (f *Footprint) runAutoScheduled(why string) {
	ctx, cancel := context.WithTimeout(f.base, footprintAutoTimeout)
	defer cancel()
	rep := f.RunAutoOnce(ctx, why)
	if fn := f.auto.opts.Ran; fn != nil {
		fn(rep)
	}
}

// RunAuto follows the log for the events that end work (a delegate ending,
// merge.completed, session.deleted) and sweeps periodically (once shortly
// after boot, then every few hours), triggering the automation. It runs
// until ctx ends; run it in its own goroutine. With the flag off every run
// only logs what it would do.
func (f *Footprint) RunAuto(ctx context.Context) {
	go f.sweepAuto(ctx)
	ev := f.auto.opts.Events
	if ev == nil && f.data != nil {
		ev = f.data
	}
	if ev == nil {
		<-ctx.Done()
		return
	}
	f.followAuto(ctx, ev)
}

func (f *Footprint) sweepAuto(ctx context.Context) {
	t := time.NewTimer(f.auto.opts.SweepDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.TriggerAuto("sweep")
		t.Reset(f.auto.opts.SweepEvery)
	}
}

// autoTriggerTypes are the events that can end work.
var autoTriggerTypes = []string{
	string(contracts.SessionDelegateChanged),
	string(contracts.MergeCompleted),
	string(contracts.SessionDeleted),
}

// autoTriggerReason says what an event means for the automation: a reason
// for a run, or "" when it doesn't (a delegate that is still running).
func autoTriggerReason(env contracts.Envelope) string {
	switch env.Type {
	case contracts.MergeCompleted:
		return "merge completed"
	case contracts.SessionDeleted:
		return "session deleted"
	case contracts.SessionDelegateChanged:
		var d contracts.Delegate
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			return ""
		}
		if d.State == contracts.DelegateRunning || d.State == "" {
			return ""
		}
		return "delegate ended"
	}
	return ""
}

// followAuto follows the log from its head (what happened before boot is the
// first sweep's), reconnecting with a backoff.
func (f *Footprint) followAuto(ctx context.Context, ev FootprintEvents) {
	since := int64(-1)
	backoff := 500 * time.Millisecond
	wait := func() bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
		return true
	}
	for ctx.Err() == nil {
		if since < 0 {
			head, err := ev.EventsHead(ctx)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("router: footprint auto: read the log head: %v", err)
				}
				if !wait() {
					return
				}
				continue
			}
			since = head
		}
		ch, err := ev.Stream(ctx, since, "", autoTriggerTypes)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("router: footprint auto: follow the log: %v", err)
			}
			if !wait() {
				return
			}
			continue
		}
		backoff = 500 * time.Millisecond
		for env := range ch {
			since = max(since, env.Seq)
			if why := autoTriggerReason(env); why != "" {
				f.TriggerAuto(why)
			}
		}
		if !wait() {
			return
		}
	}
}

// autoEnabled reads feature_flags.footprint_auto_cleanup from the Data
// Service's config. Anything but a clear "on" (no Data Service, a read
// failure) is off.
func (f *Footprint) autoEnabled(ctx context.Context) bool {
	if f.data == nil {
		return false
	}
	cfg, err := f.data.Config(ctx)
	if err != nil {
		log.Printf("router: footprint auto: read config (treating the flag as off): %v", err)
		return false
	}
	return cfg.FeatureFlags.FootprintAutoCleanup
}

// refreshAndWait runs a no-fetch scan that starts after this call (joining
// the running one's follow-up when a scan is already going) and waits for
// it.
func (f *Footprint) refreshAndWait(ctx context.Context) {
	f.mu.Lock()
	if f.running {
		f.again = true // what is running started from older state
	} else {
		f.running, f.runFetch = true, false
		f.jobs.Add(1)
		go f.runJobs(false)
	}
	f.mu.Unlock()
	t := time.NewTicker(footprintAutoRefreshPoll)
	defer t.Stop()
	for {
		f.mu.Lock()
		running := f.running
		f.mu.Unlock()
		if !running || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// autoCandidates are the plan's t2 and t1 bags in the order a run takes
// them: t2 before t1, oldest idle first (unknown idle time last).
func autoCandidates(plan contracts.FootprintPlan) []contracts.FootprintBag {
	var out []contracts.FootprintBag
	for _, b := range plan.Bags {
		if (b.Tier == contracts.TierT2 && b.Action == contracts.CleanupRemove) ||
			(b.Tier == contracts.TierT1 && b.Action == contracts.CleanupClearRebuildables) {
			out = append(out, b)
		}
	}
	rank := func(b contracts.FootprintBag) int {
		if b.Tier == contracts.TierT2 {
			return 0
		}
		return 1
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		switch {
		case a.UntouchedSince.IsZero() != b.UntouchedSince.IsZero():
			return !a.UntouchedSince.IsZero()
		default:
			return a.UntouchedSince.Before(b.UntouchedSince)
		}
	})
	return out
}

// autoRequest is the only cleanup request the automation ever makes: the
// bag's own members in the bag's own mode, with no review confirmation and
// no discarding of uncommitted files.
func autoRequest(b contracts.FootprintBag) contracts.FootprintCleanupRequest {
	return contracts.FootprintCleanupRequest{Mode: b.Action, Items: append([]string(nil), b.Members...)}
}

func bagLabel(b contracts.FootprintBag) string {
	if b.Tier == contracts.TierT1 {
		return "build caches in " + strings.TrimPrefix(b.Key, "t1:")
	}
	return fmt.Sprintf("%s (%s)", b.Key, filepath.Base(b.Repo))
}

// RunAutoOnce is one automation run (the scheduler's, and tests'). Runs are
// strictly serial.
func (f *Footprint) RunAutoOnce(ctx context.Context, why string) FootprintAutoReport {
	a := &f.auto
	a.runMu.Lock()
	defer a.runMu.Unlock()

	rep := FootprintAutoReport{Why: why}
	rep.Enabled = f.autoEnabled(ctx)
	if rep.Enabled {
		f.refreshAndWait(ctx)
	}
	if ctx.Err() != nil {
		return rep
	}
	plan, _ := f.plan(ctx, f.Snapshot(false))
	cands := autoCandidates(plan)
	rep.Candidates = len(cands)
	if !rep.Enabled {
		f.logWouldClean(why, cands)
		return rep
	}
	if len(cands) > a.opts.MaxBags {
		rep.Deferred = len(cands) - a.opts.MaxBags
		cands = cands[:a.opts.MaxBags]
	}

	var done []autoDone
	for _, cand := range cands {
		if ctx.Err() != nil {
			break
		}
		// The flag is the kill switch: switching it off stops a run in flight.
		if !f.autoEnabled(ctx) {
			rep.Skipped = append(rep.Skipped, "the flag was switched off: stopped")
			break
		}
		d, skips := f.autoBag(ctx, cand)
		for _, s := range skips {
			rep.Skipped = append(rep.Skipped, s)
			log.Printf("router: footprint auto: skipped %s: %s", bagLabel(cand), s)
		}
		if d == nil {
			continue
		}
		done = append(done, *d)
		rep.Bytes += d.receipt.Bytes
		if d.receipt.ID != 0 {
			rep.Receipts++
		}
		if d.bag.Tier == contracts.TierT2 {
			rep.Removed++
		} else {
			rep.Cleared++
		}
	}
	rep.Notes = f.queueNotes(ctx, done)
	if rep.didSomething() {
		f.mu.Lock()
		at := f.snap.ScannedAt
		f.mu.Unlock()
		f.emitUpdated(at)
	}
	log.Printf("router: footprint auto (%s): %d removed, %d cleared, %d skipped, %d deferred, %d notes, %d bytes",
		why, rep.Removed, rep.Cleared, len(rep.Skipped), rep.Deferred, rep.Notes, rep.Bytes)
	return rep
}

// logWouldClean is the flag-off run: what it would do, and nothing else.
func (f *Footprint) logWouldClean(why string, cands []contracts.FootprintBag) {
	if len(cands) == 0 {
		log.Printf("router: footprint auto (%s): flag off; nothing to clean", why)
		return
	}
	log.Printf("router: footprint auto (%s): flag off (feature_flags.footprint_auto_cleanup); would clean %d: ", why, len(cands))
	for i, b := range cands {
		if i == 10 {
			log.Printf("router: footprint auto:   ... and %d more", len(cands)-i)
			break
		}
		log.Printf("router: footprint auto:   would %s %s (%d bytes, %d members)", b.Action, bagLabel(b), b.Bytes, len(b.Members))
	}
}

// autoDone is one cleaned bag, for the notes.
type autoDone struct {
	bag     contracts.FootprintBag // as the fresh plan judged it
	steps   []contracts.FootprintCleanupStep
	receipt contracts.FootprintReceipt
}

// autoBag cleans one candidate bag. It returns what was done (nil when
// nothing) and a line per reason something wasn't.
func (f *Footprint) autoBag(ctx context.Context, cand contracts.FootprintBag) (*autoDone, []string) {
	// Held for the scan, the check, the cleanup and the rescan: a manual
	// cleanup, restore or Undo never interleaves.
	f.cleanupMu.Lock()
	defer f.cleanupMu.Unlock()

	now := f.now()
	fresh := f.freshRepos(ctx, []string{cand.Repo})
	if len(fresh) != 1 || fresh[0].Error != "" {
		return nil, []string{"couldn't scan its repo"}
	}
	vplan, _ := f.plan(ctx, contracts.Footprint{Repos: fresh, ScannedAt: now})
	var bag *contracts.FootprintBag
	for i := range vplan.Bags {
		if b := &vplan.Bags[i]; b.Repo == cand.Repo && b.Key == cand.Key && b.Tier == cand.Tier {
			bag = b
			break
		}
	}
	if bag == nil || bag.Action != cand.Action || !reflect.DeepEqual(bag.Tips, cand.Tips) || !reflect.DeepEqual(bag.Members, cand.Members) {
		return nil, []string{"changed since the scan: no longer eligible"}
	}
	byID := map[string]contracts.FootprintItem{}
	for _, it := range fresh[0].Items {
		byID[it.ID] = it
	}
	for _, id := range bag.Members {
		it, ok := byID[id]
		if !ok {
			return nil, []string{id + " is gone"}
		}
		if it.Folder != nil && it.Owner.Kind == contracts.OwnerUnknown {
			return nil, []string{"its folder isn't one mads made or can trace (" + it.Folder.Path + ")"}
		}
	}

	req := autoRequest(*bag)
	if req.ConfirmReview || req.DiscardUncommitted || len(req.UncommittedFingerprints) > 0 {
		return nil, []string{"internal error: the request asked to override a safety check"}
	}
	res := f.backend.Execute(ctx, fresh, req, footprint.ExecOptions{Now: f.now, LiveFolder: f.liveFolder(ctx), FolderLiveness: true})
	f.rescanQuiet(ctx, []string{cand.Repo})

	var skips []string
	for _, s := range res.Skipped {
		skips = append(skips, s.ID+": "+s.Reason)
	}
	if len(res.Done) == 0 {
		return nil, skips
	}
	d := &autoDone{bag: *bag, steps: res.Done}
	d.receipt = f.autoReceipt(ctx, *bag, fresh[0], res, now)
	return d, skips
}

// autoReceipt writes the receipt for what Execute did. A receipt that can't
// be written is logged with the archive refs, so the work can still be
// restored from Footprint's archive list.
func (f *Footprint) autoReceipt(ctx context.Context, bag contracts.FootprintBag, repo contracts.FootprintRepo, res contracts.FootprintCleanupResult, now time.Time) contracts.FootprintReceipt {
	r := contracts.FootprintReceipt{
		Repo: bag.Repo, BagKey: bag.Key, Name: bag.Name, Bytes: res.Bytes, CleanedAt: now.UTC(),
		ArchiveRefs: []string{},
	}
	if o := bag.Owner; o.Kind == contracts.OwnerSession || o.Kind == contracts.OwnerSubagent || o.Kind == contracts.OwnerTask {
		r.SessionID, r.SessionName = o.SessionID, o.SessionName
	}
	if !bag.UntouchedSince.IsZero() {
		r.UntouchedDays = max(0, int(now.Sub(bag.UntouchedSince)/(24*time.Hour)))
	}
	if bag.Tier == contracts.TierT1 {
		r.Kind = contracts.ReceiptClearedRebuildables
		if r.Name == "" {
			r.Name = "Build caches"
		}
		r.SessionName = "" // "Build caches: folder unused 9 days · cleared Thu" names no session
	} else {
		r.Kind = contracts.ReceiptRemoved
		if r.Name == "" {
			r.Name = bag.Key
		}
		expiry := time.Time{}
		for _, s := range res.Done {
			if s.ArchiveRef == "" {
				continue
			}
			r.ArchiveRefs = append(r.ArchiveRefs, s.ArchiveRef)
			if e, ok := footprint.ArchiveExpiry(s.ArchiveRef); ok && (expiry.IsZero() || e.Before(expiry)) {
				expiry = e
			}
		}
		if expiry.IsZero() {
			expiry = now.Add(contracts.FootprintArchiveRetention)
		}
		r.UndoableUntil = expiry
		// Found in main: when the work's root tip landed. Unknown (nil) for
		// work that landed as a squash or by equal patches.
		if t, ok := footprint.FoundInMainAt(ctx, bag.Repo, repo.Central.Ref, bag.Tips[bag.Key]); ok {
			r.FoundInMainAt = &t
		}
	}
	if f.data == nil {
		return r
	}
	stored, err := f.data.AddFootprintReceipt(ctx, r)
	if err != nil {
		log.Printf("router: footprint auto: cleaned %s but couldn't write its receipt (%v); archived at %v", bagLabel(bag), err, r.ArchiveRefs)
		return r
	}
	return stored
}

// queueNotes queues one note per live session whose idle folders were just
// removed: through the held-updates mailbox, never a message, so a session
// is never woken or made to start a turn (docs/FOOTPRINT-DESIGN.md, "Notes
// from cleanup: queued, never sent"). T1 is silent. Returns how many went
// out.
func (f *Footprint) queueNotes(ctx context.Context, done []autoDone) int {
	if f.data == nil {
		return 0
	}
	var order []string
	bySession := map[string][]contracts.FootprintCleanupStep{}
	for _, d := range done {
		o := d.bag.Owner
		if d.bag.Tier != contracts.TierT2 || o.SessionID == "" || o.Deleted || !o.Active {
			continue
		}
		if _, ok := bySession[o.SessionID]; !ok {
			order = append(order, o.SessionID)
		}
		bySession[o.SessionID] = append(bySession[o.SessionID], d.steps...)
	}
	sent := 0
	for _, id := range order {
		text := cleanupNote(bySession[id])
		if _, err := f.data.QueueSystemNote(ctx, id, footprintNoteSender, text); err != nil {
			log.Printf("router: footprint auto: queue a note for session %s: %v", id, err)
			continue
		}
		sent++
	}
	return sent
}

// cleanupNote is the one-line note for the steps removed from a session's
// idle folders.
func cleanupNote(steps []contracts.FootprintCleanupStep) string {
	label := func(s contracts.FootprintCleanupStep) string {
		if s.Folder != "" {
			return fmt.Sprintf("`%s` (branch %s)", filepath.Base(s.Folder), s.Branch)
		}
		return fmt.Sprintf("branch `%s`", s.Branch)
	}
	if len(steps) == 1 {
		return fmt.Sprintf("I cleaned up %s; that work is in main. Undo within 30 days from Footprint.", label(steps[0]))
	}
	parts := make([]string, len(steps))
	for i, s := range steps {
		parts[i] = label(s)
	}
	return fmt.Sprintf("I cleaned up %d things: %s; that work is in main. Undo within 30 days from Footprint.", len(steps), strings.Join(parts, ", "))
}

// --- receipts and Undo handlers ---

// handleReceipts serves GET /footprint/receipts?since=<RFC 3339>: what was
// cleaned up since then, newest first (every receipt without since).
func (f *Footprint) handleReceipts(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if s := r.URL.Query().Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			var v contracts.ValidationError
			v.Add("since", "must be an RFC 3339 time")
			writeError(w, &v)
			return
		}
		since = t
	}
	if f.data == nil {
		writeJSON(w, http.StatusOK, []contracts.FootprintReceipt{})
		return
	}
	list, err := f.data.FootprintReceipts(r.Context(), since)
	if err != nil {
		writeError(w, err)
		return
	}
	if list == nil {
		list = []contracts.FootprintReceipt{}
	}
	writeJSON(w, http.StatusOK, list)
}

type footprintUndoRequest struct {
	ID int64 `json:"id"`
}

// Undo refusal reasons (footprintUndoRefusal.Reason).
const (
	undoNothing     = "nothing_to_undo"
	undoAlreadyDone = "already_undone"
	undoExpired     = "expired"
	undoNameTaken   = "name_taken"
	undoGone        = "archive_gone"
	undoNoRepo      = "repo_unknown"
)

// footprintUndoRefusal is the body of a 409: why an Undo didn't happen.
type footprintUndoRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
	// Branches names the branches that exist again (name_taken), or whose
	// archived tips are gone (archive_gone).
	Branches []string `json:"branches,omitempty"`
}

type footprintUndoResponse struct {
	Receipt contracts.FootprintReceipt `json:"receipt"`
	// Restored are the branches recreated.
	Restored []string `json:"restored"`
}

// handleUndo serves POST /footprint/receipts/undo {id}: restores every
// archived tip of a removed receipt as its branch and marks the receipt
// undone. Refused (409, with a reason) for a receipt with nothing to undo,
// one already undone, one past its undoable_until, a branch name that exists
// again (nothing is restored; the response names which), or an archive that
// is gone. Serialized with cleanups and restores.
func (f *Footprint) handleUndo(w http.ResponseWriter, r *http.Request) {
	var req footprintUndoRequest
	if !decode(w, r, &req) {
		return
	}
	if req.ID <= 0 {
		var v contracts.ValidationError
		v.Add("id", "required")
		writeError(w, &v)
		return
	}
	if f.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the Data Service isn't available"})
		return
	}
	ctx := context.WithoutCancel(r.Context())
	rec, err := f.data.FootprintReceipt(ctx, req.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	refuse := func(reason, msg string, branches []string) {
		writeJSON(w, http.StatusConflict, footprintUndoRefusal{Error: msg, Reason: reason, Branches: branches})
	}
	switch {
	case rec.Kind != contracts.ReceiptRemoved || len(rec.ArchiveRefs) == 0:
		refuse(undoNothing, "there is nothing to undo: this only cleared build caches", nil)
		return
	case rec.UndoneAt != nil:
		refuse(undoAlreadyDone, "this was already undone", nil)
		return
	case !f.now().Before(rec.UndoableUntil):
		refuse(undoExpired, "it can't be undone any more: the archive expired "+rec.UndoableUntil.Format("Jan 2"), nil)
		return
	case !contains(f.knownRepos(ctx), rec.Repo):
		refuse(undoNoRepo, "its repo isn't in the footprint any more", nil)
		return
	}

	f.cleanupMu.Lock()
	defer f.cleanupMu.Unlock()
	taken, missing := footprint.RestorePreflight(ctx, rec.Repo, rec.ArchiveRefs)
	if len(taken) > 0 {
		refuse(undoNameTaken, "a branch named "+strings.Join(taken, ", ")+" exists again, so nothing was restored", taken)
		return
	}
	if len(missing) > 0 {
		refuse(undoGone, "its archived work is gone, so nothing was restored", missing)
		return
	}
	restored := []string{}
	for _, ref := range rec.ArchiveRefs {
		branch, err := f.backend.Restore(ctx, rec.Repo, ref)
		if err != nil {
			// Something changed between the check and the restore. What was
			// restored stays (each branch is whole); the receipt stays
			// un-undone and a retry reports those names as taken.
			msg := fmt.Sprintf("couldn't restore %s: %v", ref, err)
			if len(restored) > 0 {
				msg += " (already restored: " + strings.Join(restored, ", ") + ")"
			}
			writeJSON(w, http.StatusConflict, footprintUndoRefusal{Error: msg, Reason: undoNameTaken, Branches: restored})
			return
		}
		restored = append(restored, branch)
	}
	f.rescan(ctx, []string{rec.Repo})
	done, err := f.data.MarkFootprintReceiptUndone(ctx, rec.ID)
	if err != nil {
		log.Printf("router: footprint: restored %v but couldn't mark receipt %d undone: %v", restored, rec.ID, err)
		done = rec
	}
	writeJSON(w, http.StatusOK, footprintUndoResponse{Receipt: done, Restored: restored})
}
