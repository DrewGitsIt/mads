package acprpc

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/harnesspin"
)

// The completion ledger: the sessions Complete created and has not yet
// cleaned up, kept in a small JSON file so a crash between session/new and
// the cleanup doesn't leak the session forever. An entry is keyed by the
// call's unique scratch cwd and written once initialize answers — before
// session/new, which can persist a session and then hang (goose wrote the
// row ~20 ms in, then stalled on an unreachable ollama) — and gains the
// session id when session/new answers. Cleanup removes the id, or, for an
// entry without one, every session the agent lists in that scratch cwd;
// the entry goes once that succeeds. Every Complete (and SweepCompletions)
// retries, in the background, the entries no live call owns. Only what the ledger names
// — an id this engine's session/new returned, or a session in a scratch
// dir only this engine made — is ever cleaned.

// ledgerMaxAttempts bounds the retries of one entry: a cleanup that keeps
// failing (the binary is gone, the agent refuses) is dropped after this
// many tries rather than taxing every later completion forever.
const ledgerMaxAttempts = 5

// ledgerForeignGrace is how long an entry another live process wrote is
// left alone: that process may still be running the call (a completion
// is bounded by its timeout, far below this). After it, the entry is the
// leftover of a process whose pid was reused, and is swept.
const ledgerForeignGrace = 10 * time.Minute

// ledgerEntry is one created-but-not-yet-cleaned completion: its scratch
// cwd (the key; RealCwd is the same dir with symlinks resolved, as an
// agent may report it) and, once session/new answered, the session id.
type ledgerEntry struct {
	Cwd      string    `json:"cwd"`
	RealCwd  string    `json:"real_cwd,omitempty"`
	ID       string    `json:"id,omitempty"`
	PID      int       `json:"pid"`
	Created  time.Time `json:"created"`
	Attempts int       `json:"attempts,omitempty"`
}

type ledgerFile struct {
	Entries []ledgerEntry `json:"entries"`
}

// DefaultLedgerPath is the completion ledger for the provider named name
// under mads's state: $MADS_HOME/providers/<name>/complete-ledger.json
// ($MADS_HOME defaulting to ~/.mads, pkg/harnesspin.Home's rule).
func DefaultLedgerPath(name string) string {
	return LedgerPathIn(filepath.Join(harnesspin.Home(), "providers", name))
}

// LedgerPathIn is the completion ledger inside a binding's state dir.
func LedgerPathIn(dir string) string { return filepath.Join(dir, "complete-ledger.json") }

// ledger is one ledger file. Read-modify-write runs under an in-process
// mutex per path plus an flock on a sibling lock file, so concurrent
// completions in one process and across mads processes don't lose
// entries. Nothing is held while a cleanup runs.
type ledger struct{ path string }

var (
	ledgerMu sync.Mutex
	// ledgerActive is, per ledger path, the ids a call in this process
	// owns right now — its own in-flight completion, or an entry being
	// swept — which a sweep skips.
	ledgerActive = map[string]map[string]bool{}
)

// claim marks key (an entry's Cwd) as owned by this process (true) unless something here
// already owns it (false).
func (l ledger) claim(id string) bool {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	set := ledgerActive[l.path]
	if set == nil {
		set = map[string]bool{}
		ledgerActive[l.path] = set
	}
	if set[id] {
		return false
	}
	set[id] = true
	return true
}

func (l ledger) release(id string) {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	delete(ledgerActive[l.path], id)
}

// update applies fn to the entries under both locks and writes the result
// atomically (temp file + rename). A missing file is an empty ledger.
func (l ledger) update(fn func([]ledgerEntry) []ledgerEntry) error {
	if l.path == "" {
		return nil
	}
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(l.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	var lf ledgerFile
	raw, err := os.ReadFile(l.path)
	switch {
	case err == nil:
		if jerr := json.Unmarshal(raw, &lf); jerr != nil {
			// A corrupt ledger can't name ids safely: keep it aside for a
			// person rather than guess, and start over.
			_ = os.Rename(l.path, l.path+".corrupt")
			lf = ledgerFile{}
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return err
	}
	before := len(lf.Entries)
	lf.Entries = fn(lf.Entries)
	if len(lf.Entries) == 0 && before == 0 {
		return nil
	}
	if len(lf.Entries) == 0 {
		if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	out, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), ".complete-ledger-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), l.path)
}

func (l ledger) add(entry ledgerEntry) error {
	return l.update(func(es []ledgerEntry) []ledgerEntry {
		for _, e := range es {
			if e.Cwd == entry.Cwd {
				return es
			}
		}
		entry.PID, entry.Created = os.Getpid(), time.Now().UTC()
		return append(es, entry)
	})
}

// setID records the session id session/new returned for the entry at cwd.
func (l ledger) setID(cwd, id string) error {
	return l.update(func(es []ledgerEntry) []ledgerEntry {
		for i := range es {
			if es[i].Cwd == cwd {
				es[i].ID = id
			}
		}
		return es
	})
}

func (l ledger) remove(cwd string) error {
	return l.update(func(es []ledgerEntry) []ledgerEntry {
		out := es[:0]
		for _, e := range es {
			if e.Cwd != cwd {
				out = append(out, e)
			}
		}
		return out
	})
}

// failed records one failed cleanup of the entry at cwd, dropping it once
// it has used ledgerMaxAttempts.
func (l ledger) failed(cwd string) error {
	return l.update(func(es []ledgerEntry) []ledgerEntry {
		out := es[:0]
		for _, e := range es {
			if e.Cwd == cwd {
				e.Attempts++
				if e.Attempts >= ledgerMaxAttempts {
					continue
				}
			}
			out = append(out, e)
		}
		return out
	})
}

// sweepable reads the entries a sweep may clean now: not owned by a call
// in this process, and not written recently by another live process.
func (l ledger) sweepable() ([]ledgerEntry, error) {
	var snapshot []ledgerEntry
	err := l.update(func(es []ledgerEntry) []ledgerEntry {
		snapshot = append(snapshot, es...)
		return es
	})
	if err != nil {
		return nil, err
	}
	var out []ledgerEntry
	for _, e := range snapshot {
		ledgerMu.Lock()
		owned := ledgerActive[l.path][e.Cwd]
		ledgerMu.Unlock()
		if owned {
			continue
		}
		if e.PID != os.Getpid() && pidAlive(e.PID) && time.Since(e.Created) < ledgerForeignGrace {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// pidAlive reports whether a process with pid exists (signal 0).
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
