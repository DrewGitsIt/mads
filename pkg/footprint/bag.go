package footprint

import (
	"sort"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// bagGroup is one piece of work inside a repo: a root branch and the
// non-checkout branches whose kept-by chain ends at it
// (docs/FOOTPRINT-DESIGN.md, "The bag"). Indices point into the repo's
// Items.
type bagGroup struct {
	Root int
	// RootCheckout: the root is checked out in the repo's main folder. It is
	// never a member (checkouts are never removed or listed), but work kept
	// by it still forms a group, which is always absent: that work lives in
	// the branch the main folder has checked out.
	RootCheckout bool
	// Members are item indices: the root first (unless it is a checkout),
	// then the rest sorted by branch name.
	Members []int
}

// groupBags groups a repo's items by the end of their kept-by chain: an item
// whose verdict is kept joins the bag of the branch its chain ends at; any
// other item is the root of its own (possibly single-branch) bag. The chain
// is followed through Verdict.KeptBy rather than read from KeptByEnd alone,
// because assignSafety stops KeptByEnd at a keeper whose own safety is
// "keep" (dirty, live), while the work is still one bag. A cycle or a keeper
// that isn't an item ends the chain where it breaks.
//
// Groups come back sorted by root branch name, so the plan is deterministic.
func groupBags(items []contracts.FootprintItem) []bagGroup {
	byBranch := make(map[string]int, len(items))
	for i := range items {
		byBranch[items[i].Branch] = i
	}
	rootOf := func(i int) int {
		seen := map[int]bool{i: true}
		for items[i].Verdict.Kind == contracts.VerdictKept {
			next, ok := byBranch[items[i].Verdict.KeptBy]
			if !ok || seen[next] {
				break
			}
			seen[next] = true
			i = next
		}
		return i
	}
	groups := map[int]*bagGroup{}
	for i := range items {
		if items[i].Safety == contracts.SafetyCheckout {
			continue
		}
		r := rootOf(i)
		g := groups[r]
		if g == nil {
			g = &bagGroup{Root: r, RootCheckout: items[r].Safety == contracts.SafetyCheckout}
			groups[r] = g
		}
		g.Members = append(g.Members, i)
	}
	out := make([]bagGroup, 0, len(groups))
	for _, g := range groups {
		root := g.Root
		sort.SliceStable(g.Members, func(a, b int) bool {
			ia, ib := g.Members[a], g.Members[b]
			if (ia == root) != (ib == root) {
				return ia == root
			}
			return items[ia].Branch < items[ib].Branch
		})
		out = append(out, *g)
	}
	sort.Slice(out, func(a, b int) bool { return items[out[a].Root].Branch < items[out[b].Root].Branch })
	return out
}
