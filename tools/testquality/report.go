package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func writeOutputs(c *config, r *results) error {
	if err := writeFile(filepath.Join(c.Out, "findings.jsonl"), func(w *strings.Builder) error { return writeJSONL(w, r.Findings) }); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(c.Out, "files.tsv"), func(w *strings.Builder) error { return writeFilesTSV(w, c, r) }); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(c.Out, "crossref.md"), func(w *strings.Builder) error { return writeCrossref(w, c, r) }); err != nil {
		return err
	}
	if len(r.Stryker) > 0 {
		return writeFile(filepath.Join(c.Out, "stryker-tests.tsv"), func(w *strings.Builder) error { return writeStrykerTests(w, r) })
	}
	return nil
}

// writeFile renders into memory (writes to a strings.Builder cannot fail) and
// stores the result in one call.
func writeFile(name string, fn func(*strings.Builder) error) error {
	var sb strings.Builder
	if err := fn(&sb); err != nil {
		return err
	}
	return os.WriteFile(name, []byte(sb.String()), 0o644)
}

// fileRow is one line of files.tsv.
type fileRow struct {
	Path          string
	Cov           float64 // -1 = no coverage data
	Lived, NoCov  int
	Unreachable   int
	UnusedExports int
	UnusedFile    int
	OrderDep      int
	Other         int
	Helper        bool // Go test-helper package: listed, never ranked above real code
	orderTests    map[string]bool
}

func (f *fileRow) score() float64 {
	// UnusedExports is deliberately not scored: it is a cleanup list, kept in its own column.
	s := 3*float64(f.Lived) + float64(f.NoCov) + 3*float64(f.Unreachable) +
		5*float64(f.UnusedFile) + 3*float64(f.OrderDep) + 0.25*float64(f.Other)
	if f.Cov >= 0 {
		s += (100 - f.Cov) / 10
	}
	return s
}

func buildRows(c *config, r *results) []*fileRow {
	rows := map[string]*fileRow{}
	row := func(p string) *fileRow {
		if rows[p] == nil {
			rows[p] = &fileRow{Path: p, Cov: -1, Helper: r.Policy.helperGo(p), orderTests: map[string]bool{}}
		}
		return rows[p]
	}
	for _, f := range r.Findings {
		p := f.Path
		switch f.Kind {
		case "mutant_lived":
			row(p).Lived++
		case "mutant_no_coverage":
			row(p).NoCov++
		case "unreachable_func":
			row(p).Unreachable++
		case "unused_export", "unused_type":
			row(p).UnusedExports++
		case "unused_file":
			row(p).UnusedFile++
		case "order_dependent":
			if src := sourceFor(c.Root, p); src != "" {
				p = src
			}
			row(p).orderTests[f.Path+"::"+f.Symbol] = true
		default:
			row(p).Other++
		}
	}
	for _, file := range r.Cover.sortedFiles() {
		if cov, tot := r.Cover.lineStats(file); tot > 0 {
			if fr, ok := rows[file]; ok {
				fr.Cov = 100 * float64(cov) / float64(tot)
			}
		}
	}
	for _, v := range r.VCov {
		if fr, ok := rows[v.Path]; ok && v.Lines > 0 && !r.Policy.excluded(v.Path) {
			fr.Cov = v.Pct
		}
	}
	out := make([]*fileRow, 0, len(rows))
	for _, fr := range rows {
		fr.OrderDep = len(fr.orderTests)
		out = append(out, fr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Helper != out[j].Helper {
			return !out[i].Helper
		}
		if si, sj := out[i].score(), out[j].score(); si != sj {
			return si > sj
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func writeFilesTSV(w *strings.Builder, c *config, r *results) error {
	fmt.Fprintln(w, "path\tline_cov_pct\tlived\tno_coverage\tunreachable_funcs\tunused_exports\tunused_file\torder_dependent\tother\thelper\tscore")
	for _, f := range buildRows(c, r) {
		cov := "-"
		if f.Cov >= 0 {
			cov = fmt.Sprintf("%.1f", f.Cov)
		}
		helper := "-"
		if f.Helper {
			helper = "helper"
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%.2f\n",
			f.Path, cov, f.Lived, f.NoCov, f.Unreachable, f.UnusedExports, f.UnusedFile, f.OrderDep, f.Other, helper, f.score())
	}
	return nil
}

func writeStrykerTests(w *strings.Builder, r *results) error {
	fmt.Fprintln(w, "test_file\tline\ttest\tkills\tunique_kills\ttouched_mutants\traw")
	for _, in := range r.Stryker {
		for _, t := range in.Res.Tests {
			fmt.Fprintf(w, "%s\t%d\t%s\t%d\t%d\t%d\t%s\n", t.File, t.Line, t.Name, t.Kills, t.Unique, t.Touched, t.Raw)
		}
	}
	return nil
}

// ---- crossref.md ----

func (r *results) deadAt(p string, line int) (deadFunc, Finding, bool) {
	for _, f := range r.Findings {
		if f.Kind == "unreachable_func" && f.Path == p && line >= f.Line && line <= f.EndLine {
			for _, d := range r.Dead {
				if d.Path == p && d.Line == f.Line && d.Name == f.Symbol {
					return d, f, true
				}
			}
		}
	}
	return deadFunc{}, Finding{}, false
}

func loc(f Finding) string {
	if f.Line == 0 {
		return f.Path
	}
	return fmt.Sprintf("%s:%d", f.Path, f.Line)
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func rawList(f Finding) string {
	s := "`" + f.Raw.String() + "`"
	for _, a := range f.Also {
		s += ", `" + a.String() + "`"
	}
	return s
}

type mutVerdict struct {
	F        Finding
	Verdict  string
	Evidence string
}

func (r *results) classifyMutants() (needs, noAssert, unknown []mutVerdict) {
	for _, f := range r.Findings {
		if f.Kind != "mutant_lived" && f.Kind != "mutant_no_coverage" {
			continue
		}
		if _, _, ok := r.deadAt(f.Path, f.Line); ok {
			continue // listed once, in section 2
		}
		switch f.Tool {
		case "stryker":
			if f.Kind == "mutant_no_coverage" {
				needs = append(needs, mutVerdict{f, "needs a test", "Stryker status NoCoverage: no test executes this code"})
			} else {
				noAssert = append(noAssert, mutVerdict{f, "test exists but does not assert", "Stryker status Survived: tests ran this code and none failed"})
			}
		default: // gremlins
			st, rawCov := coverVerdictOf(r.Cover, f)
			ev := fmt.Sprintf("gremlins %s", f.Status)
			if rawCov.Input != "" {
				ev += fmt.Sprintf("; coverprofile says %s (`%s`)", st, rawCov)
			} else if r.Cover.has(f.Path) {
				ev += "; coverprofile has no block at this position"
			} else {
				ev += "; no coverprofile covers this file"
			}
			switch {
			case f.Kind == "mutant_no_coverage":
				needs = append(needs, mutVerdict{f, "needs a test", ev})
			case st == covCovered:
				noAssert = append(noAssert, mutVerdict{f, "test exists but does not assert", ev})
			case st == covUncovered:
				needs = append(needs, mutVerdict{f, "needs a test (LIVED yet profile shows no test running it; profile may be from a different run)", ev})
			default:
				unknown = append(unknown, mutVerdict{f, "cannot tell: no coverage evidence for this position", ev})
			}
		}
	}
	return
}

func coverVerdictOf(c *goCover, f Finding) (coverState, Raw) {
	if !c.has(f.Path) {
		return covUnknown, Raw{}
	}
	return c.at(f.Path, f.Line, f.Col)
}

func writeMutTable(w *strings.Builder, vs []mutVerdict) {
	if len(vs) == 0 {
		fmt.Fprintln(w, "_none_")
		fmt.Fprintln(w)
		return
	}
	fmt.Fprintln(w, "| location | in | mutant | verdict | evidence | raw |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|")
	for _, v := range vs {
		fmt.Fprintf(w, "| `%s` | %s | %s | %s | %s | %s |\n", loc(v.F), cell(orDash(v.F.Symbol)), cell(v.F.Detail), cell(v.Verdict), cell(v.Evidence), rawList(v.F))
	}
	fmt.Fprintln(w)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func writeCrossref(w *strings.Builder, c *config, r *results) error {
	fmt.Fprintln(w, "# Test-quality cross-reference")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Generated by tools/testquality from saved tool output. Every row carries a `raw` pointer to the original record "+
		"(`file#/json/pointer` for JSON inputs, `file:line` for text/JSONL).")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Inputs:")
	for _, in := range r.Inputs {
		fmt.Fprintf(w, "- %s\n", in)
	}
	fmt.Fprintln(w)

	needs, noAssert, unknown := r.classifyMutants()
	fmt.Fprintln(w, "## 1. Surviving mutants against coverage")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Go: gremlins LIVED/NOT COVERED joined to the coverage profile at the mutant's line and column. "+
		"TS: Stryker NoCoverage vs Survived.")
	fmt.Fprintln(w)
	roll := r.rollupNeeds(needs, noAssert)
	fmt.Fprintf(w, "### 1a. Needs a test (%d mutants in %d functions)\n\n", len(needs), len(roll))
	fmt.Fprintln(w, "One row per function, most mutants first. Mutants inside functions deadcode reports are not listed here (see section 2).")
	fmt.Fprintln(w)
	writeRollup(w, roll)
	fmt.Fprintf(w, "### 1b. A test exists but does not assert (%d)\n\n", len(noAssert))
	writeMutTable(w, noAssert)
	fmt.Fprintf(w, "### 1c. Cannot tell (%d)\n\n", len(unknown))
	writeMutTable(w, unknown)

	fmt.Fprintln(w, "## 2. Mutants inside unreachable functions: delete the code, do not add a test")
	fmt.Fprintln(w)
	var inDead []mutVerdict
	for _, f := range r.Findings {
		if f.Kind != "mutant_lived" && f.Kind != "mutant_no_coverage" {
			continue
		}
		if d, df, ok := r.deadAt(f.Path, f.Line); ok {
			inDead = append(inDead, mutVerdict{f, "delete code, don't add a test",
				fmt.Sprintf("deadcode: unreachable func %s at %s:%d-%d (`%s`)", d.Name, df.Path, df.Line, df.EndLine, d.Raw)})
		}
	}
	if len(inDead) == 0 {
		fmt.Fprintf(w, "_none: %d unreachable funcs, none overlapping a lived/uncovered mutant (mutation runs cover only the packages they were given)._\n\n", len(r.Dead))
	} else {
		writeMutTable(w, inDead)
	}

	fmt.Fprintln(w, "## 3. Stryker tests that catch nothing on their own")
	fmt.Fprintln(w)
	if len(r.Stryker) == 0 {
		fmt.Fprintln(w, "_no Stryker input_")
		fmt.Fprintln(w)
	}
	for _, in := range r.Stryker {
		writeZeroUnique(w, in)
	}

	fmt.Fprintf(w, "## 4. Slowest tests (top %d leaf tests)\n\n", c.SlowN)
	fmt.Fprintln(w, "### 4a. Go (gotestsum)")
	fmt.Fprintln(w)
	sl := slowest(r.Tests, c.SlowN)
	if len(sl) == 0 {
		fmt.Fprintln(w, "_no gotestsum input_")
		fmt.Fprintln(w)
	} else {
		fmt.Fprintln(w, "| # | elapsed | package | test | defined at | raw |")
		fmt.Fprintln(w, "|---|---|---|---|---|---|")
		for i, t := range sl {
			at := "-"
			top, _, _ := strings.Cut(t.Test, "/")
			if l, ok := r.Src.testFunc(t.Pkg, top); ok {
				at = fmt.Sprintf("%s:%d", l.Path, l.Line)
			}
			fmt.Fprintf(w, "| %d | %.3fs | `%s` | %s | `%s` | `%s` |\n", i+1, t.Elapsed, t.Pkg, cell(t.Test), at, t.Raw)
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintln(w, "### 4b. UI (vitest --reporter=json)")
	fmt.Fprintln(w)
	if len(r.VTimings) == 0 {
		fmt.Fprintln(w, "_no vitest-json input_")
		fmt.Fprintln(w)
	} else {
		fmt.Fprintln(w, "| # | elapsed | test file | test | raw |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for i, t := range slowestVitest(r.VTimings, c.SlowN) {
			fmt.Fprintf(w, "| %d | %.3fs | `%s` | %s | `%s` |\n", i+1, t.T.Seconds, t.File, cell(t.T.Name), t.T.Raw)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "Per-file total (sum of test durations; top %d of %d files):\n\n", min(c.SlowN, len(r.VTimings)), len(r.VTimings))
		fmt.Fprintln(w, "| # | total | tests | test file | raw |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for i, f := range slowestVitestFiles(r.VTimings, c.SlowN) {
			fmt.Fprintf(w, "| %d | %.3fs | %d | `%s` | `%s` |\n", i+1, f.Total, len(f.Tests), f.Path, f.Raw)
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintln(w, "## 5. Order-dependent tests (vitest shuffle)")
	fmt.Fprintln(w)
	if len(r.Shuffle) == 0 {
		fmt.Fprintln(w, "_no shuffle input_")
	} else {
		fmt.Fprintln(w, "| test file | test | seed | first message | raw |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for _, f := range r.Shuffle {
			fmt.Fprintf(w, "| `%s` | %s | %s | %s | `%s` |\n", f.File, cell(f.Test), f.Seed, cell(clip(orDash(f.Message), 120)), f.Raw)
		}
	}
	fmt.Fprintln(w)
	return nil
}

func writeZeroUnique(w *strings.Builder, in strykerInput) {
	var cand, scope []testStat
	total := 0
	for _, t := range in.Res.Tests {
		total++
		if t.Unique > 0 {
			continue
		}
		if t.Touched > 0 {
			cand = append(cand, t)
		} else {
			scope = append(scope, t)
		}
	}
	fmt.Fprintf(w, "### `%s`: %d tests, %d with zero unique kills\n\n", in.Input, total, len(cand)+len(scope))
	fmt.Fprintln(w, "Unique kill = a mutant killed by exactly this test and no other. Counts are relative to the files mutated in this run.")
	fmt.Fprintln(w)
	if in.Res.BailLimited {
		fmt.Fprintln(w, "**WARNING: "+bailNote+".** The lists below are not deletion evidence.")
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "Deletion candidates: tests that run mutated code but kill nothing alone (%d).\n\n", len(cand))
	if len(cand) > 0 {
		fmt.Fprintln(w, "| test file | test | total kills | mutants touched | raw |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for _, t := range cand {
			fmt.Fprintf(w, "| `%s:%d` | %s | %d | %d | `%s` |\n", t.File, t.Line, cell(t.Name), t.Kills, t.Touched, t.Raw)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "Out of scope: tests that touch no mutated code in this run, so this report says nothing about them (%d).\n\n", len(scope))
	if len(scope) > 0 {
		for _, t := range scope {
			fmt.Fprintf(w, "- `%s:%d` %s (`%s`)\n", t.File, t.Line, cell(t.Name), t.Raw)
		}
		fmt.Fprintln(w)
	}
}
