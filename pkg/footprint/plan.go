package footprint

import (
	"context"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// Passive-cleanup timings (docs/FOOTPRINT-DESIGN.md).
const (
	// FolderLiveWindow: a live session's folder written within this long is
	// live (B-live). It is also how long a folder must sit idle before T1
	// clears its rebuildable directories.
	FolderLiveWindow = 7 * 24 * time.Hour
	// ForgottenAfter: work not in main and untouched this long is forgotten
	// and earns a card.
	ForgottenAfter = 14 * 24 * time.Hour
)

// Resume statuses, mirroring providers/provider.ResumeState so this package
// stays independent of providers. footprintdata maps one to the other.
const (
	ResumeAvailable = "available"
	ResumeExpiring  = "expiring"
	ResumeExpired   = "expired"
	ResumeUnknown   = "unknown"
)

// ResumeState is "can this session still resume?" in footprint's terms.
type ResumeState struct {
	// Status is a Resume* const; anything unrecognised counts as unknown.
	Status string
	// ExpiresAt is when the harness deleted (or deletes) the conversation;
	// nil when unknown.
	ExpiresAt *time.Time
}

// BuildPlan judges every piece of work in snap and says what passive cleanup
// would do or ask (docs/FOOTPRINT-DESIGN.md: bags, tiers, B-live). It is
// read-only and pure over snap and in, apart from one process-table read when
// a live session's folder needs the "is anything running in it" check; in.Now
// pins the clock. (Plan, in cleanup.go, is the cleanup dialog's.)
//
// Classification of each work bag, in order (the first rule that matches
// wins; see classify):
//
//  1. absent: the root branch is checked out in the main folder.
//  2. absent: a member folder is live (B-live, folderLive).
//  3. t2: every member is in main (in_main/equivalent, directly or through
//     its keeper), the repo is not shallow, every folder is clean and
//     unlocked, no member is inside the minimum-age guard, and every member
//     is traced to something that made it (see claimed). Action remove. Keep
//     never stops t2. In main but untraced: card nobody_claims with InMain
//     (primary clean_up, no 14-day wait), never removed passively.
//  4. absent: the repo is shallow (content verdicts can't be trusted).
//  5. absent: a member's owning session is live. Cards are session-wide, so
//     a live session's not-in-main work never makes one.
//  6. card in_main: a member is diverged, or unknown (and the repo isn't
//     shallow): "is it already in main?", NeedsCheck until the T3 job (P8).
//  7. card still_going: not in main, untouched 14+ days, owner traced.
//  8. card nobody_claims: the same, owner untraced.
//  9. absent: anything else, with a reason (not forgotten yet, ...).
//
// A card whose work has a Keep that isn't stale for the bag's tips becomes
// absent ("Kept by you").
//
// T1 is folder-level and independent of the above: every non-checkout
// folder with rebuildable bytes that is not live and was last written 7+
// days ago gets its own bag, Tier t1, Key "t1:<folder>", Action
// clear_rebuildables, listed right after its work's bag. Folders of a t2 bag
// get none (the whole folder goes).
func BuildPlan(ctx context.Context, snap contracts.Footprint, in Inputs) contracts.FootprintPlan {
	now := in.now()
	pe := newPlanEnv(ctx, in, now)
	plan := contracts.FootprintPlan{Bags: []contracts.FootprintBag{}, ScannedAt: snap.ScannedAt}
	plan.Notes = append(plan.Notes, snap.Notes...)

	repos := append([]contracts.FootprintRepo(nil), snap.Repos...)
	sort.SliceStable(repos, func(i, j int) bool { return repos[i].Path < repos[j].Path })
	for _, r := range repos {
		if r.Error != "" {
			continue
		}
		for _, g := range groupBags(r.Items) {
			bag := pe.classify(r, g)
			pe.applyCheck(r, &bag)
			plan.Bags = append(plan.Bags, bag)
			if bag.Tier == contracts.TierT2 {
				continue
			}
			for _, mi := range g.Members {
				if t1, ok := pe.t1(r, r.Items[mi]); ok {
					plan.Bags = append(plan.Bags, t1)
				}
			}
		}
	}
	if pe.procErr != nil {
		plan.Notes = append(plan.Notes, fmt.Sprintf("couldn't check running processes (%v): folders of running sessions were treated as in use", pe.procErr))
	}
	return plan
}

// planEnv is one BuildPlan's shared facts.
type planEnv struct {
	ctx    context.Context
	in     Inputs
	now    time.Time
	minAge time.Duration
	hints  map[string]*SessionHint
	dirs   map[string][]string // session ID -> canonical dirs
	keeps  map[string]contracts.FootprintKeep
	checks map[string]contracts.FootprintBagCheck

	procOnce sync.Once
	procs    map[int]string
	procErr  error
}

func newPlanEnv(ctx context.Context, in Inputs, now time.Time) *planEnv {
	pe := &planEnv{ctx: ctx, in: in, now: now, hints: map[string]*SessionHint{}, dirs: map[string][]string{}, keeps: map[string]contracts.FootprintKeep{}, checks: map[string]contracts.FootprintBagCheck{}}
	pe.minAge = in.MinAge
	if pe.minAge == 0 {
		pe.minAge = DefaultMinAge
	}
	for i := range in.Sessions {
		s := &in.Sessions[i]
		if s.ID != "" {
			pe.hints[s.ID] = s
		}
		for _, d := range s.Dirs {
			if d != "" && s.Active {
				pe.dirs[s.ID] = append(pe.dirs[s.ID], canonPath(d))
			}
		}
	}
	for _, k := range in.Keeps {
		pe.keeps[k.Repo+"\x00"+k.BagKey] = k
	}
	for _, c := range in.Checks {
		pe.checks[c.Repo+"\x00"+c.BagKey] = c
	}
	return pe
}

// applyCheck fills a t2 or card bag's Name, and an in_main card's answer,
// evidence and primary button, from the cached T3 check. The name applies
// while the bag's member tips are unchanged, whatever central did; the
// answer only while the central tip is also unchanged. A name-only check
// leaves an in_main card needing its answer.
func (pe *planEnv) applyCheck(r contracts.FootprintRepo, bag *contracts.FootprintBag) {
	if bag.Tier != contracts.TierT2 && bag.Tier != contracts.TierCard {
		return
	}
	c, ok := pe.checks[bag.Repo+"\x00"+bag.Key]
	if !ok {
		return
	}
	if c.NameFreshFor(bag.Tips) {
		bag.Name = c.Name
	}
	card := bag.Card
	if card == nil || card.Kind != contracts.CardInMain || !c.AnswerFreshFor(bag.Tips, r.Central.SHA) {
		return
	}
	card.Answer, card.Evidence, card.NeedsCheck = c.Answer, c.Evidence, false
	switch c.Answer {
	case contracts.AnswerYes, contracts.AnswerMostly:
		card.Primary = contracts.PrimaryCleanUp
	default:
		card.Primary = contracts.PrimaryKeep
	}
}

// ownerLive: the owning session is running, per the scan or (fresher) the
// hints BuildPlan was given.
func (pe *planEnv) ownerLive(o contracts.FootprintOwner) bool {
	if o.Active {
		return true
	}
	h := pe.hints[o.SessionID]
	return o.SessionID != "" && h != nil && h.Active
}

// traced: mads knows which session made it (a deleted one still counts: the
// ledger kept its name).
func traced(o contracts.FootprintOwner) bool {
	return o.SessionID != "" || o.Deleted || o.TracedBy != ""
}

// processInside reads the process table once per plan.
func (pe *planEnv) processInside(folder string) (bool, error) {
	pe.procOnce.Do(func() {
		ctx, cancel := context.WithTimeout(pe.ctx, liveTimeout)
		defer cancel()
		pe.procs, pe.procErr = processCwds(ctx)
	})
	if pe.procErr != nil {
		return true, pe.procErr // can't tell: treat as live
	}
	root, self := canonicalPath(folder), os.Getpid()
	for pid, cwd := range pe.procs {
		if pid != self && pathWithin(root, cwd) {
			return true, nil
		}
	}
	return false, nil
}

// lastWrite is the folder's newest known write: the disk walk's and the
// touch ledger's, whichever is later. ok is false when neither is known.
func (pe *planEnv) lastWrite(it contracts.FootprintItem) (t time.Time, ok bool) {
	f := it.Folder
	if f == nil {
		return t, false
	}
	if f.LastWriteAt != nil {
		t, ok = *f.LastWriteAt, true
	}
	if lo, found := pe.in.FolderOwners[f.Path]; found && !lo.LastAt.IsZero() && lo.LastAt.After(t) {
		t, ok = lo.LastAt, true
	}
	return t, ok
}

// folderLive is B-live (docs/FOOTPRINT-DESIGN.md): a folder is live when its
// owning session is live and either it was written in the last 7 days, or a
// process has its working directory inside it, or it is one of the session's
// own dir / cwd / worktree_dir. A folder whose last write is unknown counts
// as written just now; an error reading the process table counts as a
// process being there. A branch without a folder, or whose folder is gone,
// is never live.
func (pe *planEnv) folderLive(it contracts.FootprintItem) bool {
	f := it.Folder
	if f == nil || f.Missing {
		return false
	}
	root := canonPath(f.Path)
	// A live session's own dir/cwd/worktree_dir: the folder is it, or holds
	// it (the session works in the folder).
	for _, ds := range pe.dirs {
		for _, d := range ds {
			if within(d, root) {
				return true
			}
		}
	}
	if !pe.ownerLive(it.Owner) {
		return false
	}
	if t, ok := pe.lastWrite(it); !ok || pe.now.Sub(t) < FolderLiveWindow {
		return true
	}
	live, _ := pe.processInside(f.Path)
	return live
}

// tooNew: the item's branch moved within the minimum-age guard.
func (pe *planEnv) tooNew(it contracts.FootprintItem) bool {
	return pe.minAge > 0 && pe.now.Sub(it.MovedAt) < pe.minAge
}

// effective is the verdict kind that decides a member: its own, or, for a
// kept branch, its chain root's (the work is wherever its keeper is).
func effective(items []contracts.FootprintItem, g bagGroup, i int) string {
	if items[i].Verdict.Kind == contracts.VerdictKept {
		if k := items[g.Root].Verdict.Kind; k != contracts.VerdictKept {
			return k
		}
	}
	return items[i].Verdict.Kind
}

// classify judges one work bag (see BuildPlan for the rules).
func (pe *planEnv) classify(r contracts.FootprintRepo, g bagGroup) contracts.FootprintBag {
	items := r.Items
	root := items[g.Root]
	bag := contracts.FootprintBag{
		Key: root.Branch, Repo: r.Path,
		Members: []string{}, Tips: map[string]string{},
	}
	var (
		dirty    int
		locked   bool
		tooNew   bool
		liveName string
		owners   []contracts.FootprintOwner
	)
	for _, i := range g.Members {
		it := items[i]
		bag.Members = append(bag.Members, it.ID)
		bag.Tips[it.Branch] = it.Tip
		if it.MovedAt.After(bag.UntouchedSince) {
			bag.UntouchedSince = it.MovedAt
		}
		owners = append(owners, it.Owner)
		if f := it.Folder; f != nil && !f.Missing {
			if f.Bytes > 0 && !f.Primary {
				bag.Bytes += f.Bytes
			}
			dirty += f.Dirty
			if f.Dirty > 0 {
				if bag.Uncommitted == nil {
					bag.Uncommitted = map[string]string{}
				}
				bag.Uncommitted[it.ID] = f.DirtyFingerprint
			}
			locked = locked || f.Locked
			if f.LastWriteAt != nil && f.LastWriteAt.After(bag.UntouchedSince) {
				bag.UntouchedSince = *f.LastWriteAt
			}
		}
		if pe.tooNew(it) {
			tooNew = true
		}
		if liveName == "" && pe.folderLive(it) {
			liveName = it.Branch
		}
	}
	bag.Owner = bagOwner(root, g.RootCheckout, owners)
	if dirty > 0 {
		noun, pron := "change", "it"
		if dirty > 1 {
			noun, pron = "changes", "them"
		}
		bag.Warnings = []string{fmt.Sprintf("%d uncommitted %s: Clean up discards %s", dirty, noun, pron)}
	}
	absent := func(why string) contracts.FootprintBag {
		bag.Tier, bag.AbsentReason = contracts.TierAbsent, why
		return bag
	}

	// 1, 2: off limits.
	if g.RootCheckout {
		return absent(fmt.Sprintf("kept by %s, checked out in the main folder", root.Branch))
	}
	if liveName != "" {
		return absent(fmt.Sprintf("%s's folder is in use", liveName))
	}

	// Verdicts.
	var inMain, notInMain, diverged, unknown int
	for _, i := range g.Members {
		switch effective(items, g, i) {
		case contracts.VerdictInMain, contracts.VerdictEquivalent:
			inMain++
		case contracts.VerdictNotInMain:
			notInMain++
		case contracts.VerdictDiverged:
			diverged++
		default:
			unknown++
		}
	}

	// 3: t2.
	if inMain == len(g.Members) {
		switch {
		case r.Shallow:
			return absent("shallow clone: can't be sure the work is in main")
		case dirty > 0:
			return absent("its commits are in main, but a folder has uncommitted changes")
		case locked:
			return absent("its commits are in main, but a folder is locked")
		case tooNew:
			return absent("inside the age guard: the branch moved within the last day")
		}
		if !pe.claimed(items, g) {
			return pe.unclaimedInMain(bag, owners)
		}
		bag.Tier, bag.Action = contracts.TierT2, contracts.CleanupRemove
		return bag
	}

	// 4, 5: no card.
	if r.Shallow {
		return absent("shallow clone: can't tell whether it's in main")
	}
	for _, o := range owners {
		if pe.ownerLive(o) {
			bag.Owner.Active = true
			return absent(fmt.Sprintf("%s is running", ownerLabel(o)))
		}
	}

	// 6-8: cards.
	idle := pe.now.Sub(bag.UntouchedSince)
	card := &contracts.FootprintCard{Primary: contracts.PrimaryKeep}
	switch {
	case diverged > 0 || unknown > 0:
		card.Kind, card.NeedsCheck = contracts.CardInMain, true
	case notInMain == 0:
		return absent("can't tell whether it's in main")
	case bag.UntouchedSince.IsZero():
		return absent("not in main, but nothing says when it was last touched")
	case idle < ForgottenAfter:
		if dirty > 0 {
			return absent(fmt.Sprintf("uncommitted, not forgotten yet: untouched %s", days(idle)))
		}
		return absent(fmt.Sprintf("not in main, not forgotten yet: untouched %s", days(idle)))
	case traced(bag.Owner):
		card.Kind = contracts.CardStillGoing
		card.Evidence = fmt.Sprintf("Not in main, untouched %s. %s is asleep.", days(idle), ownerLabel(bag.Owner))
	default:
		card.Kind = contracts.CardNobodyClaims
		card.Evidence = fmt.Sprintf("Not in main, untouched %s. No session made it.", days(idle))
	}
	card.Ask = pe.ask(bag.Owner)

	// Keep: the user said leave it alone, until a tip moves.
	if k, ok := pe.keeps[bag.Repo+"\x00"+bag.Key]; ok && !k.StaleFor(bag.Tips) {
		return absent("kept by you")
	}
	bag.Tier, bag.Card = contracts.TierCard, card
	return bag
}

// claimed: every member of the bag is traced to something that made it, so
// passive cleanup may remove it without asking. A bookmark (a branch nobody
// committed to) traced only by its tip commit doesn't count: the tip belongs
// to whoever made that main commit, not to whoever made the bookmark. A
// harness-named bookmark (worktree-agent-*, mads/session/<id>, mads/<task>)
// or one whose folder a session is known to work in does.
func (pe *planEnv) claimed(items []contracts.FootprintItem, g bagGroup) bool {
	for _, i := range g.Members {
		o := items[i].Owner
		if !traced(o) {
			return false
		}
		if items[i].Bookmark && o.TracedBy != contracts.TracedHarnessName &&
			o.TracedBy != contracts.TracedHint && o.TracedBy != contracts.TracedLedger {
			return false
		}
	}
	return true
}

// unclaimedInMain is the card for work that is already in main but that no
// session made (or whose only link is a bookmark's borrowed tip). Nothing
// would be lost, so Clean up is the emphasised button; the 14-day wait of a
// not-in-main nobody_claims card doesn't apply. Passive cleanup never removes
// it by itself.
func (pe *planEnv) unclaimedInMain(bag contracts.FootprintBag, owners []contracts.FootprintOwner) contracts.FootprintBag {
	absent := func(why string) contracts.FootprintBag {
		bag.Tier, bag.AbsentReason = contracts.TierAbsent, why
		return bag
	}
	for _, o := range owners {
		if pe.ownerLive(o) {
			bag.Owner.Active = true
			return absent(fmt.Sprintf("%s is running", ownerLabel(o)))
		}
	}
	// Whoever recorded a bookmark's tip didn't make the bookmark.
	bag.Owner = contracts.FootprintOwner{Kind: contracts.OwnerUnknown}
	card := &contracts.FootprintCard{
		Kind: contracts.CardNobodyClaims, InMain: true, Primary: contracts.PrimaryCleanUp,
		Evidence: "In main. No session made it.",
		Ask:      contracts.FootprintAsk{Reason: "No session made this"},
	}
	if k, ok := pe.keeps[bag.Repo+"\x00"+bag.Key]; ok && !k.StaleFor(bag.Tips) {
		return absent("kept by you")
	}
	bag.Tier, bag.Card = contracts.TierCard, card
	return bag
}

// t1 is the folder-level entry: rebuildable directories in a folder that is
// not a checkout, not live, and last written 7+ days ago.
func (pe *planEnv) t1(r contracts.FootprintRepo, it contracts.FootprintItem) (contracts.FootprintBag, bool) {
	f := it.Folder
	if f == nil || f.Missing || f.Primary || it.Safety == contracts.SafetyCheckout || f.RebuildableBytes <= 0 {
		return contracts.FootprintBag{}, false
	}
	last, ok := pe.lastWrite(it)
	if !ok || pe.now.Sub(last) < FolderLiveWindow || pe.folderLive(it) {
		return contracts.FootprintBag{}, false
	}
	return contracts.FootprintBag{
		Key: "t1:" + f.Path, Repo: r.Path,
		Members: []string{it.ID}, Owner: it.Owner, Bytes: f.RebuildableBytes,
		Tips:           map[string]string{it.Branch: it.Tip},
		UntouchedSince: last,
		Tier:           contracts.TierT1, Action: contracts.CleanupClearRebuildables,
	}, true
}

// bagOwner is the root's owner when mads can trace it, else the traced owner
// most members share (ties: first by session ID), else the root's (or, for a
// checkout root, the first member's).
func bagOwner(root contracts.FootprintItem, rootCheckout bool, members []contracts.FootprintOwner) contracts.FootprintOwner {
	if !rootCheckout && traced(root.Owner) {
		return root.Owner
	}
	count := map[string]int{}
	first := map[string]contracts.FootprintOwner{}
	for _, o := range members {
		if !traced(o) {
			continue
		}
		k := o.SessionID + "\x00" + o.SessionName
		count[k]++
		if _, ok := first[k]; !ok {
			first[k] = o
		}
	}
	best, bestN := "", 0
	for k, n := range count {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	if bestN > 0 {
		return first[best]
	}
	if !rootCheckout {
		return root.Owner
	}
	if len(members) > 0 {
		return members[0]
	}
	return contracts.FootprintOwner{Kind: contracts.OwnerNone}
}

func ownerLabel(o contracts.FootprintOwner) string {
	if o.SessionName != "" {
		return o.SessionName
	}
	return "the session"
}

// ask says whether "Ask the session" works for a card owned by o.
func (pe *planEnv) ask(o contracts.FootprintOwner) contracts.FootprintAsk {
	switch {
	case o.Deleted:
		return contracts.FootprintAsk{Reason: "Session was deleted"}
	case !traced(o):
		return contracts.FootprintAsk{Reason: "No session made this"}
	}
	if st, ok := pe.in.ResumeStates[o.SessionID]; ok && st.Status == ResumeExpired {
		if st.ExpiresAt != nil && !st.ExpiresAt.IsZero() {
			return contracts.FootprintAsk{Reason: "Its conversation expired " + st.ExpiresAt.Format("Jan 2")}
		}
		return contracts.FootprintAsk{Reason: "Its conversation expired"}
	}
	return contracts.FootprintAsk{Available: true}
}

func days(d time.Duration) string {
	n := int(d / (24 * time.Hour))
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}
