package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
)

// knipKinds maps knip's per-issue categories to finding kinds. Categories not
// listed become "knip_<category>" so nothing is silently dropped.
var knipKinds = map[string]string{
	"exports":         "unused_export",
	"types":           "unused_type",
	"files":           "unused_file",
	"dependencies":    "unused_dependency",
	"devDependencies": "unused_dependency",
}

// parseKnip reads `knip --reporter json`: {"issues":[{"file":..,
// "exports":[{name,line,col,pos}], "files":[{name}], ...}]}. Paths are
// relative to the ui/ directory knip ran in; uiDir is prepended.
func parseKnip(r io.Reader, uiDir, input string) ([]Finding, error) {
	var rep struct {
		Issues []map[string]json.RawMessage `json:"issues"`
	}
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, fmt.Errorf("knip %s: %w", input, err)
	}
	var out []Finding
	for ii, is := range rep.Issues {
		var file string
		if err := json.Unmarshal(is["file"], &file); err != nil {
			return nil, fmt.Errorf("knip %s: issue %d has no file", input, ii)
		}
		cats := make([]string, 0, len(is))
		for c := range is {
			if c != "file" && c != "owners" {
				cats = append(cats, c)
			}
		}
		sort.Strings(cats)
		for _, c := range cats {
			var items []json.RawMessage
			if json.Unmarshal(is[c], &items) != nil {
				continue
			}
			kind := knipKinds[c]
			if kind == "" {
				kind = "knip_" + c
			}
			for ji, it := range items {
				var e struct {
					Name string `json:"name"`
					Line int    `json:"line"`
				}
				if json.Unmarshal(it, &e) != nil {
					// a bare string entry
					_ = json.Unmarshal(it, &e.Name)
				}
				out = append(out, Finding{
					Tool: "knip", Kind: kind, Path: path.Join(uiDir, file), Line: e.Line, EndLine: e.Line,
					Symbol: e.Name, Status: c, Detail: fmt.Sprintf("%s: %s", c, e.Name),
					Raw: Raw{Input: input, Ptr: fmt.Sprintf("/issues/%d/%s/%d", ii, c, ji)},
				})
			}
		}
	}
	return out, nil
}
