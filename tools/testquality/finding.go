package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
)

// Raw points at the original record a finding was derived from, so no
// conclusion is ever printed without a way back to the tool's own output.
// Exactly one of Ptr (a JSON pointer into a JSON input) or Line (a 1-based
// line of a text/JSONL input) is normally set.
type Raw struct {
	Input string `json:"input"`
	Ptr   string `json:"ptr,omitempty"`
	Line  int    `json:"line,omitempty"`
}

func (r Raw) String() string {
	switch {
	case r.Ptr != "":
		return r.Input + "#" + r.Ptr
	case r.Line > 0:
		return fmt.Sprintf("%s:%d", r.Input, r.Line)
	}
	return r.Input
}

// Finding is one normalized observation from one tool.
type Finding struct {
	Tool    string `json:"tool"`
	Kind    string `json:"kind"`
	Path    string `json:"path"` // repo-relative, slash-separated
	Line    int    `json:"line"`
	EndLine int    `json:"end_line"`
	Symbol  string `json:"symbol"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
	Raw     Raw    `json:"raw"`
	// Also lists the same finding seen in further inputs of the same tool
	// (e.g. two Stryker reports over the same files).
	Also []Raw `json:"also,omitempty"`
	// Col and Mutator are set on mutants, for joining against coverage.
	Col     int    `json:"col,omitempty"`
	Mutator string `json:"mutator,omitempty"`
}

func writeJSONL(w io.Writer, fs []Finding) error {
	enc := json.NewEncoder(w)
	for i := range fs {
		if err := enc.Encode(&fs[i]); err != nil {
			return err
		}
	}
	return nil
}

// cleanRel normalizes p to a clean slash-separated path. An absolute p under
// root is made relative to it; any other absolute p is returned unchanged
// (slash-separated) so the caller can see it was not resolvable.
func cleanRel(root, p string) string {
	p = filepath.ToSlash(p)
	if path.IsAbs(p) && root != "" {
		r := strings.TrimSuffix(filepath.ToSlash(root), "/") + "/"
		if rel, ok := strings.CutPrefix(p, r); ok {
			p = rel
		}
	}
	return path.Clean(p)
}
