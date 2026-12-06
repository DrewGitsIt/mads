package main

import (
	"strings"
	"testing"
)

func updateFindings(t *testing.T) []Finding {
	t.Helper()
	ms, err := parseGremlinsJSON(open(t, "gremlins-update.json"), "pkg/update", "gremlins-update.json")
	if err != nil {
		t.Fatal(err)
	}
	return gremlinsFindings(ms, newGoSrc(repoRoot(t)))
}

// Hand-confirmed in the validation pass: the cumulative 1 GiB unpack cap at
// pkg/update/stage.go:347 is never exercised, so `>` -> `>=` LIVES.
func TestFactUpdateUnpackCapMutantLives(t *testing.T) {
	f := findOne(t, updateFindings(t), func(f Finding) bool {
		return f.Mutator == "CONDITIONALS_BOUNDARY" && f.Line == 347 && f.Col == 28
	})
	if f.Kind != "mutant_lived" || f.Status != "LIVED" {
		t.Errorf("kind/status = %s/%s, want mutant_lived/LIVED", f.Kind, f.Status)
	}
	if f.Path != "pkg/update/stage.go" {
		t.Errorf("path = %q, want the full repo path pkg/update/stage.go (JSON only has the basename)", f.Path)
	}
	if f.Symbol != "unpack" {
		t.Errorf("symbol = %q, want the enclosing function unpack", f.Symbol)
	}
	if f.Raw.Input != "gremlins-update.json" || !strings.HasPrefix(f.Raw.Ptr, "/files/") {
		t.Errorf("raw = %+v, want a JSON pointer into the input", f.Raw)
	}
}

// Hand-confirmed: Busy.Idle's `b.PipelineTasks == 0` -> `!= 0` lives (no test
// has Turns==0 with PipelineTasks!=0). The text run supplies the diff.
func TestFactUpctlBusyIdleLivesWithDiff(t *testing.T) {
	ms, err := parseGremlinsJSON(open(t, "gremlins-upctl.json"), "pkg/upctl", "gremlins-upctl.json")
	if err != nil {
		t.Fatal(err)
	}
	text, err := parseGremlinsText(open(t, "gremlins-upctl.txt"), "gremlins-upctl.txt")
	if err != nil {
		t.Fatal(err)
	}
	attachDiffs(ms, "pkg/upctl", text)
	fs := gremlinsFindings(ms, newGoSrc(repoRoot(t)))
	f := findOne(t, fs, func(f Finding) bool { return f.Path == "pkg/upctl/upctl.go" && f.Line == 69 && f.Status == "LIVED" })
	if f.Symbol != "Busy.Idle" {
		t.Errorf("symbol = %q, want Busy.Idle", f.Symbol)
	}
	if !strings.Contains(f.Detail, "+func (b Busy) Idle() bool") || !strings.Contains(f.Detail, "PipelineTasks != 0") {
		t.Errorf("detail lacks the mutant diff: %q", f.Detail)
	}
	if n := countKind(fs, "mutant_lived"); n != 4 {
		t.Errorf("upctl LIVED = %d, want 4 (go-report: 43 killed / 4 lived)", n)
	}
}

// app.go exists in both pkg/update and services/update/internal/api; the
// package dir an input comes with must keep them apart.
func TestFactBasenameAmbiguity(t *testing.T) {
	root := repoRoot(t)
	src := newGoSrc(root)
	var all []Finding
	for pkg, file := range map[string]string{"pkg/update": "gremlins-update.json", "services/update/internal/api": "gremlins-api.json"} {
		ms, err := parseGremlinsJSON(open(t, file), pkg, file)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, gremlinsFindings(ms, src)...)
	}
	paths := map[string]bool{}
	for _, f := range all {
		if strings.HasSuffix(f.Path, "/app.go") {
			paths[f.Path] = true
			if f.Symbol == "" {
				t.Errorf("%s:%d resolved to no function; the wrong package's app.go would explain it", f.Path, f.Line)
			}
		}
	}
	if !paths["pkg/update/app.go"] || !paths["services/update/internal/api/app.go"] || len(paths) != 2 {
		t.Errorf("app.go paths = %v, want exactly pkg/update/app.go and services/update/internal/api/app.go", paths)
	}
}

func TestGremlinsTextParsing(t *testing.T) {
	ms, err := parseGremlinsText(strings.NewReader(
		"Starting...\n"+
			"      KILLED CONDITIONALS_NEGATION at app.go:54:51\n"+
			"       LIVED CONDITIONALS_BOUNDARY at a/b.go:184:16\n"+
			"        \tif x {\n"+
			"       -\tif n > 0 {\n"+
			"       +\tif n >= 0 {\n"+
			"        \t}\n"+
			" NOT COVERED ARITHMETIC_BASE at app.go:211:9\n"+
			"   TIMED OUT CONDITIONALS_NEGATION at stage.go:385:29\n"+
			"\nMutation testing completed in 1 seconds\n"), "x.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 4 {
		t.Fatalf("parsed %d mutants, want 4: %+v", len(ms), ms)
	}
	if ms[1].File != "a/b.go" || ms[1].Line != 184 || ms[1].Col != 16 || ms[1].Status != "LIVED" {
		t.Errorf("lived header = %+v", ms[1])
	}
	if got := strings.Join(ms[1].Diff, "|"); got != "-\tif n > 0 {|+\tif n >= 0 {" {
		t.Errorf("diff = %q", got)
	}
	if ms[2].Status != "NOT COVERED" || ms[3].Status != "TIMED OUT" || ms[3].Raw.Line != 9 {
		t.Errorf("statuses/raw wrong: %+v %+v", ms[2], ms[3])
	}
}

func TestGremlinsOnlyLivedAndUncoveredBecomeFindings(t *testing.T) {
	fs := updateFindings(t)
	for _, f := range fs {
		if f.Kind != "mutant_lived" && f.Kind != "mutant_no_coverage" {
			t.Errorf("unexpected kind %s", f.Kind)
		}
	}
	if countKind(fs, "mutant_no_coverage") == 0 || countKind(fs, "mutant_lived") == 0 {
		t.Errorf("fixture should yield both kinds, got %d lived / %d uncovered", countKind(fs, "mutant_lived"), countKind(fs, "mutant_no_coverage"))
	}
}

func countKind(fs []Finding, kind string) int {
	n := 0
	for _, f := range fs {
		if f.Kind == kind {
			n++
		}
	}
	return n
}
