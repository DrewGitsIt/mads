package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// vitestCov is one file of coverage-summary.json.
type vitestCov struct {
	Path    string // repo-relative
	Lines   int
	Covered int
	Pct     float64
	Raw     Raw
}

// commonDirPrefix is the longest shared directory prefix of the absolute
// paths in abs, trimmed to end at a path element called base when one occurs
// (so ".../worktrees/x/ui/src/a.ts" + ".../ui/electron/b.ts" gives ".../ui").
func commonDirPrefix(abs []string, base string) string {
	if len(abs) == 0 {
		return ""
	}
	pre := strings.Split(path.Dir(abs[0]), "/")
	for _, p := range abs[1:] {
		parts := strings.Split(path.Dir(p), "/")
		n := 0
		for n < len(pre) && n < len(parts) && pre[n] == parts[n] {
			n++
		}
		pre = pre[:n]
	}
	for i := len(pre) - 1; i >= 0; i-- {
		if pre[i] == base {
			return strings.Join(pre[:i+1], "/")
		}
	}
	return strings.Join(pre, "/")
}

// parseVitestCoverage reads vitest v8's coverage-summary.json. Its keys are
// absolute paths from whatever checkout produced them, so the ui/ root is
// found as the common directory prefix of all keys (or --vitest-root when
// given), and paths are rewritten as uiDir/<relative>.
func parseVitestCoverage(r io.Reader, uiDir, vitestRoot, input string) ([]vitestCov, error) {
	var m map[string]json.RawMessage
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		return nil, fmt.Errorf("vitest coverage %s: %w", input, err)
	}
	var abs []string
	for k := range m {
		if k != "total" {
			abs = append(abs, filepath.ToSlash(k))
		}
	}
	sort.Strings(abs)
	root := vitestRoot
	if root == "" {
		root = commonDirPrefix(abs, path.Base(uiDir))
	}
	root = strings.TrimSuffix(filepath.ToSlash(root), "/")
	var out []vitestCov
	for _, k := range abs {
		var e struct {
			Lines struct {
				Total, Covered int
				Pct            float64
			}
		}
		if err := json.Unmarshal(m[k], &e); err != nil {
			return nil, fmt.Errorf("vitest coverage %s: %s: %w", input, k, err)
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(k, root), "/")
		out = append(out, vitestCov{
			Path: path.Join(uiDir, rel), Lines: e.Lines.Total, Covered: e.Lines.Covered, Pct: e.Lines.Pct,
			Raw: Raw{Input: input, Ptr: "/" + jsonPtrEscape(k)},
		})
	}
	return out, nil
}

func vitestCovFindings(cs []vitestCov, threshold float64, pol *policy) []Finding {
	var out []Finding
	for _, c := range cs {
		if c.Lines == 0 || c.Pct >= threshold || pol != nil && pol.excluded(c.Path) {
			continue
		}
		out = append(out, Finding{
			Tool: "vitest-coverage", Kind: "low_coverage", Path: c.Path, Status: fmt.Sprintf("%.1f%%", c.Pct),
			Detail: fmt.Sprintf("%d of %d lines covered (%.1f%%)", c.Covered, c.Lines, c.Pct), Raw: c.Raw,
		})
	}
	return out
}

// shuffleFail is one failing test from a `vitest --sequence.shuffle` run.
type shuffleFail struct {
	File    string // repo-relative test file
	Test    string // "describe > nested > test"
	Message string
	Line    int // line in the test file of the first stack frame, if shown
	Seed    string
	Raw     Raw
}

var (
	ansiRe     = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	seedRe     = regexp.MustCompile(`Running tests with seed "?(\d+)"?`)
	failHeadRe = regexp.MustCompile(`^\s*FAIL\s+(\S+?)\s+>\s+(.+?)\s*$`)
	frameRe    = regexp.MustCompile(`^\s*❯\s+(\S+?):(\d+):\d+`)
)

// parseVitestShuffle extracts failing tests from vitest's default text
// reporter. A failure appears as a "FAIL file > test" header followed by the
// message and a stack; the same header is repeated bare in the closing list,
// so a (file, test) pair is reported once, from the block with a message.
func parseVitestShuffle(r io.Reader, uiDir, input string) ([]shuffleFail, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var lines []string
	for sc.Scan() {
		lines = append(lines, ansiRe.ReplaceAllString(sc.Text(), ""))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	seed := ""
	for _, l := range lines {
		if m := seedRe.FindStringSubmatch(l); m != nil {
			seed = m[1]
			break
		}
	}
	type key struct{ f, t string }
	idx := map[key]int{}
	var out []shuffleFail
	for i := 0; i < len(lines); i++ {
		m := failHeadRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		// The block runs to the next separator ("⎯⎯⎯") or FAIL header.
		msg, ln := "", 0
		for j := i + 1; j < len(lines); j++ {
			l := lines[j]
			if strings.HasPrefix(l, "⎯⎯") || failHeadRe.MatchString(l) {
				break
			}
			if fm := frameRe.FindStringSubmatch(l); fm != nil && ln == 0 && fm[1] == m[1] {
				ln, _ = strconv.Atoi(fm[2])
			}
			if msg == "" && strings.TrimSpace(l) != "" && !strings.HasPrefix(strings.TrimSpace(l), "❯") {
				msg = strings.TrimSpace(l)
			}
		}
		k := key{m[1], m[2]}
		if at, ok := idx[k]; ok {
			if out[at].Message == "" && msg != "" {
				out[at].Message, out[at].Line, out[at].Raw = msg, ln, Raw{Input: input, Line: i + 1}
			}
			continue
		}
		idx[k] = len(out)
		out = append(out, shuffleFail{
			File: path.Join(uiDir, m[1]), Test: m[2], Message: msg, Line: ln, Seed: seed, Raw: Raw{Input: input, Line: i + 1},
		})
	}
	return out, nil
}

// sourceFor maps a test file to the source file it exercises when that is
// obvious and present on disk (dir/name.[x.]test.ts[x] -> dir/name.ts[x]).
func sourceFor(root, testFile string) string {
	dir, base := path.Split(testFile)
	name, _, ok := strings.Cut(base, ".")
	if !ok || !strings.Contains(base, ".test.") {
		return ""
	}
	for _, ext := range []string{".ts", ".tsx"} {
		cand := dir + name + ext
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(cand))); err == nil {
			return cand
		}
	}
	return ""
}

func shuffleFindings(fs []shuffleFail) []Finding {
	var out []Finding
	for _, f := range fs {
		d := fmt.Sprintf("failed under shuffle seed %s", f.Seed)
		if f.Message != "" {
			d += ": " + clip(f.Message, 200)
		}
		out = append(out, Finding{
			Tool: "vitest-shuffle", Kind: "order_dependent", Path: f.File, Line: f.Line, EndLine: f.Line,
			Symbol: f.Test, Status: "seed=" + f.Seed, Detail: d, Raw: f.Raw,
		})
	}
	return out
}
