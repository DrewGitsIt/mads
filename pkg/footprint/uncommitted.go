package footprint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// contentHashLimit is the largest file whose bytes are hashed into an
// uncommitted-state fingerprint; bigger files count by size and mtime.
const contentHashLimit = 1 << 20

// UncommittedFingerprint summarises a folder's uncommitted state: a hash over
// every `git status --porcelain -uall` entry (status code and path, sorted)
// plus what is on disk for each path that still exists: the bytes of a file up
// to 1 MiB (size and mtime beyond that), a symlink's target, a directory's
// mtime. Any new, removed, re-staged or changed file therefore changes it.
//
// A Clean up that discards uncommitted files carries the fingerprint the user
// was shown and is refused when it no longer matches, so work started after
// the card was drawn is never deleted silently. ("" with an error when the
// state can't be read; callers treat that as "doesn't match".)
func UncommittedFingerprint(ctx context.Context, folder string) (string, error) {
	out, err := git(ctx, folder, "status", "--porcelain=v1", "-uall", "-z")
	if err != nil {
		return "", err
	}
	var entries []string
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		e := parts[i]
		if len(e) < 4 {
			continue
		}
		entry := e
		// A rename or copy is followed by its original path.
		if e[0] == 'R' || e[0] == 'C' || e[1] == 'R' || e[1] == 'C' {
			if i+1 < len(parts) {
				i++
				entry += " <- " + parts[i]
			}
		}
		entries = append(entries, entry+"\x00"+diskState(folder, e[3:]))
	}
	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		_, _ = io.WriteString(h, e)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// diskState describes one path as it is on disk now.
func diskState(folder, rel string) string {
	p := filepath.Join(folder, rel)
	fi, err := os.Lstat(p)
	if err != nil {
		return "absent"
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		t, _ := os.Readlink(p)
		return "link:" + t
	case fi.IsDir():
		return fmt.Sprintf("dir:%d", fi.ModTime().UnixNano())
	case fi.Size() > contentHashLimit:
		return fmt.Sprintf("big:%d:%d", fi.Size(), fi.ModTime().UnixNano())
	}
	f, err := os.Open(p) //nolint:gosec // a path git itself reported inside the folder
	if err != nil {
		return "unreadable"
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "unreadable"
	}
	return fmt.Sprintf("file:%d:%x", fi.Mode().Perm(), h.Sum(nil))
}
