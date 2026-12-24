// Package validate is the Footprint P7 validation harness: it rebuilds the
// 2026-11-25 branch audit in a scratch clone (never the live repo), runs the
// scan and BuildPlan over it, and scores the plan against Drew's decisions
// (docs/FOOTPRINT-DESIGN.md, "Validation (development only)").
package validate

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Ground-truth groups, one per triage decision.
const (
	GroupInMain    = "in_main"   // dropped, already in main (74 ancestry + 16 patch-equal)
	GroupMerge     = "merge"     // delegate-runs, vitest-orphan-guard: Drew wanted them shipped
	GroupDrop      = "drop"      // dropped on purpose, not (known to be) in main
	GroupFootprint = "footprint" // ongoing work, live owner
	GroupAsIs      = "as_is"     // synth-* and mesh-shell-*: left as they are
	GroupMesh      = "mesh"      // mesh / F6 / mobile: another session's
	GroupPinned    = "pinned"    // launchpad-pills, background-reveal
)

// GroupOrder is the order groups are reported in.
var GroupOrder = []string{GroupInMain, GroupMerge, GroupDrop, GroupFootprint, GroupAsIs, GroupMesh, GroupPinned}

// GroupExpect is each group's expected outcome, in words.
var GroupExpect = map[string]string{
	GroupInMain:    "t2 (cleaned up automatically)",
	GroupMerge:     "card with Ask the session available, or absent while its owner is live",
	GroupDrop:      "t2, or a card answered Yes/Mostly",
	GroupFootprint: "absent (live owner)",
	GroupAsIs:      "Keep-able card, or absent; never automatic",
	GroupMesh:      "never automatic unless already in main; ideally absent",
	GroupPinned:    "a card that stays until Drew decides",
}

// DropEntry is one line of the audit's drop file: a branch and the tip it
// had when it was dropped.
type DropEntry struct {
	Branch string
	SHA    string
}

// ParseDropFile reads "<branch> <sha>" lines; blank lines and # comments are
// skipped. A malformed line is an error: a silently skipped branch would
// skew every score.
func ParseDropFile(r io.Reader) ([]DropEntry, error) {
	var out []DropEntry
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 || len(f[1]) < 7 {
			return nil, fmt.Errorf("drop file line %d: want \"<branch> <sha>\", got %q", n, line)
		}
		out = append(out, DropEntry{Branch: f[0], SHA: f[1]})
	}
	return out, sc.Err()
}

// dropGroup are the dropped branches Drew decided on individually; the rest
// of the drop file is the 90 already in main.
var dropGroup = map[string]bool{
	"local-front-door":                   true,
	"nested-delegates":                   true,
	"mesh-net-ui":                        true,
	"mesh-mode-pre-rebase":               true,
	"backup/delegates-record-pre-rebase": true,
	"backup/delegates-ux-pre-rebase":     true,
}

var mergeGroup = map[string]bool{"delegate-runs": true, "vitest-orphan-guard": true}

// Truth is one branch with Drew's decision.
type Truth struct {
	Branch string
	Group  string
	// Dropped: the branch came from the drop file (restored in the scratch
	// clone) rather than being a live local branch.
	Dropped bool
}

// BuildTruth assigns every dropped branch and every live local branch named
// in the triage to a group. Live branches the triage doesn't mention are not
// scored.
func BuildTruth(dropped []DropEntry, live []string) []Truth {
	seen := map[string]bool{}
	var out []Truth
	for _, d := range dropped {
		g := GroupInMain
		switch {
		case mergeGroup[d.Branch]:
			g = GroupMerge
		case dropGroup[d.Branch]:
			g = GroupDrop
		}
		seen[d.Branch] = true
		out = append(out, Truth{Branch: d.Branch, Group: g, Dropped: true})
	}
	sorted := append([]string(nil), live...)
	sort.Strings(sorted)
	for _, b := range sorted {
		if seen[b] {
			continue
		}
		if g := liveGroup(b); g != "" {
			out = append(out, Truth{Branch: b, Group: g})
		}
	}
	return out
}

// liveGroup is the group of a live local branch, "" when the triage didn't
// name it.
func liveGroup(b string) string {
	switch {
	case b == "footprint":
		return GroupFootprint
	case b == "launchpad-pills", b == "background-reveal":
		return GroupPinned
	case strings.HasPrefix(b, "synth-"), strings.HasPrefix(b, "mesh-shell-"):
		return GroupAsIs
	case strings.HasPrefix(b, "mesh-"), strings.HasPrefix(b, "f6-"), strings.HasPrefix(b, "mobile"):
		return GroupMesh
	}
	return ""
}
