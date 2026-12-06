package main

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// policy holds the rules that decide which files do not count as findings or
// rank in files.tsv. The defaults live here; flags override them.
type policy struct {
	// CovExclude are repo-relative globs ("**" crosses directories) whose
	// files never produce low_coverage findings (Go or vitest).
	CovExclude []string
	// HelperSuffixes: a Go package directory whose name ends in one of these
	// (updatetest, meshtest, ...) is a test-helper package.
	HelperSuffixes []string
	// HelperNoTests: a Go package directory with no _test.go file of its own
	// is a test-helper package too.
	HelperNoTests bool

	root     string
	globs    []*regexp.Regexp
	dirCache map[string]bool
}

// defaultCovExclude: e2e specs run against a built app, so their unit
// coverage is 0% by design.
func defaultCovExclude(uiDir string) []string { return []string{path.Join(uiDir, "e2e") + "/**"} }

func defaultHelperSuffixes() []string { return []string{"test"} }

// globRegexp turns a glob into a regexp: "*" and "?" stay inside one path
// element, "**" matches across elements ("a/**" matches everything below a).
func globRegexp(g string) *regexp.Regexp {
	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				sb.WriteString("(?:.*/)?")
			} else {
				sb.WriteString(".*")
			}
		case c == '*':
			sb.WriteString("[^/]*")
		case c == '?':
			sb.WriteString("[^/]")
		default:
			sb.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	sb.WriteString("$")
	return regexp.MustCompile(sb.String())
}

func newPolicy(c *config) *policy {
	p := &policy{CovExclude: c.CovExclude, HelperSuffixes: c.HelperSuffix, HelperNoTests: c.HelperNoTests, root: c.Root, dirCache: map[string]bool{}}
	if len(p.CovExclude) == 0 {
		p.CovExclude = defaultCovExclude(c.UIDir)
	}
	if len(p.HelperSuffixes) == 0 {
		p.HelperSuffixes = defaultHelperSuffixes()
	}
	for _, g := range p.CovExclude {
		if g != "" {
			p.globs = append(p.globs, globRegexp(g))
		}
	}
	return p
}

// excluded reports whether the repo-relative file matches a --cov-exclude glob.
func (p *policy) excluded(file string) bool {
	for _, g := range p.globs {
		if g.MatchString(file) {
			return true
		}
	}
	return false
}

// helperGo reports whether file belongs to a Go test-helper package.
func (p *policy) helperGo(file string) bool {
	if !strings.HasSuffix(file, ".go") {
		return false
	}
	dir := path.Dir(file)
	if v, ok := p.dirCache[dir]; ok {
		return v
	}
	v := p.helperDir(dir)
	p.dirCache[dir] = v
	return v
}

func (p *policy) helperDir(dir string) bool {
	base := path.Base(dir)
	for _, s := range p.HelperSuffixes {
		if s != "" && strings.HasSuffix(base, s) {
			return true
		}
	}
	if !p.HelperNoTests {
		return false
	}
	ents, err := os.ReadDir(filepath.Join(p.root, filepath.FromSlash(dir)))
	if err != nil {
		return false // unknown directory: do not guess
	}
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
			return false
		}
	}
	return true
}
