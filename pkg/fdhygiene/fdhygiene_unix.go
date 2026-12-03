//go:build unix

package fdhygiene

import (
	"os"
	"strconv"
	"syscall"
)

func closeOnExecInherited() (int, error) {
	fds, err := openFDs()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, fd := range fds {
		if fd < 3 {
			continue
		}
		// An fd that closed since it was listed (the directory's own, for
		// one) fails here; that's fine.
		if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, syscall.FD_CLOEXEC); e == 0 {
			n++
		}
	}
	return n, nil
}

// openFDs lists this process's descriptors from /proc/self/fd (Linux) or
// /dev/fd (macOS).
func openFDs() ([]int, error) {
	dir := "/proc/self/fd"
	if _, err := os.Stat(dir); err != nil {
		dir = "/dev/fd"
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	fds := make([]int, 0, len(names))
	for _, n := range names {
		if fd, err := strconv.Atoi(n); err == nil {
			fds = append(fds, fd)
		}
	}
	return fds, nil
}
