package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

const realModule = "github.com/drewkidwell/mads"

// repoRoot is the mads checkout these tests run in; the hand-confirmed facts
// are about its real sources.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := findRoot(wd)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func td(name string) string { return filepath.Join("testdata", filepath.FromSlash(name)) }

func open(t *testing.T, name string) io.Reader {
	t.Helper()
	f, err := os.Open(td(name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// findOne returns the single finding matching pred.
func findOne(t *testing.T, fs []Finding, pred func(Finding) bool) Finding {
	t.Helper()
	var got []Finding
	for _, f := range fs {
		if pred(f) {
			got = append(got, f)
		}
	}
	if len(got) != 1 {
		t.Fatalf("want exactly 1 matching finding, got %d: %+v", len(got), got)
	}
	return got[0]
}
