package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runCLI runs the command end to end and returns the output dir.
func runCLI(t *testing.T, args ...string) string {
	t.Helper()
	out := t.TempDir()
	if err := mainErr(append([]string{"--out", out}, args...)); err != nil {
		t.Fatal(err)
	}
	return out
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readFindings(t *testing.T, out string) []Finding {
	t.Helper()
	f, err := os.Open(filepath.Join(out, "findings.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var fs []Finding
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var x Finding
		if err := json.Unmarshal(sc.Bytes(), &x); err != nil {
			t.Fatal(err)
		}
		fs = append(fs, x)
	}
	return fs
}

func section(t *testing.T, md, from, to string) string {
	t.Helper()
	i := strings.Index(md, from)
	if i < 0 {
		t.Fatalf("no section %q in:\n%s", from, md)
	}
	rest := md[i+len(from):]
	if j := strings.Index(rest, to); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// The synthetic package pkg/foo has: Live (covered, mutant survives), Dead
// (unreachable, mutants survive), Uncovered (reachable, no test, mutant not
// covered).
func TestCrossrefJoinsOnSyntheticRepo(t *testing.T) {
	out := runCLI(t, "--root", "testdata/repo", "--module", "example.test/m",
		"--gremlins", "./pkg/foo="+td("repo/foo-gremlins.json"),
		"--gocover", td("repo/foo-cover.out"),
		"--deadcode", td("repo/foo-deadcode.json"))
	md := readFile(t, filepath.Join(out, "crossref.md"))

	needs := section(t, md, "### 1a.", "### 1b.")
	// 1a is a per-function rollup: Uncovered starts at line 20, its mutant is at 21.
	if !strings.Contains(needs, "pkg/foo/foo.go:20` Uncovered | 1 | 1 | 0 | 0 | 0%") {
		t.Errorf("Uncovered's NOT COVERED mutant should need a test:\n%s", needs)
	}
	noAssert := section(t, md, "### 1b.", "### 1c.")
	if !strings.Contains(noAssert, "pkg/foo/foo.go:5") || !strings.Contains(noAssert, "CONDITIONALS_BOUNDARY") || !strings.Contains(noAssert, "does not assert") {
		t.Errorf("Live's survivor should be covered-but-unasserted:\n%s", noAssert)
	}
	if strings.Contains(noAssert, "foo.go:13") {
		t.Errorf("a mutant in uncovered Dead must not be listed as covered:\n%s", noAssert)
	}
	dead := section(t, md, "## 2.", "## 3.")
	for _, want := range []string{"pkg/foo/foo.go:13", "pkg/foo/foo.go:14", "delete code, don't add a test", "unreachable func Dead", "foo-deadcode.json#/0/Funcs/0"} {
		if !strings.Contains(dead, want) {
			t.Errorf("section 2 lacks %q:\n%s", want, dead)
		}
	}
	if strings.Contains(dead, "foo.go:5") || strings.Contains(dead, "foo.go:21") {
		t.Errorf("section 2 must only hold mutants inside Dead:\n%s", dead)
	}

	fs := readFindings(t, out)
	f := findOne(t, fs, func(f Finding) bool { return f.Kind == "unreachable_func" })
	if f.Symbol != "Dead" || f.Line != 12 || f.EndLine != 17 {
		t.Errorf("Dead finding = %+v (end_line comes from go/parser)", f)
	}
	// Dead is 0% covered, so low_coverage fires for it as well.
	lc := findOne(t, fs, func(f Finding) bool { return f.Kind == "low_coverage" && f.Symbol == "Dead" })
	if lc.Raw.Input == "" || lc.Raw.Line == 0 {
		t.Errorf("low_coverage needs a pointer into the profile: %+v", lc)
	}

	tsv := strings.Split(strings.TrimSpace(readFile(t, filepath.Join(out, "files.tsv"))), "\n")
	if tsv[0] != "path\tline_cov_pct\tlived\tno_coverage\tunreachable_funcs\tunused_exports\tunused_file\torder_dependent\tother\thelper\tscore" {
		t.Errorf("header = %q", tsv[0])
	}
	cols := strings.Split(tsv[1], "\t")
	if len(tsv) != 2 || cols[0] != "pkg/foo/foo.go" || cols[2] != "3" || cols[3] != "1" || cols[4] != "1" {
		t.Errorf("rollup row = %q (want 3 lived, 1 no-coverage, 1 unreachable)", tsv[1])
	}
}

// Every finding, from every tool, carries a pointer back to its source.
func TestEveryFindingHasARawPointer(t *testing.T) {
	out := runCLI(t, "--root", repoRoot(t), "--slow-sec", "0.5", "--low-cov", "90",
		"--gremlins", "./pkg/update="+td("gremlins-update.json"),
		"--gremlins", "./services/update/internal/api="+td("gremlins-api.json"),
		"--gremlins", "./pkg/upctl="+td("gremlins-upctl.json"), "--gremlins-text", "./pkg/upctl="+td("gremlins-upctl.txt"),
		"--deadcode", td("deadcode.json"), "--deadcode-text", td("deadcode.txt"),
		"--gocover", td("cover-update.out"), "--gocover", td("cover-upctl.out"),
		"--gotestsum", td("gotestsum.jsonl"),
		"--stryker", td("stryker-nobail.json"), "--stryker", td("stryker-bail.json"),
		"--knip", td("knip.json"), "--vitest-coverage", td("vitest-coverage-summary.json"),
		"--vitest-shuffle", td("vitest-shuffle.txt"))
	fs := readFindings(t, out)
	tools := map[string]bool{}
	for _, f := range fs {
		tools[f.Tool] = true
		if f.Raw.Input == "" || (f.Raw.Ptr == "" && f.Raw.Line == 0) {
			t.Errorf("finding without a raw pointer: %+v", f)
		}
		if f.Path == "" || strings.HasPrefix(f.Path, "/") || strings.Contains(f.Path, "..") {
			t.Errorf("path is not repo-relative: %+v", f)
		}
		if strings.Contains(f.Detail+f.Path, "/home/") {
			t.Errorf("absolute path leaked: %+v", f)
		}
	}
	for _, tool := range []string{"gremlins", "deadcode", "gocover", "gotestsum", "stryker", "knip", "vitest-coverage", "vitest-shuffle"} {
		if !tools[tool] {
			t.Errorf("no findings from %s (got %v)", tool, tools)
		}
	}
	// The two Stryker inputs mutate the same file: survivors dedupe into one
	// finding that names the second input in also.
	lived := 0
	for _, f := range fs {
		if f.Tool == "stryker" && f.Kind == "mutant_lived" {
			lived++
			if len(f.Also) > 1 {
				t.Errorf("also = %v", f.Also)
			}
		}
	}
	if lived != 45 {
		t.Errorf("deduped Stryker survivors = %d, want 45", lived)
	}
	md := readFile(t, filepath.Join(out, "crossref.md"))
	if !strings.Contains(md, "WARNING: report was produced with bail") {
		t.Error("crossref must warn about the bail-limited report")
	}
	if !strings.Contains(md, "## 4. Slowest tests") || !strings.Contains(md, "TestAutoDownloadStagesTheAppWhenTheShellAppearsLater") {
		t.Error("slowest section missing the 10s test")
	}
	if _, err := os.Stat(filepath.Join(out, "stryker-tests.tsv")); err != nil {
		t.Error(err)
	}
}

func TestManifestResolvesRelativeToItself(t *testing.T) {
	dir := t.TempDir()
	m := filepath.Join(dir, "m.txt")
	abs, _ := filepath.Abs(td("repo/foo-gremlins.json"))
	cov, _ := filepath.Abs(td("repo/foo-cover.out"))
	if err := os.WriteFile(filepath.Join(dir, "g.json"), []byte(readFile(t, abs)), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "# inputs\n\ngremlins ./pkg/foo=g.json\ngocover " + cov + "\n"
	if err := os.WriteFile(m, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runCLI(t, "--root", "testdata/repo", "--module", "example.test/m", "--manifest", m)
	if n := countKind(readFindings(t, out), "mutant_lived"); n != 3 {
		t.Errorf("manifest-driven run found %d lived mutants, want 3", n)
	}
	if err := os.WriteFile(m, []byte("nonsense line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mainErr([]string{"--out", t.TempDir(), "--root", "testdata/repo", "--module", "x", "--manifest", m}); err == nil {
		t.Error("a malformed manifest line must be an error")
	}
}

func TestOutIsRequired(t *testing.T) {
	if err := mainErr(nil); err == nil || !strings.Contains(err.Error(), "--out") {
		t.Errorf("err = %v", err)
	}
}

// Maps and parallel tools make output order easy to get wrong; two runs over
// the same inputs must be byte-identical.
func TestOutputIsDeterministic(t *testing.T) {
	args := []string{"--root", "testdata/repo", "--module", "example.test/m",
		"--stryker", td("stryker-nobail.json"), "--stryker", td("stryker-bail.json"),
		"--gocover", td("repo/foo-cover.out"), "--gotestsum", td("gotestsum.jsonl")}
	a, b := runCLI(t, args...), runCLI(t, args...)
	for _, name := range []string{"findings.jsonl", "files.tsv", "crossref.md", "stryker-tests.tsv"} {
		if readFile(t, filepath.Join(a, name)) != readFile(t, filepath.Join(b, name)) {
			t.Errorf("%s differs between identical runs", name)
		}
	}
}
