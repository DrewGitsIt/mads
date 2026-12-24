package contracts

import (
	"strings"
	"testing"
)

var (
	shaA = strings.Repeat("a", 40)
	shaB = strings.Repeat("b", 40)
)

func TestFootprintKeepStaleFor(t *testing.T) {
	keep := FootprintKeep{Tips: map[string]string{"main-work": shaA, "main-work-2": shaB}}
	cases := []struct {
		name    string
		current map[string]string
		stale   bool
	}{
		{"same tips", map[string]string{"main-work": shaA, "main-work-2": shaB}, false},
		{"one tip moved", map[string]string{"main-work": shaA, "main-work-2": shaA}, true},
		{"member added", map[string]string{"main-work": shaA, "main-work-2": shaB, "x": shaA}, true},
		{"member removed", map[string]string{"main-work": shaA}, true},
		{"member swapped", map[string]string{"main-work": shaA, "other": shaB}, true},
		{"nil current", nil, true},
		{"empty current", map[string]string{}, true},
	}
	for _, tc := range cases {
		if got := keep.StaleFor(tc.current); got != tc.stale {
			t.Errorf("%s: StaleFor = %v, want %v", tc.name, got, tc.stale)
		}
	}
}

func TestFootprintKeepStaleForEmpty(t *testing.T) {
	for _, k := range []FootprintKeep{{}, {Tips: map[string]string{}}} {
		if k.StaleFor(nil) || k.StaleFor(map[string]string{}) {
			t.Errorf("empty keep vs empty current should not be stale: %+v", k)
		}
		if !k.StaleFor(map[string]string{"a": shaA}) {
			t.Errorf("empty keep vs a member should be stale: %+v", k)
		}
	}
}

func TestFootprintKeepValidate(t *testing.T) {
	ok := FootprintKeep{Repo: "/r", BagKey: "b", Tips: map[string]string{"b": shaA, "c": strings.Repeat("F", 64)}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid keep rejected: %v", err)
	}
	bad := map[string]FootprintKeep{
		"repo":      {Repo: "rel/path", BagKey: "b", Tips: map[string]string{"b": shaA}},
		"bag_key":   {Repo: "/r", BagKey: "  ", Tips: map[string]string{"b": shaA}},
		"tips":      {Repo: "/r", BagKey: "b"},
		"tips.b":    {Repo: "/r", BagKey: "b", Tips: map[string]string{"b": "nothex"}},
		"tips.b2":   {Repo: "/r", BagKey: "b", Tips: map[string]string{"b2": strings.Repeat("g", 40)}},
		"empty sha": {Repo: "/r", BagKey: "b", Tips: map[string]string{"b": ""}},
	}
	for name, k := range bad {
		if k.Validate() == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}
