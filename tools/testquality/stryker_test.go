package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func loadStryker(t *testing.T, name string) *strykerResult {
	t.Helper()
	res, err := parseStryker(open(t, name), "ui", name)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func statByName(t *testing.T, res *strykerResult, name string) testStat {
	t.Helper()
	for _, s := range res.Tests {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no test named %q", name)
	return testStat{}
}

// Stryker paths are relative to ui/; the repo path has the ui/ prefix.
func TestFactStrykerLinksSurvivorsMapToUIElectron(t *testing.T) {
	fs := strykerFindings(loadStryker(t, "stryker-nobail.json"))
	lived, nocov := 0, 0
	for _, f := range fs {
		switch f.Kind {
		case "mutant_lived":
			lived++
		case "mutant_no_coverage":
			nocov++
		default:
			continue
		}
		if f.Path != "ui/electron/links.ts" {
			t.Errorf("path = %q, want ui/electron/links.ts", f.Path)
		}
		if !strings.HasPrefix(f.Raw.Ptr, "/files/electron~1links.ts/mutants/") {
			t.Errorf("raw ptr = %q", f.Raw.Ptr)
		}
	}
	// Same numbers as the original report: 45 Survived, 12 NoCoverage.
	if lived != 45 || nocov != 12 {
		t.Errorf("lived/nocov = %d/%d, want 45/12", lived, nocov)
	}
}

// Hand check, from the source: LOOPBACK_HOSTS and isLoopbackHost (links.ts
// lines 23-26) are mutants 0-9. "isLoopbackHost knows the loopback names"
// kills all ten, but so does "resolveLinkTarget sends web URLs ... loopback
// ones as localhost" (test 0), which exercises the same host check. So the
// first test has 10 kills and 0 unique kills; it is a deletion candidate.
func TestFactStrykerUniqueKillsByHand(t *testing.T) {
	res := loadStryker(t, "stryker-nobail.json")
	s := statByName(t, res, "isLoopbackHost knows the loopback names")
	if s.Kills != 10 || s.Unique != 0 || s.Touched != 10 {
		t.Errorf("isLoopbackHost: kills/unique/touched = %d/%d/%d, want 10/0/10", s.Kills, s.Unique, s.Touched)
	}
	if s.File != "ui/electron/links.test.ts" || s.Line != 58 {
		t.Errorf("location = %s:%d", s.File, s.Line)
	}
	s = statByName(t, res, "splitCommand keeps quoted and escaped spaces in one argument")
	if s.Kills != 67 || s.Unique != 28 {
		t.Errorf("splitCommand quoted: kills/unique = %d/%d, want 67/28", s.Kills, s.Unique)
	}
	var zero []string
	for _, f := range strykerFindings(res) {
		if f.Kind == "test_no_unique_kills" {
			zero = append(zero, f.Symbol)
		}
	}
	slices.Sort(zero)
	want := []string{
		"isLoopbackHost knows the loopback names",
		"resolveLinkTarget decodes the percent-encoding markdown adds",
		"resolveLinkTarget resolves a relative path against the session folder, not the app's origin",
		"splitCommand does no shell expansion",
		"splitCommand splits plain words",
	}
	if !slices.Equal(zero, want) {
		t.Errorf("zero-unique tests = %q, want %q", zero, want)
	}
}

// Recount straight from the fixture with different code than the parser.
func TestStrykerKillCountsMatchAnIndependentRecount(t *testing.T) {
	b, err := os.ReadFile(td("stryker-nobail.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Files map[string]struct {
			Mutants []struct{ KilledBy []string }
		}
		TestFiles map[string]struct{ Tests []struct{ ID, Name string } }
	}
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	res := loadStryker(t, "stryker-nobail.json")
	for _, tf := range rep.TestFiles {
		for _, tt := range tf.Tests {
			kills, uniq := 0, 0
			for _, m := range rep.Files["electron/links.ts"].Mutants {
				if slices.Contains(m.KilledBy, tt.ID) {
					kills++
					if len(m.KilledBy) == 1 {
						uniq++
					}
				}
			}
			if s := statByName(t, res, tt.Name); s.Kills != kills || s.Unique != uniq {
				t.Errorf("%s: parser %d/%d, recount %d/%d", tt.Name, s.Kills, s.Unique, kills, uniq)
			}
		}
	}
}

func TestStrykerBailLimitedReportsAreFlagged(t *testing.T) {
	if loadStryker(t, "stryker-nobail.json").BailLimited {
		t.Error("a disableBail run is not bail-limited")
	}
	res := loadStryker(t, "stryker-bail.json")
	if !res.BailLimited {
		t.Fatal("a run where no mutant has two killers is bail-limited")
	}
	n := 0
	for _, f := range strykerFindings(res) {
		if f.Kind == "test_no_unique_kills" {
			n++
			if !strings.Contains(f.Status, "bail-limited") || !strings.Contains(f.Detail, "disableBail") {
				t.Errorf("finding does not carry the bail warning: %+v", f)
			}
		}
	}
	if n == 0 {
		t.Error("expected zero-unique findings in the bail fixture")
	}
}

func TestStrykerSurvivorNamesItsCoveringTests(t *testing.T) {
	fs := strykerFindings(loadStryker(t, "stryker-nobail.json"))
	f := findOne(t, fs, func(f Finding) bool { return f.Kind == "mutant_lived" && f.Line == 40 && f.Col == 15 })
	if !strings.Contains(f.Detail, "MethodExpression") || !strings.Contains(f.Detail, "covered by: resolveLinkTarget") {
		t.Errorf("detail = %q", f.Detail)
	}
}
