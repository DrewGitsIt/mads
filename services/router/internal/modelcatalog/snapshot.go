package modelcatalog

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// SnapshotFile is the snapshot's conventional name under the Router's
// MADS_HOME.
const SnapshotFile = "model-catalog.json"

// snapshotVersion is the file's schema. A file with any other version is
// ignored (and replaced at the next successful discovery), never migrated:
// it is a cache, and the boot warm rebuilds it in seconds.
const snapshotVersion = 1

// snapshot is the file's shape: every provider's last good (ready) entry.
// Models carry their merged DefaultEffort; EffortDefaults is phase 2's raw
// answer, kept so the next run's merge can hold on to what it already knew.
type snapshot struct {
	Version   int                      `json:"version"`
	Providers map[string]snapshotEntry `json:"providers"`
}

type snapshotEntry struct {
	Models                  []provider.Model  `json:"models"`
	FetchedAt               time.Time         `json:"fetched_at"`
	EffortDefaults          map[string]string `json:"effort_defaults,omitempty"`
	EffortDefaultsFetchedAt time.Time         `json:"effort_defaults_fetched_at,omitzero"`
}

// loadSnapshot seeds entries from the snapshot file. A loaded entry answers
// Lookup and Get at once. Its model list (phase 1, cheap) is marked stale, so
// the boot warm re-reads it behind that answer; its effort defaults (phase 2,
// a process per model) keep their saved age and are re-probed only once that
// is past DefaultsTTL — a restart is not a reason to re-ask, and a harness
// that changed while mads was down is caught by Invalidate at the first
// inventory scan. A missing
// file is the first boot; an unreadable, corrupt or other-version one is
// logged and ignored. A provider no longer registered, or no longer
// discovering, is skipped.
func (c *Catalog) loadSnapshot() {
	path := c.opts.SnapshotPath
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		c.opts.Logf("router: model catalog snapshot %s: %v (ignored)", path, err)
		return
	}
	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		c.opts.Logf("router: model catalog snapshot %s: %v (ignored)", path, err)
		return
	}
	if snap.Version != snapshotVersion {
		c.opts.Logf("router: model catalog snapshot %s: version %d, want %d (ignored)", path, snap.Version, snapshotVersion)
		return
	}
	for name, se := range snap.Providers {
		if _, ok := c.discoverer(name); !ok {
			continue
		}
		models := se.Models
		if models == nil {
			models = []provider.Model{}
		}
		c.entries[name] = &entryState{
			Entry:      Entry{Models: models, State: StateReady, FetchedAt: se.FetchedAt},
			stale:      true,
			defaults:   se.EffortDefaults,
			defaultsAt: se.EffortDefaultsFetchedAt,
		}
	}
}

// saveSnapshot writes every ready entry to the snapshot file, atomically
// (temp file + rename, 0600) so a crash mid-write leaves the previous file.
// Best effort: a failure is logged; the cache in memory is unaffected.
func (c *Catalog) saveSnapshot() {
	path := c.opts.SnapshotPath
	if path == "" {
		return
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()

	snap := snapshot{Version: snapshotVersion, Providers: map[string]snapshotEntry{}}
	c.mu.Lock()
	for name, st := range c.entries {
		if st.State != StateReady {
			continue
		}
		snap.Providers[name] = snapshotEntry{
			Models:                  st.Models,
			FetchedAt:               st.FetchedAt,
			EffortDefaults:          st.defaults,
			EffortDefaultsFetchedAt: st.defaultsAt,
		}
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	c.mu.Unlock()
	if err != nil {
		c.opts.Logf("router: model catalog snapshot: %v", err)
		return
	}
	if err := writeAtomic(path, raw); err != nil {
		c.opts.Logf("router: model catalog snapshot %s: %v", path, err)
	}
}

func writeAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() // a no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
