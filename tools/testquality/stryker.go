package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

type strykerPos struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type strykerMutant struct {
	ID          string   `json:"id"`
	MutatorName string   `json:"mutatorName"`
	Replacement string   `json:"replacement"`
	Status      string   `json:"status"`
	CoveredBy   []string `json:"coveredBy"`
	KilledBy    []string `json:"killedBy"`
	Location    struct {
		Start strykerPos `json:"start"`
		End   strykerPos `json:"end"`
	} `json:"location"`
}

type strykerReport struct {
	Config struct {
		DisableBail bool `json:"disableBail"`
	} `json:"config"`
	Files map[string]struct {
		Mutants []strykerMutant `json:"mutants"`
	} `json:"files"`
	TestFiles map[string]struct {
		Tests []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Location struct {
				Start strykerPos `json:"start"`
			} `json:"location"`
		} `json:"tests"`
	} `json:"testFiles"`
}

// tsMutant is a Stryker mutant with its repo-relative path.
type tsMutant struct {
	Path        string
	ID          string
	Mutator     string
	Replacement string
	Status      string
	Line, Col   int
	EndLine     int
	CoveredBy   []string // test names
	Raw         Raw
}

// testStat is one Stryker test's kill record.
type testStat struct {
	File    string // repo-relative test file
	Name    string
	Line    int
	Kills   int // mutants this test killed (alone or with others)
	Unique  int // mutants killed by this test and no other
	Touched int // mutants this test covered or killed
	Raw     Raw
}

type strykerResult struct {
	Mutants []tsMutant
	Tests   []testStat
	// BailLimited is set when the run kept Stryker's default of stopping a
	// mutant at its first failing test: killedBy then names only that first
	// killer, so "unique kills" are really "first kills" and any test that
	// merely runs later looks useless. Rerun with disableBail: true.
	BailLimited bool
}

const bailNote = "report was produced with bail (disableBail false): killedBy lists only the first killer, so zero unique kills is NOT evidence; rerun Stryker with disableBail: true"

func jsonPtrEscape(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}

// parseStryker reads a mutation-testing-report-schema JSON. Paths in the
// report are relative to the project root (ui/ here); uiDir is prepended.
func parseStryker(r io.Reader, uiDir, input string) (*strykerResult, error) {
	var rep strykerReport
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, fmt.Errorf("stryker %s: %w", input, err)
	}
	type tinfo struct {
		file, name, ptr string
		line            int
	}
	tests := map[string]tinfo{}
	for tf, v := range rep.TestFiles {
		for i, t := range v.Tests {
			tests[t.ID] = tinfo{path.Join(uiDir, tf), t.Name, fmt.Sprintf("/testFiles/%s/tests/%d", jsonPtrEscape(tf), i), t.Location.Start.Line}
		}
	}
	stat := map[string]*testStat{}
	for id, t := range tests {
		stat[id] = &testStat{File: t.file, Name: t.name, Line: t.line, Raw: Raw{Input: input, Ptr: t.ptr}}
	}
	names := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if t, ok := tests[id]; ok {
				out = append(out, t.name)
			}
		}
		return out
	}
	res := &strykerResult{}
	multiKill, killed := false, false
	files := make([]string, 0, len(rep.Files))
	for f := range rep.Files {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		for i, m := range rep.Files[f].Mutants {
			res.Mutants = append(res.Mutants, tsMutant{
				Path: path.Join(uiDir, f), ID: m.ID, Mutator: m.MutatorName, Replacement: m.Replacement,
				Status: m.Status, Line: m.Location.Start.Line, Col: m.Location.Start.Column, EndLine: m.Location.End.Line,
				CoveredBy: names(m.CoveredBy),
				Raw:       Raw{Input: input, Ptr: fmt.Sprintf("/files/%s/mutants/%d", jsonPtrEscape(f), i)},
			})
			touched := map[string]bool{}
			for _, id := range m.CoveredBy {
				touched[id] = true
			}
			for _, id := range m.KilledBy {
				touched[id] = true
			}
			for id := range touched {
				if s := stat[id]; s != nil {
					s.Touched++
				}
			}
			killers := map[string]bool{}
			for _, id := range m.KilledBy {
				killers[id] = true
			}
			killed = killed || len(killers) > 0
			multiKill = multiKill || len(killers) > 1
			for id := range killers {
				if s := stat[id]; s != nil {
					s.Kills++
					if len(killers) == 1 {
						s.Unique++
					}
				}
			}
		}
	}
	ids := make([]string, 0, len(stat))
	for id := range stat {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := stat[ids[i]], stat[ids[j]]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Raw.Ptr < b.Raw.Ptr // parameterized tests share a line
	})
	for _, id := range ids {
		res.Tests = append(res.Tests, *stat[id])
	}
	res.BailLimited = !rep.Config.DisableBail && killed && !multiKill
	return res, nil
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func strykerFindings(res *strykerResult) []Finding {
	var out []Finding
	for _, m := range res.Mutants {
		var kind string
		switch m.Status {
		case "Survived":
			kind = "mutant_lived"
		case "NoCoverage":
			kind = "mutant_no_coverage"
		default:
			continue
		}
		d := fmt.Sprintf("%s -> %s", m.Mutator, clip(m.Replacement, 80))
		if len(m.CoveredBy) > 0 {
			shown := m.CoveredBy
			more := ""
			if len(shown) > 3 {
				more = fmt.Sprintf(" (+%d more)", len(shown)-3)
				shown = shown[:3]
			}
			d += "; covered by: " + clip(strings.Join(shown, " | "), 200) + more
		}
		out = append(out, Finding{
			Tool: "stryker", Kind: kind, Path: m.Path, Line: m.Line, EndLine: m.EndLine, Col: m.Col,
			Mutator: m.Mutator, Status: m.Status, Detail: d, Raw: m.Raw,
		})
	}
	for _, t := range res.Tests {
		if t.Unique > 0 {
			continue
		}
		status := fmt.Sprintf("kills=%d touched=%d", t.Kills, t.Touched)
		detail := fmt.Sprintf("0 unique kills; %d total kills; touches %d mutants", t.Kills, t.Touched)
		if res.BailLimited {
			status += " bail-limited"
			detail += "; WARNING: " + bailNote
		}
		out = append(out, Finding{
			Tool: "stryker", Kind: "test_no_unique_kills", Path: t.File, Line: t.Line, EndLine: t.Line,
			Symbol: t.Name, Status: status, Detail: detail, Raw: t.Raw,
		})
	}
	return out
}
