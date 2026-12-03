//go:build unix

package fdhygiene

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A descriptor inherited without close-on-exec reaches a child until
// CloseOnExecInherited runs, and not after.
func TestInheritedFDNoLongerReachesAChild(t *testing.T) {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY, 0) // no O_CLOEXEC: like an inherited fd
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	open := func() bool {
		out, err := exec.Command("/bin/sh", "-c", "[ -e /dev/fd/"+strconv.Itoa(fd)+" ] && echo open || echo closed").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)) == "open"
	}
	if !open() {
		t.Skip("this platform's exec closed the fd anyway; nothing to prove")
	}
	n, err := CloseOnExecInherited()
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("found no descriptors to mark")
	}
	if open() {
		t.Fatalf("fd %d still reached the child", fd)
	}
	// The process itself can still use it.
	if _, err := syscall.Seek(fd, 0, 0); err != nil {
		t.Fatalf("fd %d unusable here after marking: %v", fd, err)
	}
}
