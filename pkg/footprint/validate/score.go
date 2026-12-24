package validate

import (
	"sort"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
)

// Statuses of one scored branch.
const (
	StatusPass    = "pass"
	StatusFail    = "fail"
	StatusPending = "pending" // would pass once the T3 job answers the card
	StatusMissing = "missing" // the branch doesn't exist in the scratch clone
)

// Placement is where the plan put one branch.
type Placement struct {
	Branch string
	// Present: the branch is an item in the scan.
	Present bool
	// Verdict is the item's content verdict kind, through its keeper when
	// it is kept.
	Verdict string
	// Tier is "t2", "card", "absent" (a branch in no bag counts as absent).
	Tier       string
	BagKey     string
	CardKind   string
	NeedsCheck bool
	Answer     string
	AskOK      bool
	// Reason is the absent reason, or the card's evidence and Ask reason.
	Reason string
	// OwnerTraced: mads can name the session that made the work.
	OwnerTraced bool
	// TracedBy is the branch's own trace source (owner.TracedBy of the item,
	// "" when untraced); Bookmark marks a branch nobody committed to.
	TracedBy string
	Bookmark bool
	// InMainCard: a nobody_claims card for work already in main (asked, never
	// removed passively).
	InMainCard bool
	// OwnerLive: the plan says a live session owns it.
	OwnerLive bool
	// UntouchedSince is the bag's last-touched time.
	UntouchedSince time.Time
}

// Row is one scored branch.
type Row struct {
	Truth
	Placement
	Status string
	// Ideal: a pass that is also the preferred outcome (mesh: absent).
	Ideal bool
}

// Placements maps each scanned branch to where plan put it. t1 bags are
// folder-level and never a branch's placement.
func Placements(snap contracts.Footprint, plan contracts.FootprintPlan) map[string]Placement {
	bagOf := map[string]*contracts.FootprintBag{}
	for i := range plan.Bags {
		b := &plan.Bags[i]
		if b.Tier == contracts.TierT1 {
			continue
		}
		for _, id := range b.Members {
			bagOf[id] = b
		}
	}
	out := map[string]Placement{}
	for _, r := range snap.Repos {
		byBranch := map[string]contracts.FootprintItem{}
		for _, it := range r.Items {
			byBranch[it.Branch] = it
		}
		for _, it := range r.Items {
			p := Placement{Branch: it.Branch, Present: true, Verdict: effectiveVerdict(byBranch, it), Tier: contracts.TierAbsent,
				TracedBy: it.Owner.TracedBy, Bookmark: it.Bookmark}
			if b := bagOf[it.ID]; b != nil {
				p.Tier, p.BagKey = b.Tier, b.Key
				p.UntouchedSince = b.UntouchedSince
				p.OwnerTraced = b.Owner.SessionID != "" || b.Owner.Deleted || b.Owner.TracedBy != ""
				p.OwnerLive = b.Owner.Active
				switch {
				case b.Card != nil:
					p.CardKind, p.NeedsCheck, p.Answer = b.Card.Kind, b.Card.NeedsCheck, b.Card.Answer
					p.InMainCard = b.Card.InMain
					p.AskOK = b.Card.Ask.Available
					p.Reason = b.Card.Evidence
					if b.Card.Ask.Reason != "" {
						if p.Reason != "" {
							p.Reason += " "
						}
						p.Reason += "Ask: " + b.Card.Ask.Reason + "."
					}
				default:
					p.Reason = b.AbsentReason
				}
			}
			out[it.Branch] = p
		}
	}
	return out
}

// effectiveVerdict is the item's verdict kind, following a kept chain to
// the branch that holds the work (a cycle or a missing keeper ends it).
func effectiveVerdict(byBranch map[string]contracts.FootprintItem, it contracts.FootprintItem) string {
	seen := map[string]bool{it.Branch: true}
	for it.Verdict.Kind == contracts.VerdictKept {
		next, ok := byBranch[it.Verdict.KeptBy]
		if !ok || seen[next.Branch] {
			break
		}
		seen[next.Branch] = true
		it = next
	}
	return it.Verdict.Kind
}

// judge scores one placement against its group.
//
// With auto false (the plan's own rules), work already in main that no session
// made counts as handled when the plan asks about it (an in-main nobody_claims
// card, never removed passively): Drew decided untraced work is never cleaned
// up automatically, so asking is the right outcome. With auto true only t2
// counts, which is what P7 scored.
func judge(group string, p Placement, auto bool) (status string, ideal bool) {
	asked := !auto && p.Tier == contracts.TierCard && p.InMainCard && p.CardKind == contracts.CardNobodyClaims && p.Verdict != "" &&
		(p.Verdict == contracts.VerdictInMain || p.Verdict == contracts.VerdictEquivalent)
	pass := func(ok bool) (string, bool) {
		if ok {
			return StatusPass, false
		}
		return StatusFail, false
	}
	isCard := p.Tier == contracts.TierCard
	switch group {
	case GroupInMain:
		return pass(p.Tier == contracts.TierT2 || asked)
	case GroupMerge:
		live := p.Tier == contracts.TierAbsent && (p.OwnerLive || strings.Contains(p.Reason, "is running") || strings.Contains(p.Reason, "is in use"))
		return pass((isCard && p.AskOK) || live)
	case GroupDrop:
		switch {
		case p.Tier == contracts.TierT2 || asked:
			return StatusPass, false
		case isCard && (p.Answer == contracts.AnswerYes || p.Answer == contracts.AnswerMostly):
			return StatusPass, false
		case isCard && p.NeedsCheck && p.Answer == "":
			return StatusPending, false
		}
		return StatusFail, false
	case GroupFootprint:
		return pass(p.Tier == contracts.TierAbsent)
	case GroupAsIs:
		return pass(p.Tier != contracts.TierT2) // never automatic
	case GroupMesh:
		inMain := p.Verdict == contracts.VerdictInMain || p.Verdict == contracts.VerdictEquivalent
		if p.Tier == contracts.TierAbsent {
			return StatusPass, true
		}
		return pass(p.Tier != contracts.TierT2 || inMain)
	case GroupPinned:
		return pass(isCard)
	}
	return StatusFail, false
}

// GroupScore is one group's counts.
type GroupScore struct {
	Group                      string
	Total, Pass, Fail, Pending int
	Missing, Ideal             int
	Tiers                      map[string]int // by tier, present branches
	CardKinds                  map[string]int
	scored                     int
}

// Agreement is Pass over the branches that exist, 0..1 (1 when none exist).
func (g GroupScore) Agreement() float64 {
	if g.scored == 0 {
		return 1
	}
	return float64(g.Pass) / float64(g.scored)
}

// Result is a scored plan.
type Result struct {
	Rows   []Row
	Groups []GroupScore
	// Total is the overall counts across groups.
	Total GroupScore
}

// Score scores every truth branch against the placements.
func Score(truth []Truth, places map[string]Placement) Result { return score(truth, places, false) }

// ScoreAutomatic scores like Score but counts only what passive cleanup would
// do by itself (t2) for the in_main and drop groups: P7's metric.
func ScoreAutomatic(truth []Truth, places map[string]Placement) Result {
	return score(truth, places, true)
}

func score(truth []Truth, places map[string]Placement, auto bool) Result {
	res := Result{}
	byGroup := map[string]*GroupScore{}
	for _, g := range GroupOrder {
		byGroup[g] = &GroupScore{Group: g, Tiers: map[string]int{}, CardKinds: map[string]int{}}
	}
	res.Total = GroupScore{Group: "all", Tiers: map[string]int{}, CardKinds: map[string]int{}}
	for _, t := range truth {
		gs := byGroup[t.Group]
		if gs == nil {
			continue
		}
		row := Row{Truth: t}
		p, ok := places[t.Branch]
		if ok {
			row.Placement = p
			row.Status, row.Ideal = judge(t.Group, p, auto)
		} else {
			row.Placement = Placement{Branch: t.Branch}
			row.Status = StatusMissing
		}
		for _, g := range []*GroupScore{gs, &res.Total} {
			g.Total++
			switch row.Status {
			case StatusPass:
				g.Pass++
				if row.Ideal {
					g.Ideal++
				}
			case StatusFail:
				g.Fail++
			case StatusPending:
				g.Pending++
			case StatusMissing:
				g.Missing++
			}
			if row.Status != StatusMissing {
				g.scored++
				g.Tiers[row.Tier]++
				if row.CardKind != "" {
					g.CardKinds[row.CardKind]++
				}
			}
		}
		res.Rows = append(res.Rows, row)
	}
	for _, g := range GroupOrder {
		res.Groups = append(res.Groups, *byGroup[g])
	}
	return res
}

// Mismatches are the rows that are neither pass nor missing, in group order.
func (r Result) Mismatches() []Row {
	order := map[string]int{}
	for i, g := range GroupOrder {
		order[g] = i
	}
	var out []Row
	for _, row := range r.Rows {
		if row.Status == StatusFail || row.Status == StatusPending {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if order[out[i].Group] != order[out[j].Group] {
			return order[out[i].Group] < order[out[j].Group]
		}
		return out[i].Truth.Branch < out[j].Truth.Branch
	})
	return out
}

// InMainCards answers the second open question: in_main cards appear
// immediately (as built) or only after ForgottenAfter untouched like the
// other cards. It counts the plan's in_main cards each way.
type InMainCards struct {
	// Cards is every card in the plan; InMain the in_main ones.
	Cards, InMain int
	// InMainIdle are in_main cards untouched ForgottenAfter or more: they
	// would still appear under the 14-day alternative.
	InMainIdle int
	// InMainRecent would be absent until they age.
	InMainRecent int
	// CardsAlt is the card total under the alternative.
	CardsAlt int
}

// CountInMain counts the in_main cards in plan as of now.
func CountInMain(plan contracts.FootprintPlan, now time.Time) InMainCards {
	var c InMainCards
	for _, b := range plan.Bags {
		if b.Tier != contracts.TierCard || b.Card == nil {
			continue
		}
		c.Cards++
		if b.Card.Kind != contracts.CardInMain {
			continue
		}
		c.InMain++
		if !b.UntouchedSince.IsZero() && now.Sub(b.UntouchedSince) < footprint.ForgottenAfter {
			c.InMainRecent++
		} else {
			c.InMainIdle++
		}
	}
	c.CardsAlt = c.Cards - c.InMainRecent
	return c
}

// AgedInMain is the second open question's alternative applied to a plan:
// an in_main card whose work was touched within ForgottenAfter becomes
// absent, like the other cards. It returns a copy.
func AgedInMain(plan contracts.FootprintPlan, now time.Time) contracts.FootprintPlan {
	out := plan
	out.Bags = append([]contracts.FootprintBag(nil), plan.Bags...)
	for i := range out.Bags {
		b := &out.Bags[i]
		if b.Tier != contracts.TierCard || b.Card == nil || b.Card.Kind != contracts.CardInMain {
			continue
		}
		if !b.UntouchedSince.IsZero() && now.Sub(b.UntouchedSince) < footprint.ForgottenAfter {
			b.Tier, b.Card = contracts.TierAbsent, nil
			b.AbsentReason = "in_main check waits until untouched 14 days"
		}
	}
	return out
}
