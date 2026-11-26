package dircomplete

import (
	"path/filepath"
	"runtime"
	"strings"
)

// darwinProtected are the folders under home that macOS guards with TCC:
// reading one from a process the user hasn't granted raises a permission
// prompt. ~/Library covers iCloud Drive (~/Library/Mobile Documents) and
// the app containers.
var darwinProtected = []string{"Desktop", "Documents", "Downloads", "Pictures", "Movies", "Music", "Library"}

// DefaultProtected is the host platform's rule for Completer.Protected.
func DefaultProtected(home, dir string) bool {
	return protectedOn(runtime.GOOS, home, dir)
}

// protectedOn is DefaultProtected for a given GOOS, so tests can ask about
// macOS from anywhere. Only macOS has TCC.
func protectedOn(goos, home, dir string) bool {
	if goos != "darwin" || home == "" {
		return false
	}
	for _, name := range darwinProtected {
		if within(filepath.Join(home, name), dir) {
			return true
		}
	}
	return false
}

// linuxSlowRoots are where Linux mounts removable and network drives.
var linuxSlowRoots = []string{"/mnt", "/media", "/run/media"}

// DefaultSlow is the host platform's rule for Completer.Slow: on Linux,
// anything under the usual mount points or on a network filesystem.
func DefaultSlow(dir string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return underSlowRoot(dir) || networkFS(dir)
}

func underSlowRoot(dir string) bool {
	for _, root := range linuxSlowRoots {
		if dir == root || strings.HasPrefix(dir, root+"/") {
			return true
		}
	}
	return false
}
