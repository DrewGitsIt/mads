package footprint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// liveTimeout bounds one live-process check. The OS scan normally takes
// well under a second; a scan that doesn't finish is an error, which cleanup
// treats as "can't verify" (see liveProcessIn).
const liveTimeout = 5 * time.Second

// liveProcessIn reports whether any process other than this one has its
// current directory at or inside folder.
//
// Detection is per OS (live_linux.go, live_darwin.go, live_other.go):
// /proc/<pid>/cwd on Linux, `lsof -d cwd` on darwin, and nothing elsewhere
// (always false, nil — those platforms have no live-process guard).
//
// Callers that delete must treat a non-nil error as "couldn't check": the
// folder is neither live nor safe, so cleanup skips it with "couldn't check
// for running processes" rather than guessing either way. Processes this
// user isn't allowed to inspect (another user's, on Linux) are invisible;
// that is the same view the user has of their own machine.
func liveProcessIn(ctx context.Context, folder string) (bool, error) {
	root := canonicalPath(folder)
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	cwds, err := processCwds(ctx)
	if err != nil {
		return false, err
	}
	self := os.Getpid()
	for pid, cwd := range cwds {
		if pid == self {
			continue
		}
		if pathWithin(root, cwd) {
			return true, nil
		}
	}
	return false, nil
}

// pathWithin reports whether p is root or below it. Both must already be
// clean, absolute and canonical (symlinks resolved) for the answer to mean
// anything.
func pathWithin(root, p string) bool {
	if root == "" || p == "" {
		return false
	}
	if p == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(p, root)
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// canonicalPath is p cleaned and absolute, with symlinks resolved when it
// exists (macOS temp dirs live under /var → /private/var, and the OS reports
// process cwds resolved). A path that doesn't exist is returned cleaned, with
// its nearest existing ancestor resolved.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent, base := filepath.Dir(p), filepath.Base(p)
	if parent == p {
		return p
	}
	return filepath.Join(canonicalPath(parent), base)
}
