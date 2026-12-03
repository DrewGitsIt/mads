package api

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/drewkidwell/mads/pkg/update"
)

// lastCheckFile is the last verified check, kept in $MADS_HOME/run beside
// upctl's files (docs/RELEASES-DESIGN.md decision 24).
const lastCheckFile = "update-check.json"

// NewestKnown is this device's own last verified check: the newest release
// its manifest has named, and when. It's what other devices' versions are
// compared against ("update available", R5). Only a check whose manifest
// verified is ever recorded; a failed or unverified check never replaces it.
type NewestKnown struct {
	Version     string    `json:"version"`
	CheckedAt   time.Time `json:"checked_at"`
	ManifestURL string    `json:"manifest_url"`
	Notes       string    `json:"notes,omitempty"`
}

func lastCheckPath(home string) string { return filepath.Join(home, "run", lastCheckFile) }

// saveNewestKnown writes nk atomically with mode 0600.
func saveNewestKnown(home string, nk NewestKnown) error {
	dir := filepath.Join(home, "run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(nk, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+lastCheckFile+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op after the rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), lastCheckPath(home))
}

// loadNewestKnown reads the saved check, or nil when there is none or it
// can't be trusted (unreadable, no release version).
func loadNewestKnown(home string) *NewestKnown {
	b, err := os.ReadFile(lastCheckPath(home))
	if err != nil {
		return nil
	}
	var nk NewestKnown
	if json.Unmarshal(b, &nk) != nil || !update.IsRelease(nk.Version) {
		return nil
	}
	return &nk
}

// newestKnown is the saved check, for the manifest URL now in force. A
// different URL is a different feed (a channel or a mirror), so what the old
// one said doesn't carry over.
func (s *Server) newestKnown(url string) *NewestKnown {
	u := s.upd
	u.mu.Lock()
	nk := u.known
	u.mu.Unlock()
	if nk == nil || nk.ManifestURL != url {
		return nil
	}
	c := *nk
	return &c
}

// recordVerified keeps a verified manifest as the newest known: the last
// verified check, whatever it said.
func (s *Server) recordVerified(url string, m *update.Manifest, at time.Time) {
	u := s.upd
	u.mu.Lock()
	defer u.mu.Unlock()
	nk := &NewestKnown{Version: m.Version, CheckedAt: at, ManifestURL: url, Notes: m.Notes}
	u.known = nk
	if s.home != "" {
		if err := saveNewestKnown(s.home, *nk); err != nil {
			log.Printf("update: keep the last check: %v", err)
		}
	}
}

// behindResult is GET /update/behind.
type behindResult struct {
	NewestKnown *NewestKnown `json:"newest_known"`
	// Behind lists, from the versions asked about, the ones that are clean
	// releases older than the newest known.
	Behind []string `json:"behind"`
}

// behind answers which of the asked-about versions are releases older than
// the newest known. It's the one place the ordering rules are applied to
// other devices' versions, so the UI and the Router never compare them.
func (s *Server) behind(url string, versions []string) behindResult {
	res := behindResult{NewestKnown: s.newestKnown(url), Behind: []string{}}
	if res.NewestKnown == nil {
		return res
	}
	seen := map[string]bool{}
	for _, v := range versions {
		if seen[v] || !update.IsRelease(v) {
			continue
		}
		seen[v] = true
		if cmp, err := update.CompareVersions(v, res.NewestKnown.Version); err == nil && cmp < 0 {
			res.Behind = append(res.Behind, v)
		}
	}
	sort.Strings(res.Behind)
	return res
}
