package footprint

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSmokeReal scans real repos on this machine, read-only (no fetch), and
// logs totals and timing for a cold and a warm scan. Opt in with
// FOOTPRINT_SMOKE=1; FOOTPRINT_SMOKE_REPOS (colon-separated) overrides the
// default ~/repo/mads and ~/repo/learnanywhere, and "all" scans every
// folder under ~/repo. FOOTPRINT_SMOKE_OUT writes the cold snapshot as JSON.
func TestSmokeReal(t *testing.T) {
	if os.Getenv("FOOTPRINT_SMOKE") == "" {
		t.Skip("set FOOTPRINT_SMOKE=1 to scan real repos")
	}
	home, _ := os.UserHomeDir()
	repos := []string{filepath.Join(home, "repo", "mads"), filepath.Join(home, "repo", "learnanywhere")}
	switch v := os.Getenv("FOOTPRINT_SMOKE_REPOS"); v {
	case "":
	case "all":
		ents, _ := os.ReadDir(filepath.Join(home, "repo"))
		repos = nil
		for _, e := range ents {
			if e.IsDir() {
				repos = append(repos, filepath.Join(home, "repo", e.Name()))
			}
		}
	default:
		repos = strings.Split(v, ":")
	}
	s := NewScanner()
	in := Inputs{MinAge: -1, Repos: repos, MadsHome: filepath.Join(home, ".mads")}
	for _, pass := range []string{"cold", "warm"} {
		start := time.Now()
		fp := s.Scan(context.Background(), in)
		el := time.Since(start)
		gb := func(b int64) float64 { return float64(b) / 1e9 }
		t.Logf("%s scan: %v, %d repos", pass, el.Round(time.Millisecond), len(fp.Repos))
		t.Logf("  safe %d items / %d folders / %.1f GB; review %d / %d / %.1f GB; keep %d / %d / %.1f GB; checkout %d / %.1f GB",
			fp.Totals.Safe.Items, fp.Totals.Safe.Folders, gb(fp.Totals.Safe.Bytes),
			fp.Totals.Review.Items, fp.Totals.Review.Folders, gb(fp.Totals.Review.Bytes),
			fp.Totals.Keep.Items, fp.Totals.Keep.Folders, gb(fp.Totals.Keep.Bytes),
			fp.Totals.Checkout.Items, gb(fp.Totals.Checkout.Bytes))
		if out := os.Getenv("FOOTPRINT_SMOKE_OUT"); out != "" && pass == "cold" {
			raw, _ := json.MarshalIndent(fp, "", " ")
			if err := os.WriteFile(out, raw, 0o644); err != nil {
				t.Error(err)
			}
		}
		if pass == "cold" {
			for _, r := range fp.Repos {
				kinds := map[string]int{}
				for _, it := range r.Items {
					kinds[it.Safety+"/"+it.Verdict.Kind]++
				}
				t.Logf("  %s (%s, %s): %d items %v %s", r.Name, r.Central.Ref, r.Central.Source, len(r.Items), kinds, r.Error)
			}
			for _, n := range fp.Notes {
				t.Logf("  note: %s", n)
			}
		}
	}
}
