package main

import (
	"strings"
	"testing"
)

func fooCover(t *testing.T) *goCover {
	t.Helper()
	c := newGoCover()
	if err := c.add(open(t, "repo/foo-cover.out"), "example.test/m", "foo-cover.out"); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCoverStatesAndEvidence(t *testing.T) {
	c := fooCover(t)
	const f = "pkg/foo/foo.go"
	for _, tc := range []struct {
		line, col int
		want      coverState
		rawLine   int
	}{
		{5, 7, covCovered, 2},   // `n > 10`: in the block that ran
		{6, 3, covUncovered, 3}, // `return 1`: the if body never ran
		{8, 3, covCovered, 4},
		{13, 5, covUncovered, 5},
		{21, 5, covUncovered, 8},
		{40, 1, covUnknown, 0}, // no block anywhere near
	} {
		got, raw := c.at(f, tc.line, tc.col)
		if got != tc.want || raw.Line != tc.rawLine {
			t.Errorf("at(%d:%d) = %v (raw line %d), want %v (raw line %d)", tc.line, tc.col, got, raw.Line, tc.want, tc.rawLine)
		}
	}
	if got, _ := c.at("nope.go", 1, 1); got != covUnknown {
		t.Errorf("unknown file = %v", got)
	}
}

func TestCoverLineAndFuncStats(t *testing.T) {
	c := fooCover(t)
	src := newGoSrc("testdata/repo")
	const f = "pkg/foo/foo.go"
	cov, tot := c.lineStats(f)
	if cov != 3 || tot != 13 {
		t.Errorf("lineStats = %d/%d, want 3/13", cov, tot)
	}
	want := map[string][2]int{"Live": {2, 3}, "Dead": {0, 3}, "Uncovered": {0, 1}}
	for _, fn := range src.funcsOf(f) {
		w, ok := want[fn.Name]
		if !ok {
			continue
		}
		if cv, st, first := c.funcStats(f, fn); cv != w[0] || st != w[1] || first.Line == 0 {
			t.Errorf("funcStats(%s) = %d/%d first=%v, want %d/%d", fn.Name, cv, st, first, w[0], w[1])
		}
	}
	fs := coverFindings(c, src, 50, nil)
	if len(fs) != 2 || fs[0].Symbol != "Dead" || fs[1].Symbol != "Uncovered" || fs[0].Raw.Line == 0 {
		t.Errorf("low_coverage findings = %+v", fs)
	}
}

func TestCoverMergesProfilesAndStripsModule(t *testing.T) {
	c := newGoCover()
	for _, in := range []string{
		"mode: set\nm/p/a.go:1.1,2.2 1 0\nm/p/a.go:3.1,4.2 2 0\n",
		"mode: set\nm/p/a.go:1.1,2.2 1 1\n",
	} {
		if err := c.add(strings.NewReader(in), "m", "x"); err != nil {
			t.Fatal(err)
		}
	}
	if !c.has("p/a.go") {
		t.Fatalf("files = %v", c.sortedFiles())
	}
	if got, _ := c.at("p/a.go", 1, 5); got != covCovered {
		t.Errorf("merged block should be covered by the second profile, got %v", got)
	}
	if got, _ := c.at("p/a.go", 3, 5); got != covUncovered {
		t.Errorf("block only in the first profile stays uncovered, got %v", got)
	}
	if err := c.add(strings.NewReader("mode: set\ngarbage\n"), "m", "bad"); err == nil {
		t.Error("a malformed record should be an error")
	}
}

// The real upctl profile: Busy.Idle's one-line body is covered, which is what
// makes its surviving mutant "a test exists but does not assert".
func TestFactUpctlIdleIsCovered(t *testing.T) {
	c := newGoCover()
	if err := c.add(open(t, "cover-upctl.out"), realModule, "cover-upctl.out"); err != nil {
		t.Fatal(err)
	}
	if got, raw := c.at("pkg/upctl/upctl.go", 69, 68); got != covCovered || raw.Line != 2 {
		t.Errorf("at(69:68) = %v raw %v", got, raw)
	}
}
