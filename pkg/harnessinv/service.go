package harnessinv

import (
	"context"
	"errors"
	"fmt"
	"sync"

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
}

// NewService returns a Service whose pins and version cache live under
// madsHome.
func NewService(madsHome string, opts Options) *Service {
	opts.MadsHome = madsHome
	return &Service{scanner: NewScanner(opts), madsHome: madsHome, tracker: newChangeTracker(madsHome)}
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
