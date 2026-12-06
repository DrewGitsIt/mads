package main

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// F2: a gremlins run over ./pkg/meshnet names files in sub-directories
// (mdns/mdns.go, tailscale/locate.go); they resolve below the package dir.
// testdata/gremlins-meshnet.json is trimmed from a real run.
func TestGremlinsSubdirectoriesResolveUnderPackageDir(t *testing.T) {
	ms, err := parseGremlinsJSON(open(t, "gremlins-meshnet.json"), "pkg/meshnet", "g.json")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range ms {
		got[m.Path] = true
	}
	for _, want := range []string{"pkg/meshnet/direct.go", "pkg/meshnet/mdns/mdns.go", "pkg/meshnet/tailscale/locate.go", "pkg/meshnet/tailscale/client.go"} {
		if !got[want] {
			t.Errorf("missing %s in %v", want, keysOf(got))
		}
	}
	// End to end the paths survive into findings and each file is a real
	// source file of this repo, so functions resolve.
	root := repoRoot(t)
	out := runCLI(t, "--root", root, "--gremlins", "./pkg/meshnet="+td("gremlins-meshnet.json"))
	for _, f := range readFindings(t, out) {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(f.Path))); err != nil {
			t.Errorf("finding path %s is not a repo file: %v", f.Path, err)
		}
	}
}

func writeTree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// F9: raw pointers are relative to the manifest's directory (or --raw-base),
// so they resolve after the inputs are copied.
func TestRawPointersAreRelativeToManifestOrRawBase(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "raw", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	g, cov := filepath.Join(dir, "raw", "sub", "g.json"), filepath.Join(dir, "raw", "cov.out")
	if err := os.WriteFile(g, []byte(readFile(t, td("repo/foo-gremlins.json"))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cov, []byte(readFile(t, td("repo/foo-cover.out"))), 0o644); err != nil {
		t.Fatal(err)
	}
	m := filepath.Join(dir, "raw", "manifest.txt")
	// the manifest names one input relative and one absolute
	if err := os.WriteFile(m, []byte("gremlins ./pkg/foo=sub/g.json\ngocover "+cov+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(base string, out string, wantG, wantCov string) {
		t.Helper()
		seen := map[string]bool{}
		for _, f := range readFindings(t, out) {
			seen[f.Raw.Input] = true
			if _, err := os.Stat(filepath.Join(base, filepath.FromSlash(f.Raw.Input))); err != nil {
				t.Errorf("pointer %q does not resolve under %s", f.Raw.Input, base)
			}
		}
		if !seen[wantG] || !seen[wantCov] {
			t.Errorf("pointers = %v, want %q and %q", keysOf(seen), wantG, wantCov)
		}
		if md := readFile(t, filepath.Join(out, "crossref.md")); strings.Contains(md, dir) {
			t.Errorf("crossref.md leaks the absolute input dir")
		}
	}
	args := []string{"--root", "testdata/repo", "--module", "example.test/m", "--manifest", m}
	check(filepath.Join(dir, "raw"), runCLI(t, args...), "sub/g.json", "cov.out")
	check(dir, runCLI(t, append(args, "--raw-base", dir)...), "raw/sub/g.json", "raw/cov.out")
	// no manifest, no --raw-base: as given
	out := runCLI(t, "--root", "testdata/repo", "--module", "example.test/m", "--gocover", td("repo/foo-cover.out"))
	for _, f := range readFindings(t, out) {
		if f.Raw.Input != td("repo/foo-cover.out") {
			t.Errorf("input = %q, want it as given", f.Raw.Input)
		}
	}
}

// F10: excludes and helper packages are data, with defaults and overrides.
func TestPolicyExcludesAndHelpers(t *testing.T) {
	root := writeTree(t,
		"pkg/a/a.go", "pkg/a/a_test.go",
		"pkg/a/updatetest/h.go", "pkg/a/updatetest/h_test.go", // name rule beats having tests
		"pkg/b/b.go", // no _test.go of its own
		"tools/c/c.go", "tools/c/c_test.go")
	p := newPolicy(&config{Root: root, UIDir: "ui", HelperNoTests: true})
	for file, want := range map[string]bool{
		"pkg/a/a.go": false, "pkg/a/updatetest/h.go": true, "pkg/b/b.go": true, "tools/c/c.go": false,
		"pkg/missing/x.go": false, "ui/e2e/x.ts": false,
	} {
		if got := p.helperGo(file); got != want {
			t.Errorf("helperGo(%s) = %v, want %v", file, got, want)
		}
	}
	for file, want := range map[string]bool{
		"ui/e2e/perf/chat.ts": true, "ui/e2e/a.spec.ts": true, "ui/src/e2e/x.ts": false, "ui/src/a.ts": false,
	} {
		if got := p.excluded(file); got != want {
			t.Errorf("excluded(%s) = %v, want %v", file, got, want)
		}
	}
	// overrides replace the defaults
	p = newPolicy(&config{Root: root, UIDir: "ui", CovExclude: multi{"pkg/**/gen_*.go", ""}, HelperSuffix: multi{"fake"}})
	if p.excluded("ui/e2e/x.ts") || !p.excluded("pkg/a/b/gen_x.go") || p.helperGo("pkg/a/updatetest/h.go") || !p.helperGo("pkg/a/xfake/h.go") {
		t.Error("flag overrides must replace the defaults")
	}
	if p = newPolicy(&config{Root: root, UIDir: "ui"}); p.helperGo("pkg/b/b.go") {
		t.Error("--helper-no-tests=false must switch the no-tests rule off")
	}
}

func TestCoverageFindingsSkipExcludedAndHelperFiles(t *testing.T) {
	root := writeTree(t, "pkg/h/helper.go", "pkg/h/helper_test.go", "pkg/ht/ht.go", "ui/e2e/x.ts")
	src := "package x\n\nfunc F() {\n\t_ = 1\n}\n"
	for _, f := range []string{"pkg/h/helper.go", "pkg/ht/ht.go"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(f)), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := newGoCover()
	prof := "mode: set\nm/pkg/h/helper.go:3.10,5.2 1 0\nm/pkg/ht/ht.go:3.10,5.2 1 0\n"
	if err := c.add(strings.NewReader(prof), "m", "cov.out"); err != nil {
		t.Fatal(err)
	}
	p := newPolicy(&config{Root: root, UIDir: "ui", HelperNoTests: true})
	fs := coverFindings(c, newGoSrc(root), 50, p)
	if len(fs) != 1 || fs[0].Path != "pkg/h/helper.go" {
		t.Errorf("findings = %+v; want only the real package's 0%% function (pkg/ht is a *test helper)", fs)
	}
	cs, err := parseVitestCoverage(open(t, "vitest-coverage-summary.json"), "ui", "", "cov.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range vitestCovFindings(cs, 101, p) {
		if strings.HasPrefix(f.Path, "ui/e2e/") {
			t.Errorf("e2e file produced a coverage finding: %+v", f)
		}
	}
	if n := len(vitestCovFindings(cs, 101, newPolicy(&config{Root: root, UIDir: "ui", CovExclude: multi{""}}))); n < 4 {
		t.Errorf("with no excludes all %d low-coverage files must report, got %d", len(cs), n)
	}
}

func TestUnusedExportsDoNotScoreAndHelpersSortLast(t *testing.T) {
	a := fileRow{UnusedExports: 56, Cov: 100}
	if a.score() != 0 {
		t.Errorf("score = %v; unused exports must not be scored", a.score())
	}
	root := writeTree(t, "pkg/a/a.go", "pkg/a/a_test.go", "pkg/xtest/x.go")
	r := &results{Policy: newPolicy(&config{Root: root, UIDir: "ui", HelperNoTests: true}), Cover: newGoCover(), Findings: []Finding{
		{Tool: "gremlins", Kind: "mutant_no_coverage", Path: "pkg/xtest/x.go"},
		{Tool: "gremlins", Kind: "mutant_no_coverage", Path: "pkg/xtest/x.go"},
		{Tool: "knip", Kind: "unused_export", Path: "ui/src/router/types.ts"},
		{Tool: "gremlins", Kind: "mutant_no_coverage", Path: "pkg/a/a.go"},
	}}
	rows := buildRows(&config{Root: root}, r)
	if len(rows) != 3 || rows[0].Path != "pkg/a/a.go" || rows[2].Path != "pkg/xtest/x.go" || !rows[2].Helper {
		t.Errorf("rows = %+v %+v %+v", rows[0], rows[1], rows[2])
	}
	if rows[1].UnusedExports != 1 {
		t.Error("unused exports must stay in their own column")
	}
}

// F11: mutants inside deadcode's functions are only in section 2; section 1a
// is one row per function, with mutants listed only where the function also
// has lived mutants on covered lines.
func TestSection1aRollsUpPerFunction(t *testing.T) {
	out := runCLI(t, "--root", "testdata/repo", "--module", "example.test/m",
		"--gremlins", "./pkg/foo="+td("repo/foo-gremlins.json"),
		"--gocover", td("repo/foo-cover.out"), "--deadcode", td("repo/foo-deadcode.json"))
	md := readFile(t, filepath.Join(out, "crossref.md"))
	for _, sec := range []string{section(t, md, "### 1a.", "## 2."), section(t, md, "### 1b.", "### 1c.")} {
		if strings.Contains(sec, "foo.go:13") || strings.Contains(sec, "foo.go:14") || strings.Contains(sec, "Dead") {
			t.Errorf("a mutant inside unreachable Dead belongs to section 2 only:\n%s", sec)
		}
	}

	src := newGoSrc("testdata/repo")
	r := &results{Src: src, Cover: newGoCover()}
	mk := func(kind string, line int) mutVerdict {
		return mutVerdict{F: Finding{Tool: "gremlins", Kind: kind, Path: "pkg/foo/foo.go", Line: line}, Verdict: "v"}
	}
	needs := []mutVerdict{mk("mutant_no_coverage", 21), mk("mutant_no_coverage", 21), mk("mutant_lived", 21)}
	rows := r.rollupNeeds(needs, nil)
	if len(rows) != 1 || rows[0].NoCoverage != 2 || rows[0].LivedUncov != 1 || rows[0].Name != "Uncovered" {
		t.Fatalf("rollup = %+v", rows)
	}
	var sb strings.Builder
	writeRollup(&sb, rows)
	if strings.Contains(sb.String(), "| location |") || !strings.Contains(sb.String(), "no per-mutant list follows") {
		t.Errorf("a wholly-uncovered function lists no mutants:\n%s", sb.String())
	}
	rows = r.rollupNeeds(needs, []mutVerdict{mk("mutant_lived", 21)})
	sb.Reset()
	writeRollup(&sb, rows)
	if rows[0].LivedCovered != 1 || !strings.Contains(sb.String(), "| location |") || strings.Count(sb.String(), "foo.go:21") < 3 {
		t.Errorf("a function with lived mutants on covered lines lists its mutants:\n%s", sb.String())
	}
}

// F12: vitest --reporter=json (gzipped or not) gives per-test slow_test
// findings, a per-file total, and a section 4b.
func TestVitestJSONTimings(t *testing.T) {
	fs, err := parseVitestJSON(open(t, "vitest-timings.json"), "ui", "", "t.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 3 || fs[0].Path != "ui/electron/relaunchWatch.test.ts" {
		t.Fatalf("files = %+v", fs)
	}
	if got := fs[0].Total; got < 6.25 || got > 6.26 {
		t.Errorf("relaunchWatch total = %v, want about 6.252 (skipped test has no duration)", got)
	}
	slow := vitestSlowFindings(fs, 1.0)
	if len(slow) != 4 || slow[0].Tool != "vitest" || slow[0].Kind != "slow_test" || slow[0].Raw.Ptr != "/testResults/0/assertionResults/0" {
		t.Errorf("slow findings = %+v", slow)
	}

	gz := filepath.Join(t.TempDir(), "t.json.gz")
	f, err := os.Create(gz)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	_, _ = zw.Write([]byte(readFile(t, td("vitest-timings.json"))))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	out := runCLI(t, "--root", repoRoot(t), "--vitest-json", gz)
	md := readFile(t, filepath.Join(out, "crossref.md"))
	sec := section(t, md, "### 4b.", "## 5.")
	for _, want := range []string{"ui/electron/relaunchWatch.test.ts", "6.252s", "Per-file total", "4.104s"} {
		if !strings.Contains(sec, want) {
			t.Errorf("4b lacks %q:\n%s", want, sec)
		}
	}
	if n := countKind(readFindings(t, out), "slow_test"); n != 4 {
		t.Errorf("slow_test findings = %d, want 4", n)
	}
}
