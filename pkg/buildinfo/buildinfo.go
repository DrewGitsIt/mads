// Package buildinfo is this build's identity: the version stamped at link
// time from `git describe --tags --dirty` (scripts/version.sh), and the
// commit Go records. Every mads program reports the same thing
// (docs/RELEASES-DESIGN.md, R1).
//
// A build with uncommitted edits to tracked files is "active work"
// (decision 7): its version ends in "-dirty", and it is never the same
// build as anything else, not even another dirty build of the same commit,
// since nothing says their code matches. Go's own vcs.modified isn't used
// for this: it also counts untracked files, so drafts and mockups would
// mark every build as modified.
package buildinfo

import (
	"runtime/debug"
	"strings"
)

// version is set with -ldflags "-X github.com/drewkidwell/mads/pkg/buildinfo.version=<v>".
// Empty in a build that skipped scripts/version.sh (go run, go test).
var version string

// Unstamped is Info.Version for a build made without scripts/version.sh.
const Unstamped = "unstamped"

// Info is what /version and the mesh hello report.
type Info struct {
	// Version is the stamped version ("v0.4.0", "v0.4.0-3-g561a23b",
	// "v0.4.0-3-g561a23b-dirty"), or Unstamped.
	Version string `json:"version"`
	// Commit is the full commit the build was made from, when Go recorded
	// one.
	Commit string `json:"commit,omitempty"`
	// CommitTime is that commit's time (RFC 3339). Builds carry no build
	// time of their own, so the same commit builds the same binary.
	CommitTime string `json:"commit_time,omitempty"`
	// Dirty: built with uncommitted edits to tracked files (active work).
	Dirty bool `json:"dirty"`
	// Stamped: Version came from scripts/version.sh.
	Stamped bool `json:"stamped"`
}

// Get returns this build's Info.
func Get() Info {
	info := Info{Version: Unstamped}
	if v := strings.TrimSpace(version); v != "" {
		info.Version, info.Stamped, info.Dirty = v, true, IsDirty(v)
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				info.Commit = s.Value
			case "vcs.time":
				info.CommitTime = s.Value
			}
		}
	}
	return info
}

// Version is Get().Version.
func Version() string { return Get().Version }

// ShortCommit is the commit cut to 12 characters, with "-dirty" when the
// build is (the form /mesh/hello's mads_commit has always had). Empty
// without a recorded commit.
func ShortCommit() string {
	info := Get()
	c := info.Commit
	if len(c) > 12 {
		c = c[:12]
	}
	if c != "" && info.Dirty {
		c += "-dirty"
	}
	return c
}

// IsDirty reports whether version v was built with uncommitted edits.
func IsDirty(v string) bool { return strings.HasSuffix(v, "-dirty") }

// Same reports whether versions a and b are known to be the same build:
// both stamped, neither dirty, and equal. Anything else isn't known to
// match: an older peer that sends no version, an unstamped build, and any
// dirty build (decision 7).
func Same(a, b string) bool {
	if a == "" || b == "" || a == Unstamped || b == Unstamped || IsDirty(a) || IsDirty(b) {
		return false
	}
	return a == b
}

// Comparisons Compare returns.
const (
	CompareSame            = "same"
	CompareDifferent       = "different"         // both clean, not equal: the warning (decision 5)
	ComparePeerActiveWork  = "peer_active_work"  // the peer's build is dirty
	CompareLocalActiveWork = "local_active_work" // this device's build is dirty
	CompareUnknown         = "unknown"           // no version, or unstamped, on either side
)

// Compare is how a peer's version relates to this device's, for the
// Paired devices view. Only CompareDifferent is a warning; active work on
// either side is shown, not warned about (decision 7).
func Compare(mine, theirs string) string {
	switch {
	case theirs == "" || theirs == Unstamped:
		return CompareUnknown
	case IsDirty(theirs):
		return ComparePeerActiveWork
	case IsDirty(mine):
		return CompareLocalActiveWork
	case mine == "" || mine == Unstamped:
		return CompareUnknown
	case mine == theirs:
		return CompareSame
	default:
		return CompareDifferent
	}
}
