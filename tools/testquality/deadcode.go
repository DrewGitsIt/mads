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

// deadFunc is one unreachable function reported by deadcode.
type deadFunc struct {
	Name      string
	Path      string // repo-relative
	Line, Col int
	Generated bool
	Raw       Raw
}

// excludedPath filters vendored JS trees: deadcode picks up
// ui/node_modules/flatted's Go package.
func excludedPath(p string) bool {
	return p == "node_modules" || strings.HasPrefix(p, "node_modules/") || strings.Contains(p, "/node_modules/")
}

// parseDeadcodeJSON reads `deadcode -json`:
// [{Name,Path,Funcs:[{Name,Position{File,Line,Col},Generated,Marker}]}].
func parseDeadcodeJSON(r io.Reader, root, input string) ([]deadFunc, error) {
	var pk []struct {
		Funcs []struct {
			Name     string
			Position struct {
				File      string
				Line, Col int
			}
			Generated bool
		}
	}
	if err := json.NewDecoder(r).Decode(&pk); err != nil {
		return nil, fmt.Errorf("deadcode json %s: %w", input, err)
	}
	var out []deadFunc
	for pi, p := range pk {
		for fi, f := range p.Funcs {
			rel := cleanRel(root, f.Position.File)
			if excludedPath(rel) {
				continue
			}
			out = append(out, deadFunc{
				Name: f.Name, Path: rel, Line: f.Position.Line, Col: f.Position.Col, Generated: f.Generated,
				Raw: Raw{Input: input, Ptr: fmt.Sprintf("/%d/Funcs/%d", pi, fi)},
			})
		}
	}
	return out, nil
}

var (
	deadDirHeader = regexp.MustCompile(`^(\S+)/$`)
	deadLine      = regexp.MustCompile(`^(\S+?):(\d+):(\d+): unreachable func: (\S+)$`)
)

// parseDeadcodeText reads the default text form, either grouped under
// "pkg/dir/" headers (file names relative to the header) or flat
// ("pkg/dir/file.go:1:2: unreachable func: X").
func parseDeadcodeText(r io.Reader, root, input string) ([]deadFunc, error) {
	var out []deadFunc
	dir := ""
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), " \t")
		if m := deadLine.FindStringSubmatch(line); m != nil {
			l, _ := strconv.Atoi(m[2])
			c, _ := strconv.Atoi(m[3])
			rel := cleanRel(root, path.Join(dir, m[1]))
			if excludedPath(rel) {
				continue
			}
			out = append(out, deadFunc{Name: m[4], Path: rel, Line: l, Col: c, Raw: Raw{Input: input, Line: n}})
		} else if m := deadDirHeader.FindStringSubmatch(line); m != nil {
			dir = m[1]
		}
	}
	return out, sc.Err()
}

func deadcodeFindings(fs []deadFunc, src *goSrc) []Finding {
	var out []Finding
	for _, d := range fs {
		f := Finding{
			Tool: "deadcode", Kind: "unreachable_func", Path: d.Path, Line: d.Line, EndLine: d.Line,
			Symbol: d.Name, Status: "unreachable", Raw: d.Raw, Detail: "unreachable func " + d.Name,
		}
		if fn, ok := src.enclosing(d.Path, d.Line); ok && fn.StartLine == d.Line {
			f.EndLine = fn.EndLine
		}
		if d.Generated {
			f.Detail += " (generated file)"
		}
		out = append(out, f)
	}
	return out
}
