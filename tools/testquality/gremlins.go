package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// gremlinsMutant is one mutation from `gremlins unleash <pkgdir> -o x.json`.
// The JSON names files relative to the package directory only, so Path is
// resolved with the package dir the input was given together with.
type gremlinsMutant struct {
	Path   string // repo-relative
	Line   int
	Col    int
	Type   string
	Status string
	Raw    Raw
	Diff   []string // "-..."/"+..." lines, from the text run, when present
}

type gremlinsJSON struct {
	Files []struct {
		FileName  string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	} `json:"files"`
}

func parseGremlinsJSON(r io.Reader, pkgDir, input string) ([]gremlinsMutant, error) {
	var g gremlinsJSON
	if err := json.NewDecoder(r).Decode(&g); err != nil {
		return nil, fmt.Errorf("gremlins json %s: %w", input, err)
	}
	var out []gremlinsMutant
	for fi, f := range g.Files {
		for mi, m := range f.Mutations {
			out = append(out, gremlinsMutant{
				Path: path.Join(pkgDir, f.FileName), Line: m.Line, Col: m.Column,
				Type: m.Type, Status: m.Status,
				Raw: Raw{Input: input, Ptr: fmt.Sprintf("/files/%d/mutations/%d", fi, mi)},
			})
		}
	}
	return out, nil
}

// textMutant is one mutant line of the gremlins text report plus, for
// statuses selected by --output-diff-statuses, its diff.
type textMutant struct {
	Status string
	Type   string
	File   string // relative to the package dir
	Line   int
	Col    int
	Diff   []string
	Raw    Raw
}

var gremlinsHeader = regexp.MustCompile(`^\s*(KILLED|LIVED|NOT COVERED|TIMED OUT|NOT VIABLE|SKIPPED|RUNNABLE) ([A-Z_]+) at (.+):(\d+):(\d+)$`)

// parseGremlinsText reads the text run. After a status line, indented
// non-status lines are the mutant's source diff; only the -/+ lines are kept.
func parseGremlinsText(r io.Reader, input string) ([]textMutant, error) {
	var out []textMutant
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	cur := -1
	for sc.Scan() {
		n++
		line := sc.Text()
		if m := gremlinsHeader.FindStringSubmatch(line); m != nil {
			l, _ := strconv.Atoi(m[4])
			c, _ := strconv.Atoi(m[5])
			out = append(out, textMutant{Status: m[1], Type: m[2], File: m[3], Line: l, Col: c, Raw: Raw{Input: input, Line: n}})
			cur = len(out) - 1
			continue
		}
		if line == "" || strings.HasPrefix(line, "Mutation testing completed") {
			cur = -1
			continue
		}
		if cur < 0 {
			continue
		}
		// Diff lines are indented by 7 spaces, then ' ', '-' or '+'.
		body := strings.TrimPrefix(line, strings.Repeat(" ", 7))
		if body != "" && (body[0] == '-' || body[0] == '+') {
			out[cur].Diff = append(out[cur].Diff, strings.TrimRight(body, " \t"))
		}
	}
	return out, sc.Err()
}

// attachDiffs copies text-run diffs onto JSON mutants of the same package by
// (file basename-relative path, line, column, mutator type).
func attachDiffs(muts []gremlinsMutant, pkgDir string, text []textMutant) {
	type key struct {
		p    string
		l, c int
		t    string
	}
	idx := map[key][]string{}
	for _, t := range text {
		if len(t.Diff) > 0 {
			idx[key{path.Join(pkgDir, t.File), t.Line, t.Col, t.Type}] = t.Diff
		}
	}
	for i := range muts {
		m := &muts[i]
		m.Diff = idx[key{m.Path, m.Line, m.Col, m.Type}]
	}
}

func gremlinsFindings(muts []gremlinsMutant, src *goSrc) []Finding {
	var out []Finding
	for _, m := range muts {
		var kind string
		switch m.Status {
		case "LIVED":
			kind = "mutant_lived"
		case "NOT COVERED":
			kind = "mutant_no_coverage"
		default:
			continue
		}
		f := Finding{
			Tool: "gremlins", Kind: kind, Path: m.Path, Line: m.Line, EndLine: m.Line,
			Status: m.Status, Raw: m.Raw, Col: m.Col, Mutator: m.Type,
			Detail: fmt.Sprintf("%s at %d:%d", m.Type, m.Line, m.Col),
		}
		if fn, ok := src.enclosing(m.Path, m.Line); ok {
			f.Symbol = fn.Name
		}
		if len(m.Diff) > 0 {
			f.Detail += "; " + strings.Join(m.Diff, " | ")
		}
		out = append(out, f)
	}
	return out
}
