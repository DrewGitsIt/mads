package footprint

import "github.com/drewkidwell/mads/pkg/contracts"

// safetyInput is what one item's safety depends on besides its verdict.
type safetyInput struct {
	Checkout bool // checked out in the repo's main folder
	Live     bool // an active mads session works in the folder
	TooNew   bool // moved within the minimum-age guard
	Shallow  bool // the repo is a shallow clone
}

// assignSafety sets Safety, Reasons and Verdict.KeptByEnd on every item
// (docs/FOOTPRINT-DESIGN.md, the safety pseudo-code). A kept item takes its
// safety from the end of its kept-by chain, so items resolve depth-first
// with memoization; a cycle (which the container choice rules out, but a
// guard is cheap) resolves to review.
func assignSafety(items []contracts.FootprintItem, in []safetyInput) {
	byBranch := make(map[string]int, len(items))
	for i := range items {
		byBranch[items[i].Branch] = i
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state := make([]int, len(items))
	var resolve func(i int)
	resolve = func(i int) {
		if state[i] == done {
			return
		}
		if state[i] == visiting {
			// Cycle: decided below by the caller that's still visiting.
			return
		}
		state[i] = visiting
		it := &items[i]
		it.Safety, it.Reasons = "", nil
		if in[i].Checkout {
			it.Safety = contracts.SafetyCheckout
			state[i] = done
			return
		}
		var keepReasons []string
		if in[i].Live {
			keepReasons = append(keepReasons, contracts.ReasonLiveSession)
		}
		if f := it.Folder; f != nil {
			if f.Dirty > 0 {
				keepReasons = append(keepReasons, contracts.ReasonUncommitted)
			}
			if f.Locked {
				keepReasons = append(keepReasons, contracts.ReasonLocked)
			}
		}
		switch it.Verdict.Kind {
		case contracts.VerdictInMain, contracts.VerdictEquivalent:
			it.Safety = contracts.SafetySafe
		case contracts.VerdictKept:
			end, endSafety := it.Verdict.KeptBy, ""
			if j, ok := byBranch[it.Verdict.KeptBy]; ok {
				resolve(j)
				k := &items[j]
				endSafety = k.Safety
				if k.Verdict.Kind == contracts.VerdictKept && k.Verdict.KeptByEnd != "" &&
					(k.Safety == contracts.SafetySafe || k.Safety == contracts.SafetyReview) {
					// k's own safety came from its chain, so its end is ours.
					end = k.Verdict.KeptByEnd
				}
			}
			it.Verdict.KeptByEnd = end
			switch endSafety {
			case contracts.SafetyCheckout, contracts.SafetyKeep, contracts.SafetySafe:
				it.Safety = contracts.SafetySafe
			default: // review, or a cycle / unknown keeper
				it.Safety = contracts.SafetyReview
				it.Reasons = []string{contracts.ReasonKeptByReview}
			}
		case contracts.VerdictUnknown:
			it.Safety = contracts.SafetyKeep // reason shallow, added below
		case contracts.VerdictDiverged:
			it.Safety = contracts.SafetyReview
			it.Reasons = []string{contracts.ReasonDiverged}
		default: // not_in_main
			it.Safety = contracts.SafetyKeep
			it.Reasons = []string{contracts.ReasonUnlanded}
		}
		// Content verdicts can't be trusted in a shallow clone: only an
		// ancestor/landed tip (in_main) may be safe there.
		if in[i].Shallow && it.Verdict.Kind != contracts.VerdictInMain {
			it.Safety = contracts.SafetyKeep
			it.Reasons = append([]string{contracts.ReasonShallow}, it.Reasons...)
		}
		if in[i].TooNew && it.Safety == contracts.SafetySafe {
			it.Safety = contracts.SafetyKeep
			it.Reasons = []string{contracts.ReasonTooNew}
		}
		if len(keepReasons) > 0 {
			if it.Safety == contracts.SafetySafe {
				it.Reasons = nil
			}
			it.Safety = contracts.SafetyKeep
			it.Reasons = append(keepReasons, it.Reasons...)
		}
		state[i] = done
	}
	for i := range items {
		resolve(i)
	}
}
