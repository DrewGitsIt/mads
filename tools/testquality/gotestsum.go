package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// testResult is one finished test (or subtest) from a gotestsum --jsonfile.
type testResult struct {
	Pkg     string // repo-relative package dir
	Test    string
	Action  string // pass | fail | skip
	Elapsed float64
	Leaf    bool // has no subtests; parents' elapsed includes their children
	Raw     Raw
}

// parseGotestsum reads the test2json event stream (one JSON object per line).
// module is stripped from import paths to get repo-relative package dirs.
func parseGotestsum(r io.Reader, module, input string) ([]testResult, error) {
	var out []testResult
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	n := 0
	for sc.Scan() {
		n++
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var e struct {
			Action  string
			Package string
			Test    string
			Elapsed float64
		}
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("gotestsum %s:%d: %w", input, n, err)
		}
		if e.Test == "" || (e.Action != "pass" && e.Action != "fail" && e.Action != "skip") {
			continue
		}
		pkg := strings.TrimPrefix(strings.TrimPrefix(e.Package, module), "/")
		if pkg == "" {
			pkg = "."
		}
		out = append(out, testResult{Pkg: pkg, Test: e.Test, Action: e.Action, Elapsed: e.Elapsed, Raw: Raw{Input: input, Line: n}})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	parents := map[string]bool{}
	for _, t := range out {
		if i := strings.LastIndex(t.Test, "/"); i > 0 {
			parents[t.Pkg+"\x00"+t.Test[:i]] = true
		}
	}
	for i := range out {
		out[i].Leaf = !parents[out[i].Pkg+"\x00"+out[i].Test]
	}
	return out, nil
}

// slowest returns the n slowest leaf tests, slowest first.
func slowest(ts []testResult, n int) []testResult {
	var leaves []testResult
	for _, t := range ts {
		if t.Leaf && t.Action != "skip" {
			leaves = append(leaves, t)
		}
	}
	sort.SliceStable(leaves, func(i, j int) bool { return leaves[i].Elapsed > leaves[j].Elapsed })
	if len(leaves) > n {
		leaves = leaves[:n]
	}
	return leaves
}

// testFindings emits slow_test for leaf tests at or over slowSec and
// test_failed for any failure.
func testFindings(ts []testResult, src *goSrc, slowSec float64) []Finding {
	var out []Finding
	for _, t := range ts {
		kind := ""
		switch {
		case t.Action == "fail":
			kind = "test_failed"
		case t.Leaf && t.Action == "pass" && t.Elapsed >= slowSec:
			kind = "slow_test"
		default:
			continue
		}
		f := Finding{
			Tool: "gotestsum", Kind: kind, Path: t.Pkg, Symbol: t.Test, Status: t.Action,
			Detail: fmt.Sprintf("%s took %.3fs in package %s", t.Test, t.Elapsed, t.Pkg), Raw: t.Raw,
		}
		top, _, _ := strings.Cut(t.Test, "/")
		if loc, ok := src.testFunc(t.Pkg, top); ok {
			f.Path, f.Line, f.EndLine = loc.Path, loc.Line, loc.Line
			if fn, ok := src.enclosing(loc.Path, loc.Line); ok {
				f.EndLine = fn.EndLine
			}
		}
		out = append(out, f)
	}
	return out
}
