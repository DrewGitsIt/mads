//go:build !linux

package dircomplete

// networkFS is Linux-only; elsewhere the read deadline is the guard.
func networkFS(string) bool { return false }
