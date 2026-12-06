package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// vitestTest is one test of a `vitest --reporter=json` report.
type vitestTest struct {
	Name    string // full name: describe titles + test title
	Status  string
	Seconds float64
	Raw     Raw
}

// vitestFile is one test file of that report with its tests.
type vitestFile struct {
	Path  string // repo-relative
	Total float64
	Tests []vitestTest
	Raw   Raw
}

// parseVitestJSON reads vitest's json reporter. File names are absolute paths
// from whatever checkout produced them, so the ui/ root is found like for
// coverage-summary.json (common prefix, or --vitest-root).
func parseVitestJSON(r io.Reader, uiDir, vitestRoot, input string) ([]vitestFile, error) {
	var rep struct {
		TestResults []struct {
			Name             string `json:"name"`
			AssertionResults []struct {
				FullName string   `json:"fullName"`
				Status   string   `json:"status"`
				Duration *float64 `json:"duration"`
			} `json:"assertionResults"`
		} `json:"testResults"`
	}
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, fmt.Errorf("vitest json %s: %w", input, err)
	}
	var abs []string
	for _, tr := range rep.TestResults {
		abs = append(abs, filepath.ToSlash(tr.Name))
	}
	root := vitestRoot
	if root == "" {
		root = commonDirPrefix(abs, path.Base(uiDir))
	}
	root = strings.TrimSuffix(filepath.ToSlash(root), "/")
	var out []vitestFile
	for i, tr := range rep.TestResults {
		rel := strings.TrimPrefix(strings.TrimPrefix(abs[i], root), "/")
		vf := vitestFile{Path: path.Join(uiDir, rel), Raw: Raw{Input: input, Ptr: fmt.Sprintf("/testResults/%d", i)}}
		for j, a := range tr.AssertionResults {
			if a.Duration == nil {
				continue
			}
			sec := *a.Duration / 1000
			vf.Total += sec
			vf.Tests = append(vf.Tests, vitestTest{
				Name: a.FullName, Status: a.Status, Seconds: sec,
				Raw: Raw{Input: input, Ptr: fmt.Sprintf("/testResults/%d/assertionResults/%d", i, j)},
			})
		}
		out = append(out, vf)
	}
	return out, nil
}

// vitestSlowFindings emits slow_test for passing tests at or over slowSec.
func vitestSlowFindings(fs []vitestFile, slowSec float64) []Finding {
	var out []Finding
	for _, f := range fs {
		for _, t := range f.Tests {
			if t.Status != "passed" || t.Seconds < slowSec {
				continue
			}
			out = append(out, Finding{
				Tool: "vitest", Kind: "slow_test", Path: f.Path, Symbol: t.Name, Status: t.Status,
				Detail: fmt.Sprintf("%s took %.3fs in %s", t.Name, t.Seconds, f.Path), Raw: t.Raw,
			})
		}
	}
	return out
}

// uiTest is a vitest test with the file it lives in.
type uiTest struct {
	File string
	T    vitestTest
}

// slowestVitest returns the n slowest tests, slowest first.
func slowestVitest(fs []vitestFile, n int) []uiTest {
	var all []uiTest
	for _, f := range fs {
		for _, t := range f.Tests {
			if t.Status == "passed" || t.Status == "failed" {
				all = append(all, uiTest{f.Path, t})
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].T.Seconds > all[j].T.Seconds })
	if len(all) > n {
		all = all[:n]
	}
	return all
}

// slowestVitestFiles returns the n files with the largest summed test time.
func slowestVitestFiles(fs []vitestFile, n int) []vitestFile {
	out := append([]vitestFile(nil), fs...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Total > out[j].Total })
	if len(out) > n {
		out = out[:n]
	}
	return out
}
