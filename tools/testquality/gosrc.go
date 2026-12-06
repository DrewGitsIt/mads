package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// funcInfo is one top-level function or method declaration.
type funcInfo struct {
	Name                string // "Func" or "Recv.Method"
	StartLine, StartCol int
	EndLine, EndCol     int
	Recv                string
}

// goSrc parses repo Go sources on demand to map lines to enclosing functions.
// Files that do not exist or do not parse yield no functions.
type goSrc struct {
	root  string
	funcs map[string][]funcInfo
	tests map[string]map[string]testLoc // pkg dir -> test func name -> loc
}

type testLoc struct {
	Path string
	Line int
}

func newGoSrc(root string) *goSrc {
	return &goSrc{root: root, funcs: map[string][]funcInfo{}, tests: map[string]map[string]testLoc{}}
}

func recvName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

// funcsOf returns the functions declared in the repo-relative file rel,
// ordered by position.
func (g *goSrc) funcsOf(rel string) []funcInfo {
	if fs, ok := g.funcs[rel]; ok {
		return fs
	}
	var out []funcInfo
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, filepath.Join(g.root, filepath.FromSlash(rel)), nil, parser.SkipObjectResolution)
	if f != nil {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			s, e := fset.Position(fd.Pos()), fset.Position(fd.End())
			name := fd.Name.Name
			r := recvName(fd)
			if r != "" {
				name = r + "." + name
			}
			out = append(out, funcInfo{Name: name, Recv: r, StartLine: s.Line, StartCol: s.Column, EndLine: e.Line, EndCol: e.Column})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartLine < out[j].StartLine })
	g.funcs[rel] = out
	return out
}

// enclosing returns the function of rel containing line.
func (g *goSrc) enclosing(rel string, line int) (funcInfo, bool) {
	for _, f := range g.funcsOf(rel) {
		if line >= f.StartLine && line <= f.EndLine {
			return f, true
		}
	}
	return funcInfo{}, false
}

// testFunc locates "func TestX(" among the _test.go files of package dir pkg.
func (g *goSrc) testFunc(pkg, name string) (testLoc, bool) {
	m, ok := g.tests[pkg]
	if !ok {
		m = map[string]testLoc{}
		g.tests[pkg] = m
		ents, _ := os.ReadDir(filepath.Join(g.root, filepath.FromSlash(pkg)))
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			rel := path.Join(pkg, e.Name())
			for _, f := range g.funcsOf(rel) {
				if f.Recv == "" {
					m[f.Name] = testLoc{Path: rel, Line: f.StartLine}
				}
			}
		}
	}
	l, ok := m[name]
	return l, ok
}
