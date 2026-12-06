// Command testquality NORMALIZES and CROSS-REFERENCES the saved output of
// test-quality tools. It never runs them: an agent runs each tool with its
// documented command, saves the output, and hands the files here.
//
//	go run ./tools/testquality --out /tmp/tq \
//	    --gremlins ./pkg/update=update.json --gremlins-text ./pkg/update=g-update.txt \
//	    --deadcode dct.json --gocover cov.out --gotestsum gts.json \
//	    --stryker report.json --knip knip.json \
//	    --vitest-coverage coverage-summary.json --vitest-shuffle shuffle.txt \
//	    --vitest-json vitest-timings.json.gz
//
// Every input is optional and every flag repeatable. The same inputs may be
// listed in a --manifest file, one "<flag> <value>" per line ('#' comments),
// with relative file names resolved against the manifest's directory. The
// `raw` pointers in the outputs are then relative to that directory too (or to
// --raw-base), so they keep resolving after the inputs are copied elsewhere.
//
// Outputs in --out: findings.jsonl (one normalized finding per line, each with
// a pointer back to the original record), files.tsv (per-file rollup, most
// signal first), crossref.md (the joins), and stryker-tests.tsv (per-test
// kill counts, when a Stryker report was given).
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

type config struct {
	Root, Module, Out, UIDir, VitestRoot string
	Gremlins, GremlinsText               multi // pkgdir=file
	Deadcode, DeadcodeText               multi
	GoCover, Gotestsum                   multi
	Stryker, Knip                        multi
	VitestCov, VitestShuffle             multi
	VitestJSON                           multi
	CovExclude, HelperSuffix             multi
	RawBase                              string
	HelperNoTests                        bool
	SlowN                                int
	SlowSec, LowCov                      float64
}

func newFlagSet(c *config) *flag.FlagSet {
	fs := flag.NewFlagSet("testquality", flag.ContinueOnError)
	fs.StringVar(&c.Root, "root", "", "repo root (default: nearest ancestor of the cwd with a go.mod)")
	fs.StringVar(&c.Module, "module", "", "Go module path (default: read from <root>/go.mod)")
	fs.StringVar(&c.Out, "out", "", "output directory (required)")
	fs.StringVar(&c.UIDir, "ui-dir", "ui", "repo-relative directory the JS tools ran in")
	fs.StringVar(&c.VitestRoot, "vitest-root", "", "absolute ui/ path inside coverage-summary.json (default: inferred)")
	fs.Var(&c.Gremlins, "gremlins", "gremlins JSON as <pkgdir>=<file> (repeatable)")
	fs.Var(&c.GremlinsText, "gremlins-text", "gremlins text run (with --output-diff-statuses l) as <pkgdir>=<file>; attaches mutant diffs")
	fs.Var(&c.Deadcode, "deadcode", "deadcode -json output (repeatable)")
	fs.Var(&c.DeadcodeText, "deadcode-text", "deadcode text output (repeatable)")
	fs.Var(&c.GoCover, "gocover", "go -coverprofile file (repeatable; merged)")
	fs.Var(&c.Gotestsum, "gotestsum", "gotestsum --jsonfile (repeatable)")
	fs.Var(&c.Stryker, "stryker", "StrykerJS JSON report (repeatable)")
	fs.Var(&c.Knip, "knip", "knip --reporter json output (repeatable)")
	fs.Var(&c.VitestCov, "vitest-coverage", "vitest v8 coverage-summary.json (repeatable)")
	fs.Var(&c.VitestShuffle, "vitest-shuffle", "vitest text output of a shuffled run (repeatable)")
	fs.Var(&c.VitestJSON, "vitest-json", "vitest --reporter=json output, optionally gzipped (repeatable); per-test durations")
	fs.Var(&c.CovExclude, "cov-exclude", "repo-relative glob (** crosses dirs) excluded from low_coverage findings (repeatable; replaces the default <ui-dir>/e2e/**; pass '' to exclude nothing)")
	fs.Var(&c.HelperSuffix, "helper-suffix", "Go package dir-name suffix marking a test-helper package (repeatable; replaces the default \"test\")")
	fs.BoolVar(&c.HelperNoTests, "helper-no-tests", false, "also treat a Go package dir with no _test.go of its own as a test-helper package (off: it hides real untested packages such as commands)")
	fs.StringVar(&c.RawBase, "raw-base", "", "directory raw pointers are written relative to (default: the manifest's directory when --manifest is used, else paths as given)")
	fs.IntVar(&c.SlowN, "slow-n", 15, "how many slowest tests crossref.md lists")
	fs.Float64Var(&c.SlowSec, "slow-sec", 1.0, "seconds at or over which a leaf test becomes a slow_test finding")
	fs.Float64Var(&c.LowCov, "low-cov", 50, "percent under which a Go function / TS file becomes a low_coverage finding")
	fs.String("manifest", "", "file listing inputs, one \"<flag> <value>\" per line")
	return fs
}

// applyManifest feeds each "<flag> <value>" line of the manifest to fs.
func applyManifest(fs *flag.FlagSet, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	dir := filepath.Dir(file)
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, val, ok := strings.Cut(line, " ")
		name = strings.TrimPrefix(name, "--")
		val = strings.TrimSpace(val)
		if !ok || val == "" || fs.Lookup(name) == nil || name == "manifest" {
			return fmt.Errorf("%s:%d: want \"<input flag> <value>\", got %q", file, n, line)
		}
		switch name {
		case "gremlins", "gremlins-text": // pkgdir=file: only the file is relative to the manifest
			pkg, p, ok := strings.Cut(val, "=")
			if !ok {
				return fmt.Errorf("%s:%d: %s wants <pkgdir>=<file>", file, n, name)
			}
			val = pkg + "=" + resolveAgainst(dir, p)
		case "deadcode", "deadcode-text", "gocover", "gotestsum", "stryker", "knip", "vitest-coverage", "vitest-shuffle", "vitest-json":
			val = resolveAgainst(dir, val)
		}
		if err := fs.Set(name, val); err != nil {
			return fmt.Errorf("%s:%d: %w", file, n, err)
		}
	}
	return sc.Err()
}

func resolveAgainst(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// findRoot returns the nearest ancestor of dir (or dir) holding a go.mod.
func findRoot(dir string) (string, error) {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		if filepath.Dir(d) == d {
			return "", errors.New("no go.mod above " + dir + "; pass --root")
		}
	}
}

func readModule(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for l := range strings.SplitSeq(string(b), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`), nil
		}
	}
	return "", errors.New("no module line in " + root + "/go.mod")
}

func main() {
	if err := mainErr(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "testquality:", err)
		os.Exit(1)
	}
}

func mainErr(args []string) error {
	var c config
	fs := newFlagSet(&c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if m := fs.Lookup("manifest").Value.String(); m != "" {
		if err := applyManifest(fs, m); err != nil {
			return err
		}
		if c.RawBase == "" {
			c.RawBase = filepath.Dir(m)
		}
	}
	if c.Out == "" {
		return errors.New("--out is required")
	}
	if c.Root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		if c.Root, err = findRoot(wd); err != nil {
			return err
		}
	}
	if c.Module == "" {
		m, err := readModule(c.Root)
		if err != nil {
			return err
		}
		c.Module = m
	}
	res, err := run(&c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		return err
	}
	return writeOutputs(&c, res)
}
