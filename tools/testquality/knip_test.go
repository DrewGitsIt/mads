package main

import "testing"

func TestKnipKindsAndPaths(t *testing.T) {
	fs, err := parseKnip(open(t, "knip.json"), "ui", "knip.json")
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string][]Finding{}
	for _, f := range fs {
		byKind[f.Kind] = append(byKind[f.Kind], f)
		if f.Tool != "knip" || f.Raw.Ptr == "" {
			t.Errorf("bad finding %+v", f)
		}
	}
	for _, k := range []string{"unused_export", "unused_file", "unused_dependency"} {
		if len(byKind[k]) == 0 {
			t.Errorf("no %s findings in %v", k, fs)
		}
	}
	e := byKind["unused_export"][0]
	if e.Path != "ui/e2e/lib/topology.ts" || e.Symbol != "E2E_MADS_VERSION" || e.Line != 10 {
		t.Errorf("first export = %+v", e)
	}
	d := byKind["unused_dependency"][0]
	if d.Path != "ui/package.json" || d.Symbol != "@types/dompurify" {
		t.Errorf("dependency = %+v", d)
	}
	for _, f := range byKind["unused_file"] {
		if f.Path != "ui/"+f.Symbol {
			t.Errorf("unused file path %q vs name %q", f.Path, f.Symbol)
		}
	}
}
