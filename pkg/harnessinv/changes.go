package harnessinv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// StateFile is where the last-seen chosen copy of each harness is kept,
// under $MADS_HOME, so a change made while mads wasn't running (a
// self-update overnight) is still reported at the next scan.
const StateFile = "harness-state.json"

type seenCopy struct {
	Path     string `json:"path"`
	Realpath string `json:"realpath"`
	Version  string `json:"version,omitempty"`
	Channel  string `json:"channel,omitempty"`
}

// changeTracker diffs each scan's chosen copies against the last seen.
// Only harnesses mads drives are tracked: they're the ones whose change
// affects a session.
type changeTracker struct {
	path string // "" keeps state in memory only
	mu   sync.Mutex
	seen map[string]seenCopy
	// baseline is true until state exists: the first scan ever only
	// records, so existing installs aren't announced as "installed".
	baseline bool
}

func newChangeTracker(madsHome string) *changeTracker {
	t := &changeTracker{seen: map[string]seenCopy{}, baseline: true}
	if madsHome == "" {
		return t
	}
	t.path = filepath.Join(madsHome, StateFile)
	if data, err := os.ReadFile(t.path); err == nil {
		if json.Unmarshal(data, &t.seen) == nil {
			t.baseline = false
		}
	}
	return t
}

// diff returns the changes between the last seen state and inv, and
// records inv as seen.
func (t *changeTracker) diff(inv Inventory) []contracts.HarnessChangedPayload {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []contracts.HarnessChangedPayload
	next := map[string]seenCopy{}
	for _, h := range inv.Harnesses {
		if h.Adapter == "" {
			continue
		}
		var now *seenCopy
		for _, c := range h.Copies {
			if c.Chosen {
				now = &seenCopy{Path: c.Path, Realpath: c.Realpath, Version: c.Version, Channel: c.Channel}
				next[h.ID] = *now
			}
		}
		prev, had := t.seen[h.ID]
		if t.baseline {
			continue
		}
		p := contracts.HarnessChangedPayload{Harness: h.ID, Adapter: h.Adapter}
		switch {
		case !had && now == nil:
			continue
		case !had:
			p.Change = contracts.HarnessInstalled
		case now == nil:
			p.Change = contracts.HarnessRemoved
		case now.Path != prev.Path:
			p.Change = contracts.HarnessSwitched
		case now.Version != prev.Version && now.Version != "" && prev.Version != "",
			now.Realpath != prev.Realpath:
			p.Change = contracts.HarnessUpdated
		default:
			continue
		}
		if had {
			p.PrevPath, p.PrevVersion = prev.Path, prev.Version
		}
		if now != nil {
			p.Path, p.Version, p.Channel = now.Path, now.Version, now.Channel
		}
		out = append(out, p)
	}
	t.seen = next
	t.baseline = false
	t.save()
	return out
}

func (t *changeTracker) save() {
	if t.path == "" {
		return
	}
	data, err := json.MarshalIndent(t.seen, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(t.path), 0o700) != nil {
		return
	}
	tmp := t.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, t.path)
	}
}
