package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// block is one coverage-profile record. Blocks with the same extent from
// several profiles are merged (counts added).
type block struct {
	SL, SC, EL, EC int
	Stmts, Count   int
	Src            Raw // first profile record for this extent
}

type blockKey struct{ sl, sc, el, ec int }

// goCover is the merged coverage of one or more `-coverprofile` files, keyed
// by repo-relative file.
type goCover struct {
	files map[string]map[blockKey]*block
}

func newGoCover() *goCover { return &goCover{files: map[string]map[blockKey]*block{}} }

var coverLine = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$`)

// add parses one profile. module is the Go module path the profile's import
// paths start with; it is stripped to get repo-relative files.
func (c *goCover) add(r io.Reader, module, input string) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if n == 1 && strings.HasPrefix(line, "mode:") || line == "" {
			continue
		}
		m := coverLine.FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("coverprofile %s:%d: unrecognised line %q", input, n, line)
		}
		file := strings.TrimPrefix(m[1], module+"/")
		v := [6]int{}
		for i := range v {
			v[i], _ = strconv.Atoi(m[i+2])
		}
		k := blockKey{v[0], v[1], v[2], v[3]}
		fm := c.files[file]
		if fm == nil {
			fm = map[blockKey]*block{}
			c.files[file] = fm
		}
		if b := fm[k]; b != nil {
			b.Count += v[5]
		} else {
			fm[k] = &block{SL: v[0], SC: v[1], EL: v[2], EC: v[3], Stmts: v[4], Count: v[5], Src: Raw{Input: input, Line: n}}
		}
	}
	return sc.Err()
}

func (c *goCover) has(file string) bool { _, ok := c.files[file]; return ok }

// coverState is the verdict for a source position.
type coverState int

const (
	covUnknown coverState = iota // no block contains the position
	covCovered
	covUncovered
)

func (s coverState) String() string {
	return [...]string{"unknown", "covered", "uncovered"}[s]
}

// before orders blocks by start position, for deterministic evidence picks.
func (b *block) before(o *block) bool {
	return o == nil || b.SL < o.SL || b.SL == o.SL && b.SC < o.SC
}

// at classifies a position: covered if any containing block ran. The Raw is
// the profile record the verdict rests on (the earliest such block).
func (c *goCover) at(file string, line, col int) (coverState, Raw) {
	return c.classify(file, func(b *block) bool {
		if line < b.SL || line == b.SL && col < b.SC {
			return false
		}
		return line < b.EL || line == b.EL && col < b.EC
	}, line)
}

// classify applies in to every block of file; when no block contains the
// position it retries by line alone.
func (c *goCover) classify(file string, in func(*block) bool, line int) (coverState, Raw) {
	var hit, miss *block
	for _, b := range c.files[file] {
		if !in(b) {
			continue
		}
		if b.Count > 0 {
			if b.before(hit) {
				hit = b
			}
		} else if b.before(miss) {
			miss = b
		}
	}
	switch {
	case hit != nil:
		return covCovered, hit.Src
	case miss != nil:
		return covUncovered, miss.Src
	case line > 0:
		return c.classify(file, func(b *block) bool { return line >= b.SL && line <= b.EL }, 0)
	}
	return covUnknown, Raw{}
}

// lineStats returns (covered lines, lines that appear in any block).
func (c *goCover) lineStats(file string) (cov, total int) {
	lines := map[int]bool{} // line -> covered
	for _, b := range c.files[file] {
		for l := b.SL; l <= b.EL; l++ {
			lines[l] = lines[l] || b.Count > 0
		}
	}
	for _, ok := range lines {
		total++
		if ok {
			cov++
		}
	}
	return cov, total
}

// funcStats is statement coverage of fn, like `go tool cover -func`.
func (c *goCover) funcStats(file string, fn funcInfo) (covered, stmts int, first Raw) {
	var fb *block
	for _, b := range c.files[file] {
		if b.SL < fn.StartLine || b.SL == fn.StartLine && b.SC < fn.StartCol {
			continue
		}
		if b.EL > fn.EndLine || b.EL == fn.EndLine && b.EC > fn.EndCol {
			continue
		}
		stmts += b.Stmts
		if b.Count > 0 {
			covered += b.Stmts
		}
		if b.before(fb) {
			fb = b
		}
	}
	if fb != nil {
		first = fb.Src
	}
	return covered, stmts, first
}

func (c *goCover) sortedFiles() []string {
	out := make([]string, 0, len(c.files))
	for f := range c.files {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// coverFindings emits low_coverage for every function whose statement
// coverage is under threshold percent. Files the policy excludes and Go
// test-helper packages (whose 0% is by design) produce none.
func coverFindings(c *goCover, src *goSrc, threshold float64, pol *policy) []Finding {
	var out []Finding
	for _, file := range c.sortedFiles() {
		if pol != nil && (pol.excluded(file) || pol.helperGo(file)) {
			continue
		}
		for _, fn := range src.funcsOf(file) {
			cv, st, first := c.funcStats(file, fn)
			if st == 0 {
				continue
			}
			pct := 100 * float64(cv) / float64(st)
			if pct >= threshold {
				continue
			}
			out = append(out, Finding{
				Tool: "gocover", Kind: "low_coverage", Path: file, Line: fn.StartLine, EndLine: fn.EndLine,
				Symbol: fn.Name, Status: fmt.Sprintf("%.1f%%", pct),
				Detail: fmt.Sprintf("%d of %d statements covered (%.1f%%)", cv, st, pct),
				Raw:    first,
			})
		}
	}
	return out
}
