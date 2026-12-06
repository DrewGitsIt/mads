package main

import (
	"strings"
	"testing"
)

func TestVitestCoveragePathsAreRebasedToUI(t *testing.T) {
	cs, err := parseVitestCoverage(open(t, "vitest-coverage-summary.json"), "ui", "", "cov.json")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]vitestCov{}
	for _, c := range cs {
		got[c.Path] = c
	}
	for _, p := range []string{"ui/electron/links.ts", "ui/vitest.electron.config.ts", "ui/src/files/DiffViewer/DiffViewer.tsx", "ui/e2e/perf/chat.ts"} {
		if _, ok := got[p]; !ok {
			t.Errorf("missing %s in %v", p, keysOf(got))
		}
	}
	if len(cs) != 4 {
		t.Errorf("got %d files, want 4 (total is not a file)", len(cs))
	}
	fs := vitestCovFindings(cs, 50, nil)
	f := findOne(t, fs, func(f Finding) bool { return f.Path == "ui/vitest.electron.config.ts" })
	if f.Kind != "low_coverage" || f.Raw.Ptr == "" || !strings.HasPrefix(f.Status, "0.0") {
		t.Errorf("finding = %+v", f)
	}
}

func keysOf[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestCommonDirPrefix(t *testing.T) {
	abs := []string{"/h/w/x/ui/src/a.ts", "/h/w/x/ui/electron/b.ts"}
	if got := commonDirPrefix(abs, "ui"); got != "/h/w/x/ui" {
		t.Errorf("got %q", got)
	}
	// Everything under src/: still cut back to the ui element.
	if got := commonDirPrefix([]string{"/h/ui/src/a.ts", "/h/ui/src/b/c.ts"}, "ui"); got != "/h/ui" {
		t.Errorf("got %q", got)
	}
	if got := commonDirPrefix([]string{"/h/p/a.ts", "/h/p/b.ts"}, "ui"); got != "/h/p" {
		t.Errorf("no ui element: got %q", got)
	}
}

func TestVitestShuffleFailures(t *testing.T) {
	fs, err := parseVitestShuffle(open(t, "vitest-shuffle.txt"), "ui", "vitest-shuffle.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if f.Seed != "1796522278362" {
			t.Errorf("seed = %q", f.Seed)
		}
		if f.Raw.Line == 0 || !strings.HasPrefix(f.File, "ui/src/") {
			t.Errorf("bad record %+v", f)
		}
	}
	app := findShuffle(t, fs, "ui/src/App.test.tsx")
	if app.Test != "App command palette (W6.11) > Ctrl+` toggles the Shell dock while a session workspace is open" {
		t.Errorf("test = %q", app.Test)
	}
	if !strings.HasPrefix(app.Message, "AssertionError: expected <div") || app.Line != 341 {
		t.Errorf("message/line = %q / %d (ANSI codes must be stripped; line comes from the first stack frame)", app.Message, app.Line)
	}
	cs := findShuffle(t, fs, "ui/src/files/useChangeSet.test.ts")
	if !strings.HasPrefix(cs.Message, "AssertionError") && cs.Message == "" {
		t.Errorf("useChangeSet message empty")
	}
	// The closing bare "FAIL ..." list repeats a failure already reported with
	// its message: it must not become a second record.
	seen := map[string]int{}
	for _, f := range fs {
		seen[f.File+"::"+f.Test]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s reported %d times", k, n)
		}
	}
	if len(fs) < 4 {
		t.Errorf("only %d failures parsed from the excerpt", len(fs))
	}
	out := shuffleFindings(fs)
	if out[0].Kind != "order_dependent" || out[0].Status != "seed=1796522278362" {
		t.Errorf("finding = %+v", out[0])
	}
}

func findShuffle(t *testing.T, fs []shuffleFail, file string) shuffleFail {
	t.Helper()
	for _, f := range fs {
		if f.File == file {
			return f
		}
	}
	t.Fatalf("no failure in %s", file)
	return shuffleFail{}
}
