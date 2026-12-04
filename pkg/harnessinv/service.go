package harnessinv

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnesspin"
)

// Service is the inventory a server holds. Every Inventory call scans
// afresh, which is cheap: a stat per copy, with version probes only for
// binaries whose fingerprint changed (the Scanner's cache). So a harness
// installed, updated or removed while mads runs shows up on the next
// read, exactly as preflight's per-request lookups always behaved. Scans
// are serialized; safe for concurrent use.
type Service struct {
	scanner  *Scanner
	madsHome string
	// BeforeRescan, when set, runs before an explicit Rescan: the router
	// re-reads the user's shell environment there (pkg/shellenv), so a
	// harness installed into a new PATH directory is found.
	BeforeRescan func(ctx context.Context)
	// OnChange, when set, receives what changed since the last scan: the
	// copy mads runs for a harness was installed, removed, updated or
	// switched. The router appends each as a harness.changed event.
	OnChange func(ctx context.Context, changes []contracts.HarnessChangedPayload)

	mu      sync.Mutex
	tracker *changeTracker

	latest  *LatestChecker
	jobMu   sync.Mutex
	jobs    map[string]*UpdateJob
	cancels map[string]context.CancelFunc
}

// NewService returns a Service whose pins and version cache live under
// madsHome.
func NewService(madsHome string, opts Options) *Service {
	opts.MadsHome = madsHome
	return &Service{
		scanner: NewScanner(opts), madsHome: madsHome, tracker: newChangeTracker(madsHome),
		latest: NewLatestChecker(opts.Latest), jobs: map[string]*UpdateJob{}, cancels: map[string]context.CancelFunc{},
	}
}

// Latest returns the newest released version of each harness mads drives
// whose catalog names a source, from a cache refreshed when older than an
// hour (or now, with force). Opening Settings calls this: the asynchronous
// check decision 7 allows. It never installs anything.
func (s *Service) Latest(ctx context.Context, force bool) map[string]Latest {
	var entries []harnesscatalog.Harness
	for _, e := range s.scanner.opts.Catalog {
		if e.Adapter != "" {
			entries = append(entries, e)
		}
	}
	return s.latest.Check(ctx, entries, force)
}

// StartUpdate runs the update command for the chosen copy of harness id,
// in the background: the explicit action decision 7 requires. It returns
// the job as started. When the command finishes the inventory is
// rescanned, so the change lands as a harness.changed event and sessions
// still on the old version say so.
func (s *Service) StartUpdate(ctx context.Context, id string) (UpdateJob, error) {
	return s.StartUpdateNotify(ctx, id, nil)
}

// StartUpdateNotify is StartUpdate, calling onDone (when set) with the
// finished job, after the rescan, from the job's goroutine. A remote
// update (the Router's hostaction kind) uses it to end its action.
func (s *Service) StartUpdateNotify(ctx context.Context, id string, onDone func(UpdateJob)) (UpdateJob, error) {
	if _, ok := harnesscatalog.ByID(id); !ok {
		return UpdateJob{}, fmt.Errorf("%w: %q", ErrUnknownHarness, id)
	}
	inv := s.Inventory(ctx)
	var h *Harness
	for i := range inv.Harnesses {
		if inv.Harnesses[i].ID == id {
			h = &inv.Harnesses[i]
		}
	}
	if h == nil || h.Update == nil || len(h.Update.Argv) == 0 {
		return UpdateJob{}, ErrNoUpdateCommand
	}
	s.jobMu.Lock()
	if j := s.jobs[id]; j != nil && j.State == UpdateRunning {
		s.jobMu.Unlock()
		return UpdateJob{}, ErrUpdateRunning
	}
	job := &UpdateJob{Harness: id, Argv: h.Update.Argv, State: UpdateRunning, StartedAt: time.Now().UTC(), FromVersion: chosenVersion(*h)}
	runCtx, cancel := context.WithCancel(context.Background())
	s.jobs[id] = job
	s.cancels[id] = cancel
	started := *job
	s.jobMu.Unlock()

	go func() {
		defer cancel()
		out, err := runUpdate(runCtx, job.Argv)
		if runCtx.Err() == context.Canceled {
			err = errors.New("cancelled")
		}
		after := s.Inventory(context.Background())
		s.jobMu.Lock()
		job.Output, job.FinishedAt = out, time.Now().UTC()
		for _, x := range after.Harnesses {
			if x.ID == id {
				job.ToVersion = chosenVersion(x)
			}
		}
		if err != nil {
			job.State, job.Error = UpdateFailed, err.Error()
		} else {
			job.State = UpdateSucceeded
		}
		delete(s.cancels, id)
		done := *job
		s.jobMu.Unlock()
		if onDone != nil {
			onDone(done)
		}
	}()
	return started, nil
}

// CancelUpdate stops harness id's running update (its whole process
// group); the job ends failed, "cancelled". False when none is running.
func (s *Service) CancelUpdate(id string) bool {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	cancel := s.cancels[id]
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// UpdateStatus returns the latest update job for harness id.
func (s *Service) UpdateStatus(id string) (UpdateJob, bool) {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	j := s.jobs[id]
	if j == nil {
		return UpdateJob{}, false
	}
	return *j, true
}

func chosenVersion(h Harness) string {
	for _, c := range h.Copies {
		if c.Chosen {
			return c.Version
		}
	}
	return ""
}

// Inventory scans the device now, and reports what changed since the last
// scan to OnChange.
func (s *Service) Inventory(ctx context.Context) Inventory {
	s.mu.Lock()
	inv := s.scanner.Scan(ctx)
	changes := s.tracker.diff(inv)
	s.mu.Unlock()
	if len(changes) > 0 && s.OnChange != nil {
		s.OnChange(ctx, changes)
	}
	return inv
}

// Rescan runs BeforeRescan (the shell environment), then scans.
func (s *Service) Rescan(ctx context.Context) Inventory {
	if s.BeforeRescan != nil {
		s.BeforeRescan(ctx)
	}
	return s.Inventory(ctx)
}

// ErrUnknownHarness is returned for an id not in the catalog.
var ErrUnknownHarness = errors.New("unknown harness")

// ErrNotPinnable is returned for a path that isn't a usable copy of the
// harness found by the latest scan.
var ErrNotPinnable = errors.New("not a usable copy of this harness")

// SetPin pins harness id to path, which must be a copy the latest scan
// found (by path, an also-at path, or realpath) that isn't a desktop app
// or unusable. The API never accepts an arbitrary binary to run. An empty
// path clears the pin. Either way the inventory is rescanned and returned.
func (s *Service) SetPin(ctx context.Context, id, path string) (Inventory, error) {
	if _, ok := harnesscatalog.ByID(id); !ok {
		return Inventory{}, fmt.Errorf("%w: %q", ErrUnknownHarness, id)
	}
	if path != "" {
		inv := s.Rescan(ctx) // the copy must exist now, not at the last scan
		c, ok := findCopy(inv, id, path)
		if !ok || c.DesktopApp || c.Unusable != "" {
			return inv, fmt.Errorf("%w: %s", ErrNotPinnable, path)
		}
		path = c.Path
	}
	if err := harnesspin.Set(s.madsHome, id, path); err != nil {
		return Inventory{}, err
	}
	return s.Inventory(ctx), nil
}

func findCopy(inv Inventory, id, path string) (Copy, bool) {
	for _, h := range inv.Harnesses {
		if h.ID != id {
			continue
		}
		for _, c := range h.Copies {
			if c.Path == path || c.Realpath == path {
				return c, true
			}
			for _, a := range c.AlsoAt {
				if a == path {
					return c, true
				}
			}
		}
	}
	return Copy{}, false
}
