package main

import (
	"fmt"
	"sort"
	"strings"
)

// funcRollup is section 1a for one function: how many mutants need a test,
// how much of the function the coverage profile says runs, and whether the
// function ALSO has lived mutants on covered lines (the partially tested case
// worth reading mutant by mutant).
type funcRollup struct {
	Path, Name   string
	Line         int
	NoCoverage   int // gremlins NOT COVERED / Stryker NoCoverage
	LivedUncov   int // LIVED but the profile shows no test running that position
	LivedCovered int // LIVED on a covered position (section 1b), same function
	Cov          string
	Muts         []mutVerdict
}

func (f *funcRollup) total() int { return f.NoCoverage + f.LivedUncov }

// fnOf names the function a mutant sits in. Go mutants resolve through the
// source; others (Stryker) fall back to the finding's own symbol, else the
// file as a whole.
func (r *results) fnOf(f Finding) (key, name string, line int, fn funcInfo, ok bool) {
	if fn, ok := r.Src.enclosing(f.Path, f.Line); ok {
		return fmt.Sprintf("%s\x00%d", f.Path, fn.StartLine), fn.Name, fn.StartLine, fn, true
	}
	name = f.Symbol
	if name == "" {
		name = "(file level)"
	}
	return f.Path + "\x00" + name, name, 0, funcInfo{}, false
}

// rollupNeeds groups the "needs a test" mutants per function. lived is the
// 1b list, used only to count lived mutants on covered lines per function.
func (r *results) rollupNeeds(needs, lived []mutVerdict) []*funcRollup {
	byKey := map[string]*funcRollup{}
	var order []*funcRollup
	get := func(f Finding) *funcRollup {
		key, name, line, fn, ok := r.fnOf(f)
		if fr := byKey[key]; fr != nil {
			return fr
		}
		fr := &funcRollup{Path: f.Path, Name: name, Line: line, Cov: "-"}
		if ok {
			if cv, st, _ := r.Cover.funcStats(f.Path, fn); st > 0 {
				fr.Cov = fmt.Sprintf("%.0f%% (%d/%d stmts)", 100*float64(cv)/float64(st), cv, st)
			}
		}
		byKey[key] = fr
		order = append(order, fr)
		return fr
	}
	for _, v := range needs {
		fr := get(v.F)
		if v.F.Kind == "mutant_no_coverage" {
			fr.NoCoverage++
		} else {
			fr.LivedUncov++
		}
		fr.Muts = append(fr.Muts, v)
	}
	for _, v := range lived {
		key, _, _, _, _ := r.fnOf(v.F)
		if fr := byKey[key]; fr != nil {
			fr.LivedCovered++
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.total() != b.total() {
			return a.total() > b.total()
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Line < b.Line
	})
	return order
}

func writeRollup(w *strings.Builder, rows []*funcRollup) {
	p := func(format string, a ...any) { fmt.Fprintf(w, format, a...) }
	if len(rows) == 0 {
		p("_none_\n\n")
		return
	}
	p("| function | mutants needing a test | not covered | lived, line uncovered | lived on covered lines (1b) | function coverage |\n")
	p("|---|---|---|---|---|---|\n")
	detail := 0
	for _, fr := range rows {
		at := fr.Path
		if fr.Line > 0 {
			at = fmt.Sprintf("%s:%d", fr.Path, fr.Line)
		}
		p("| `%s` %s | %d | %d | %d | %d | %s |\n", at, cell(fr.Name), fr.total(), fr.NoCoverage, fr.LivedUncov, fr.LivedCovered, fr.Cov)
		if fr.LivedCovered > 0 {
			detail += len(fr.Muts)
		}
	}
	p("\n")
	if detail == 0 {
		p("No function here also has lived mutants on covered lines, so no per-mutant list follows.\n\n")
		return
	}
	p("Per-mutant detail, only for functions that ALSO have lived mutants on covered lines (partly tested: the interesting case; %d mutants):\n\n", detail)
	var keep []mutVerdict
	for _, fr := range rows {
		if fr.LivedCovered > 0 {
			keep = append(keep, fr.Muts...)
		}
	}
	writeMutTable(w, keep)
}
