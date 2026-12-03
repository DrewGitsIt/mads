//go:build !unix

package fdhygiene

func closeOnExecInherited() (int, error) { return 0, nil }
