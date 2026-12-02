package preflight

import (
	"context"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/harnessinv"
)

func invWith(h harnessinv.Harness) harnessinv.Inventory {
	return harnessinv.Inventory{Harnesses: []harnessinv.Harness{h}}
}

func TestProviderRowsFromInventory(t *testing.T) {
	goose := knownProviderBinaries["goose"]
	cases := map[string]struct {
		h     harnessinv.Harness
		check func(Check) bool
	}{
		"absent": {
			harnessinv.Harness{Adapter: "goose"},
			func(c Check) bool {
				return c.NotInstalled && c.InstallCommand != "" && strings.Contains(c.Detail, "not found")
			},
		},
		"only the desktop app": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/usr/bin/goose", DesktopApp: true}}},
			func(c Check) bool {
				return c.NotInstalled && strings.Contains(c.Detail, "/usr/bin/goose is the desktop app")
			},
		},
		"unusable": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/x/goose", Chosen: true, Unusable: "no install"}}},
			func(c Check) bool { return c.NotInstalled && strings.Contains(c.Detail, "not usable here: no install") },
		},
		"probe failed": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/x/goose", Chosen: true, VersionError: "exit status 1"}}},
			func(c Check) bool {
				return !c.Healthy && !c.NotInstalled && strings.Contains(c.Detail, "version check failed")
			},
		},
		"unparseable": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/x/goose", Chosen: true, VersionError: harnessinv.NoVersionInOutput}}},
			func(c Check) bool { return c.Healthy && strings.Contains(c.Detail, "could not be parsed") },
		},
		"learned: never started a session here": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/x/goose", Chosen: true, Version: "1.58.0"}},
				Notices: []harnessinv.Notice{{Code: harnessinv.NoticeVersionUntried, Text: "goose 1.58.0 hasn't started a session on this device yet; 1.57.1 has"}}},
			func(c Check) bool {
				return !c.Healthy && c.Warning && c.Version == "1.58.0" && strings.Contains(c.FixHint, "1.57.1 has")
			},
		},
		"healthy": {
			harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/other/goose", Version: "1.40.0"}, {Path: "/x/goose", Chosen: true, Version: "1.48.0"}}},
			func(c Check) bool { return c.Healthy && c.Version == "1.48.0" && c.Path == "/x/goose" },
		},
	}
	for name, tc := range cases {
		if c := checkFromInventory("goose", goose, invWith(tc.h)); !tc.check(c) {
			t.Errorf("%s: row = %+v", name, c)
		}
	}
	if c := checkFromInventory("goose", goose, harnessinv.Inventory{}); !c.NotInstalled {
		t.Errorf("harness missing from the inventory: row = %+v", c)
	}
}

func TestRunUsesInventoryWhenGiven(t *testing.T) {
	asked := 0
	c := New(Deps{
		Data:      fakeData{},
		Providers: fakeProviders{names: []string{"goose", "fake"}},
		MadsHome:  t.TempDir(),
		Harnesses: func(context.Context) harnessinv.Inventory {
			asked++
			return invWith(harnessinv.Harness{Adapter: "goose", Copies: []harnessinv.Copy{{Path: "/x/goose", Chosen: true, Version: "1.48.0"}}})
		},
	})
	checks, err := c.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	row := findCheck(t, checks, "provider:goose")
	if asked != 1 || !row.Healthy || row.Path != "/x/goose" {
		t.Errorf("inventory asked %d times, row = %+v", asked, row)
	}
}
