package validate

import (
	"fmt"
	"sort"
	"strings"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
)

// Block markers: the harness rewrites only what's between them in the
// write-up, so the prose around it is the author's.
const (
	BlockBegin = "<!-- footprint-validate:results:begin -->"
	BlockEnd   = "<!-- footprint-validate:results:end -->"
)

func pct(p, n int) string {
	if n == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(p)/float64(n))
}

func esc(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ") }

func actual(p Placement) string {
	switch {
	case !p.Present:
		return "missing"
	case p.Tier == contracts.TierCard:
		s := "card " + p.CardKind
		if p.NeedsCheck {
			s += " (needs check)"
		}
		if p.AskOK {
			s += ", Ask ok"
		}
		return s
	}
	return p.Tier
}

func scoreTable(b *strings.Builder, r Result) {
	b.WriteString("| Group | Expected | Branches | Pass | Pending | Fail | Missing | Agreement |\n|---|---|---|---|---|---|---|---|\n")
	for _, g := range r.Groups {
		fmt.Fprintf(b, "| %s | %s | %d | %d | %d | %d | %d | %s |\n", g.Group, esc(GroupExpect[g.Group]), g.Total, g.Pass, g.Pending, g.Fail, g.Missing, pct(g.Pass, g.scored))
	}
	t := r.Total
	fmt.Fprintf(b, "| **all** |  | %d | %d | %d | %d | %d | **%s** |\n", t.Total, t.Pass, t.Pending, t.Fail, t.Missing, pct(t.Pass, t.scored))
	fmt.Fprintf(b, "\nPending counted as agreement: %s.\n", pct(t.Pass+t.Pending, t.scored))
}

func tiersLine(g GroupScore) string {
	var parts []string
	for _, k := range []string{contracts.TierT2, contracts.TierCard, contracts.TierAbsent} {
		if g.Tiers[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", k, g.Tiers[k]))
		}
	}
	return strings.Join(parts, ", ")
}

// Markdown renders the Results section of the write-up.
func (r Report) Markdown() string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }
	w("Run at %s; plan clock %s.\n\n", r.RunAt.Format("2006-01-02 15:04 MST"), planNow(r))
	w("### Scratch clone\n\n")
	w("- Path `%s` (shared clone of the live repo; origin `%s`).\n", r.Setup.Scratch, r.Setup.Origin)
	w("- %d of %d dropped branches restored; %d live local branches recreated; no worktrees (the dropped ones had their folders removed, and the live ones are not recreated), so every branch is folderless.\n", len(r.Setup.Restored), len(r.Setup.Restored)+len(r.Setup.Missing)+len(r.Setup.Clashes), len(r.Setup.Live))
	if r.Opts.DataURL == "" {
		w("- Owners: no Data Service, so every owner is `none` (the harness-name rule still applies).\n")
	} else {
		w("- Owners: sessions, hints and commit records from a Data Service (%d sessions listed) serving a copy of the live database; the touch ledger is keyed on folder paths and the clone has no matching folders, so it contributes nothing here.\n", len(r.InSessions()))
		for _, n := range r.Notes {
			w("- Data note: %s\n", n)
		}
	}
	if len(r.Setup.Missing) == 0 {
		w("- Missing objects: none.\n")
	} else {
		w("- Missing objects (commit no longer in the live object store):\n")
		for _, m := range r.Setup.Missing {
			w("  - `%s` %s\n", m.Branch, m.SHA)
		}
	}
	if len(r.Setup.Clashes) > 0 {
		w("- Dropped names that also exist live (live tip used): %s.\n", strings.Join(r.Setup.Clashes, ", "))
	}
	if r.RefsBefore == r.RefsAfter && r.CountsBefore == r.CountsAfter {
		w("- Live repo untouched: ref hash `%s` and `count-objects -v` identical before and after.\n", r.RefsBefore[:16])
	} else {
		w("- **LIVE REPO CHANGED**: refs %s -> %s; counts before:\n```\n%s\n```\nafter:\n```\n%s\n```\n", r.RefsBefore[:16], r.RefsAfter[:16], r.CountsBefore, r.CountsAfter)
	}
	tiers := map[string]int{}
	for _, bag := range r.Plan.Bags {
		tiers[bag.Tier]++
	}
	w("- Plan: %d bags (t2 %d, card %d, absent %d, t1 %d).\n", len(r.Plan.Bags), tiers[contracts.TierT2], tiers[contracts.TierCard], tiers[contracts.TierAbsent], tiers[contracts.TierT1])

	w("\n### Plan's own rules (A): t2 needs a traced owner; untraced work in main is asked about\n\n")
	scoreTable(&b, r.A)
	w("\nWhere each group landed: ")
	var parts []string
	for _, g := range r.A.Groups {
		if g.Total > 0 {
			parts = append(parts, fmt.Sprintf("%s: %s", g.Group, tiersLine(g)))
		}
	}
	w("%s.\n", strings.Join(parts, "; "))
	if g := r.A.Groups[indexOf(GroupMesh)]; g.Total > 0 {
		w("\nMesh/F6 branches that are absent (the ideal): %d of %d.\n", g.Ideal, g.scored)
	}

	w("\n### Automatic only: what passive cleanup does without a click\n\n")
	w("Same plan, but the in_main and drop groups pass only when the branch is t2 (P7's metric); an in-main nobody_claims card counts as a miss.\n\n")
	scoreTable(&b, r.Auto)

	w("\n### Who made the dropped branches\n\n")
	traceTable(&b, r)

	w("\n### Mismatches\n\n")
	mm := r.A.Mismatches()
	if len(mm) == 0 {
		w("None.\n")
	} else {
		w("| Branch | Group | Expected | Actual | Status | Verdict | Plan's reason |\n|---|---|---|---|---|---|---|\n")
		for _, row := range mm {
			w("| `%s` | %s | %s | %s | %s | %s | %s |\n", row.Truth.Branch, row.Group, esc(GroupExpect[row.Group]), actual(row.Placement), row.Status, row.Verdict, esc(row.Reason))
		}
	}
	var asked []string
	for _, row := range r.A.Rows {
		if row.Status == StatusPass && row.InMainCard {
			asked = append(asked, row.Truth.Branch)
		}
	}
	sort.Strings(asked)
	w("\nBranches that pass by being asked about (an in-main nobody_claims card, Clean up emphasised, never automatic): %d.", len(asked))
	if n := len(asked); n > 0 && n <= 120 {
		w(" `%s`.", strings.Join(asked, "`, `"))
	}
	w("\n")

	m := r.InMain
	w("\n### Second open question: in_main cards immediately, or after 14 days untouched\n\n")
	w("| | Cards | of which in_main |\n|---|---|---|\n")
	w("| Immediately (as built) | %d | %d |\n", m.Cards, m.InMain)
	w("| After 14 days untouched | %d | %d |\n", m.CardsAlt, m.InMainIdle)
	w("\n%d in_main cards are untouched 14+ days and would still appear; %d are newer and would stay absent until they age.\n", m.InMainIdle, m.InMainRecent)
	w("\nScored with the 14-day rule (A otherwise): %s agreement (A: %s); pass %d, pending %d, fail %d.\n", pct(r.C.Total.Pass, r.C.Total.scored), pct(r.A.Total.Pass, r.A.Total.scored), r.C.Total.Pass, r.C.Total.Pending, r.C.Total.Fail)
	w("\nin_main cards in A: ")
	var cards []string
	for _, bag := range r.Plan.Bags {
		if bag.Tier == contracts.TierCard && bag.Card != nil && bag.Card.Kind == contracts.CardInMain {
			cards = append(cards, fmt.Sprintf("`%s` (untouched since %s)", bag.Key, bag.UntouchedSince.Format("2006-01-02")))
		}
	}
	w("%s.\n", strings.Join(cards, ", "))
	return b.String()
}

func indexOf(g string) int {
	for i, x := range GroupOrder {
		if x == g {
			return i
		}
	}
	return 0
}

func planNow(r Report) string {
	if r.Opts.Now.IsZero() {
		return r.RunAt.Format("2006-01-02 15:04")
	}
	return r.Opts.Now.Format("2006-01-02 15:04")
}

// Splice replaces the block between the markers in doc with block, or, when
// doc has no markers, appends them with the block. Malformed markers are an error.
func Splice(doc, block string) (string, error) {
	i, j := strings.Index(doc, BlockBegin), strings.Index(doc, BlockEnd)
	wrapped := BlockBegin + "\n\n" + strings.TrimRight(block, "\n") + "\n\n" + BlockEnd
	switch {
	case i < 0 && j < 0:
		return strings.TrimRight(doc, "\n") + "\n\n" + wrapped + "\n", nil
	case i < 0 || j < i:
		return "", fmt.Errorf("results markers are malformed")
	}
	return doc[:i] + wrapped + doc[j+len(BlockEnd):], nil
}

// InSessions is the sessions the run was given (hints), for the report.
func (r Report) InSessions() []footprint.SessionHint { return r.Sessions }

// traceTable counts the in_main group's branches by how mads traced them and
// where they landed.
func traceTable(b *strings.Builder, r Report) {
	type cell struct{ t2, card, other int }
	by := map[string]*cell{}
	var untraced []string
	total := 0
	for _, row := range r.A.Rows {
		if row.Group != GroupInMain || row.Status == StatusMissing {
			continue
		}
		total++
		k := row.TracedBy
		if k == "" {
			k = "untraced"
			untraced = append(untraced, row.Truth.Branch)
		}
		if row.Bookmark && k == contracts.TracedCommit {
			k = "commit, bookmark"
		}
		c := by[k]
		if c == nil {
			c = &cell{}
			by[k] = c
		}
		switch row.Tier {
		case contracts.TierT2:
			c.t2++
		case contracts.TierCard:
			c.card++
		default:
			c.other++
		}
	}
	fmt.Fprintf(b, "Of the %d dropped-as-in-main branches that exist in the clone:\n\n| Traced by | Branches | t2 | card | other |\n|---|---|---|---|---|\n", total)
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	traced := 0
	for _, k := range keys {
		c := by[k]
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d |\n", k, c.t2+c.card+c.other, c.t2, c.card, c.other)
		if k != "untraced" {
			traced += c.t2 + c.card + c.other
		}
	}
	named := 0
	for _, row := range r.A.Rows {
		if row.Group == GroupInMain && row.Status != StatusMissing && row.TracedBy == contracts.TracedCommit &&
			(strings.HasPrefix(row.Truth.Branch, "worktree-agent-") || strings.HasPrefix(row.Truth.Branch, "mads/")) {
			named++
		}
	}
	missingNamed := 0
	for _, m := range r.Setup.Missing {
		if strings.HasPrefix(m.Branch, "worktree-agent-") {
			missingNamed++
		}
	}
	fmt.Fprintf(b, "\n%d of %d are traced to a session or a harness. Commit records are tried before names, so a branch like `worktree-agent-*` whose tip was recorded shows as commit-traced: %d of the commit-traced also carry a harness name. %d of the branches missing from the clone are `worktree-agent-*` and would be traced by name alone. ", traced, total, named, missingNamed)
	sort.Strings(untraced)
	if len(untraced) > 0 && len(untraced) <= 120 {
		fmt.Fprintf(b, "Untraced: `%s`.\n", strings.Join(untraced, "`, `"))
	} else {
		b.WriteString("\n")
	}
}
