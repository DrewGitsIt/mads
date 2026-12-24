package contracts

import (
	"path/filepath"
	"strings"
	"time"
)

// FootprintKeep is the user's "Keep" decision on one piece of work in
// Footprint passive cleanup (docs/FOOTPRINT-DESIGN.md). It records the
// member branch tips at decision time; the question isn't asked again until
// one changes (StaleFor). Keep doesn't stop the T2 sweep.
type FootprintKeep struct {
	Repo      string            `json:"repo"`    // absolute repo path
	BagKey    string            `json:"bag_key"` // the bag's root branch name
	Tips      map[string]string `json:"tips"`    // member branch -> tip sha
	DecidedAt time.Time         `json:"decided_at"`
	DecidedBy string            `json:"decided_by,omitempty"`
}

// StaleFor reports whether the Keep no longer holds against current, the
// work's member branch tips now: true when any member's tip moved, a member
// joined, or a member left. A nil map and an empty map are the same (no
// members).
func (k FootprintKeep) StaleFor(current map[string]string) bool {
	if len(k.Tips) != len(current) {
		return true
	}
	for branch, sha := range k.Tips {
		if now, ok := current[branch]; !ok || now != sha {
			return true
		}
	}
	return false
}

// Validate checks a Keep as a caller submits it: an absolute repo path, a
// bag key, and at least one member whose tip looks like a git sha.
func (k FootprintKeep) Validate() *ValidationError {
	var v ValidationError
	if !filepath.IsAbs(k.Repo) {
		v.Add("repo", "must be an absolute path")
	}
	if strings.TrimSpace(k.BagKey) == "" {
		v.Add("bag_key", "required")
	}
	if len(k.Tips) == 0 {
		v.Add("tips", "at least one member branch required")
	}
	for branch, sha := range k.Tips {
		if strings.TrimSpace(branch) == "" {
			v.Add("tips", "branch name must not be empty")
		}
		if !shaLike(sha) {
			v.Add("tips."+branch, "must be a 40 or 64 character hex sha")
		}
	}
	if v.Empty() {
		return nil
	}
	return &v
}

func shaLike(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
