package main

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// results is everything parsed, kept alongside the findings so the report
// can join them.
type results struct {
	Findings []Finding
	Src      *goSrc
	Cover    *goCover
	Dead     []deadFunc
	Tests    []testResult
	Stryker  []strykerInput
	VCov     []vitestCov
	Shuffle  []shuffleFail
	VTimings []vitestFile
	Policy   *policy
	Inputs   []string // description per consumed input
}

type strykerInput struct {
	Input string
	Res   *strykerResult
}

// rawName is how an input file is named in raw pointers: relative to
// --raw-base (the manifest's directory by default) when there is one, else as
// given. A path that cannot be made relative is left as given.
func (c *config) rawName(file string) string {
	if c.RawBase == "" {
		return file
	}
	base, err := filepath.Abs(c.RawBase)
	if err != nil {
		return file
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return file
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil {
		return file
	}
	return filepath.ToSlash(rel)
}

// withFile opens file (transparently gunzipping it when it starts with the
// gzip magic), runs fn on it and closes it.
func withFile(file string, fn func(io.Reader) error) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReaderSize(f, 1<<16)
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		defer func() { _ = zr.Close() }()
		return fn(zr)
	}
	return fn(br)
}

// splitPair splits "<pkgdir>=<file>" and normalizes the package dir.
func splitPair(root, v string) (pkg, file string, err error) {
	pkg, file, ok := strings.Cut(v, "=")
	if !ok || pkg == "" || file == "" {
		return "", "", fmt.Errorf("%q: want <pkgdir>=<file>", v)
	}
	return cleanRel(root, pkg), file, nil
}

func run(c *config) (*results, error) {
	r := &results{Src: newGoSrc(c.Root), Cover: newGoCover(), Policy: newPolicy(c)}
	add := func(what, file string, n int) {
		file = c.rawName(file)
		if n < 0 {
			r.Inputs = append(r.Inputs, what+" "+file)
			return
		}
		r.Inputs = append(r.Inputs, fmt.Sprintf("%s %s (%d records)", what, file, n))
	}

	// Gremlins: JSON per package dir, optionally decorated with the text run's diffs.
	texts := map[string][]textMutant{}
	for _, v := range c.GremlinsText {
		pkg, file, err := splitPair(c.Root, v)
		if err != nil {
			return nil, err
		}
		if err := withFile(file, func(rd io.Reader) error {
			ms, err := parseGremlinsText(rd, c.rawName(file))
			texts[pkg] = append(texts[pkg], ms...)
			add("gremlins-text["+pkg+"]", file, len(ms))
			return err
		}); err != nil {
			return nil, err
		}
	}
	for _, v := range c.Gremlins {
		pkg, file, err := splitPair(c.Root, v)
		if err != nil {
			return nil, err
		}
		if err := withFile(file, func(rd io.Reader) error {
			ms, err := parseGremlinsJSON(rd, pkg, c.rawName(file))
			if err != nil {
				return err
			}
			attachDiffs(ms, pkg, texts[pkg])
			r.Findings = append(r.Findings, gremlinsFindings(ms, r.Src)...)
			add("gremlins["+pkg+"]", file, len(ms))
			return nil
		}); err != nil {
			return nil, err
		}
	}

	for _, file := range c.Deadcode {
		if err := withFile(file, func(rd io.Reader) error {
			ds, err := parseDeadcodeJSON(rd, c.Root, c.rawName(file))
			r.Dead = append(r.Dead, ds...)
			add("deadcode-json", file, len(ds))
			return err
		}); err != nil {
			return nil, err
		}
	}
	for _, file := range c.DeadcodeText {
		if err := withFile(file, func(rd io.Reader) error {
			ds, err := parseDeadcodeText(rd, c.Root, c.rawName(file))
			r.Dead = append(r.Dead, ds...)
			add("deadcode-text", file, len(ds))
			return err
		}); err != nil {
			return nil, err
		}
	}
	r.Dead = dedupDead(r.Dead)
	r.Findings = append(r.Findings, deadcodeFindings(r.Dead, r.Src)...)

	for _, file := range c.GoCover {
		if err := withFile(file, func(rd io.Reader) error {
			add("gocover", file, -1)
			return r.Cover.add(rd, c.Module, c.rawName(file))
		}); err != nil {
			return nil, err
		}
	}
	r.Findings = append(r.Findings, coverFindings(r.Cover, r.Src, c.LowCov, r.Policy)...)

	for _, file := range c.Gotestsum {
		if err := withFile(file, func(rd io.Reader) error {
			ts, err := parseGotestsum(rd, c.Module, c.rawName(file))
			r.Tests = append(r.Tests, ts...)
			add("gotestsum", file, len(ts))
			return err
		}); err != nil {
			return nil, err
		}
	}
	r.Findings = append(r.Findings, testFindings(r.Tests, r.Src, c.SlowSec)...)

	seen := map[string]int{} // stryker dedup key -> index in r.Findings
	for _, file := range c.Stryker {
		if err := withFile(file, func(rd io.Reader) error {
			res, err := parseStryker(rd, c.UIDir, c.rawName(file))
			if err != nil {
				return err
			}
			r.Stryker = append(r.Stryker, strykerInput{c.rawName(file), res})
			for _, f := range strykerFindings(res) {
				if f.Kind == "test_no_unique_kills" { // per-report: test ids differ between runs
					r.Findings = append(r.Findings, f)
					continue
				}
				what, _, _ := strings.Cut(f.Detail, ";") // mutator -> replacement, without the covering tests
				k := fmt.Sprintf("%s|%s|%d|%d|%s", f.Kind, f.Path, f.Line, f.Col, what)
				if i, ok := seen[k]; ok {
					r.Findings[i].Also = append(r.Findings[i].Also, f.Raw)
					continue
				}
				seen[k] = len(r.Findings)
				r.Findings = append(r.Findings, f)
			}
			add("stryker", file, len(res.Mutants))
			return nil
		}); err != nil {
			return nil, err
		}
	}

	for _, file := range c.Knip {
		if err := withFile(file, func(rd io.Reader) error {
			fs, err := parseKnip(rd, c.UIDir, c.rawName(file))
			r.Findings = append(r.Findings, fs...)
			add("knip", file, len(fs))
			return err
		}); err != nil {
			return nil, err
		}
	}

	for _, file := range c.VitestCov {
		if err := withFile(file, func(rd io.Reader) error {
			cs, err := parseVitestCoverage(rd, c.UIDir, c.VitestRoot, c.rawName(file))
			r.VCov = append(r.VCov, cs...)
			add("vitest-coverage", file, len(cs))
			return err
		}); err != nil {
			return nil, err
		}
	}
	r.Findings = append(r.Findings, vitestCovFindings(r.VCov, c.LowCov, r.Policy)...)

	for _, file := range c.VitestJSON {
		if err := withFile(file, func(rd io.Reader) error {
			fs, err := parseVitestJSON(rd, c.UIDir, c.VitestRoot, c.rawName(file))
			r.VTimings = append(r.VTimings, fs...)
			n := 0
			for _, f := range fs {
				n += len(f.Tests)
			}
			add("vitest-json", file, n)
			return err
		}); err != nil {
			return nil, err
		}
	}
	r.Findings = append(r.Findings, vitestSlowFindings(r.VTimings, c.SlowSec)...)

	for _, file := range c.VitestShuffle {
		if err := withFile(file, func(rd io.Reader) error {
			fs, err := parseVitestShuffle(rd, c.UIDir, c.rawName(file))
			r.Shuffle = append(r.Shuffle, fs...)
			add("vitest-shuffle", file, len(fs))
			return err
		}); err != nil {
			return nil, err
		}
	}
	r.Findings = append(r.Findings, shuffleFindings(r.Shuffle)...)

	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		return a.Kind < b.Kind
	})
	return r, nil
}

// dedupDead merges the same function reported by several deadcode inputs.
func dedupDead(ds []deadFunc) []deadFunc {
	seen := map[string]bool{}
	var out []deadFunc
	for _, d := range ds {
		k := fmt.Sprintf("%s:%d:%s", d.Path, d.Line, d.Name)
		if !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}
