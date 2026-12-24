package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/pkg/footprintdata"
)

const footprintUsage = `mads footprint — what agents left in your repos (read-only)

  mads footprint [--json] [--fetch] [-data URL] [path...]

Scans each repo's branches and worktree folders and says whether the work
is in the repo's central branch and what is safe to clean up — the same
scan as the app's Footprint page (docs/FOOTPRINT-DESIGN.md). Never deletes
anything; cleanup is the app's, where every delete asks.

paths are anywhere inside repos. With none, the repos are every workspace
repo and session / subagent folder the Data Service knows (-data, default
http://localhost:17374), else the current directory. Session ownership and
liveness come from the Data Service whenever it is reachable.

  --json   print the snapshot as JSON (contracts.Footprint)
  --fetch  fetch each repo's remote first (parallel, bounded per repo)

  mads footprint plan [--json] [--fetch] [-data URL] [path...]

Read-only: runs the same scan, then says what passive cleanup would do for
each piece of work (a root branch plus the branches it keeps): its tier
(t1 clear rebuildables, t2 remove, card = a Needs you card, absent = nothing),
the card kind or action, size, owner and why. Keeps from the Data Service
suppress cards. Nothing is deleted, archived or changed.

  --json   print contracts.FootprintPlan
`

// footprintArgs is the parsed command line.
type footprintArgs struct {
	JSON, Fetch bool
	Data        string
	Paths       []string
}

// parseFootprintArgs accepts flags before, between and after paths.
func parseFootprintArgs(args []string, stderr io.Writer) (footprintArgs, error) {
	var a footprintArgs
	fs := flag.NewFlagSet("footprint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, footprintUsage) }
	fs.BoolVar(&a.JSON, "json", false, "print JSON")
	fs.BoolVar(&a.Fetch, "fetch", false, "fetch remotes first")
	fs.StringVar(&a.Data, "data", "http://localhost:17374", "Data Service URL")
	for {
		if err := fs.Parse(args); err != nil {
			return a, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return a, nil
		}
		a.Paths = append(a.Paths, args[0])
		args = args[1:]
	}
}

// footprintScanner is the slice of pkg/footprint the CLI uses (a seam for
// tests).
type footprintScanner interface {
	Scan(ctx context.Context, in footprint.Inputs) contracts.Footprint
	ResolveRepos(ctx context.Context, paths []string) []string
	Fetch(ctx context.Context, repo string) error
}

type realFootprintScanner struct{ sc *footprint.Scanner }

func (r realFootprintScanner) Scan(ctx context.Context, in footprint.Inputs) contracts.Footprint {
	return r.sc.Scan(ctx, in)
}

func (realFootprintScanner) ResolveRepos(ctx context.Context, paths []string) []string {
	return footprint.ResolveRepos(ctx, paths)
}

func (realFootprintScanner) Fetch(ctx context.Context, repo string) error {
	return footprint.Fetch(ctx, repo)
}

func cmdFootprint(args []string, stdout io.Writer) error {
	plan := len(args) > 0 && args[0] == "plan"
	if plan {
		args = args[1:]
	}
	a, err := parseFootprintArgs(args, os.Stderr)
	if err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	// The install token, like every other subcommand (auth.go): without it
	// the Data Service answers 401 and nothing would carry session ownership.
	client := dataClient(a.Data, "user")
	if err := footprintAccess(ctx, client); err != nil {
		return err
	}
	sc := realFootprintScanner{sc: footprint.NewScanner()}
	if plan {
		p := runFootprintPlan(ctx, a, client, sc, cwd, footprintdata.DefaultMadsHome())
		return printFootprintPlan(stdout, p, a.JSON)
	}
	snap := runFootprint(ctx, a, client, sc, cwd, footprintdata.DefaultMadsHome())
	return printFootprint(stdout, snap, a.JSON)
}

// errDataRefused is what a refused Data Service request means to the user.
var errDataRefused = errors.New("the Data Service refused the request: missing or invalid install token (is $MADS_HOME/local.token the one this install's services use?)")

// isRefused reports a 401 or 403 from the Data Service: it is there, and
// said no. That is not "unreachable".
func isRefused(err error) bool {
	var forbidden *dataclient.ForbiddenError
	return errors.Is(err, dataclient.ErrUnauthorized) || errors.As(err, &forbidden)
}

// footprintAccess fails when the Data Service refuses us, so a refused run
// is an error rather than a quiet fall-back to "no ownership". An
// unreachable service is not an error here (the scan degrades with a note).
func footprintAccess(ctx context.Context, src footprintdata.Source) error {
	pctx, cancel := context.WithTimeout(ctx, footprintDataProbe)
	defer cancel()
	if _, err := src.Workspaces(pctx); err != nil && isRefused(err) {
		return fmt.Errorf("%w: %v", errDataRefused, err)
	}
	return nil
}

// footprintDataProbe bounds how long the CLI waits to learn whether the
// Data Service is there.
const footprintDataProbe = 2 * time.Second

// footprintInputs builds the scan's Inputs: from the Data Service when it
// answers (src nil: never asked), the paths overriding its repo list; with
// no Data Service, just the paths (or cwd).
func footprintInputs(ctx context.Context, src footprintdata.Source, paths []string, cwd, madsHome string) (footprint.Inputs, []string) {
	var (
		in    = footprint.Inputs{MadsHome: madsHome}
		notes []string
		ok    bool
	)
	if src != nil {
		pctx, cancel := context.WithTimeout(ctx, footprintDataProbe)
		_, err := src.Workspaces(pctx)
		cancel()
		if err == nil {
			in, notes = footprintdata.Gather(ctx, src, madsHome)
			ok = true
		} else if isRefused(err) {
			notes = append(notes, errDataRefused.Error())
			if len(paths) == 0 {
				in.Repos = []string{cwd}
			}
		} else if len(paths) == 0 {
			notes = append(notes, "Data Service not reachable: scanned the current directory only, without session ownership")
		} else {
			notes = append(notes, "Data Service not reachable: no session ownership or liveness")
		}
	}
	switch {
	case len(paths) > 0:
		in.Repos = nil
		for _, p := range paths {
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			in.Repos = append(in.Repos, filepath.Clean(p))
		}
	case !ok:
		in.Repos = []string{cwd}
	}
	return in, notes
}

// runFootprint gathers inputs, optionally fetches, and scans.
func runFootprint(ctx context.Context, a footprintArgs, src footprintdata.Source, sc footprintScanner, cwd, madsHome string) contracts.Footprint {
	snap, _ := scanFootprint(ctx, a, src, sc, cwd, madsHome)
	return snap
}

// runFootprintPlan scans read-only, then judges the snapshot with the same
// inputs (sessions, ledger, Keeps). The CLI has no provider registry, so
// every conversation counts as able to resume.
func runFootprintPlan(ctx context.Context, a footprintArgs, src footprintdata.Source, sc footprintScanner, cwd, madsHome string) contracts.FootprintPlan {
	snap, in := scanFootprint(ctx, a, src, sc, cwd, madsHome)
	plan := footprint.BuildPlan(ctx, snap, in)
	if plan.ScannedAt.IsZero() {
		plan.ScannedAt = snap.ScannedAt
	}
	return plan
}

// scanFootprint is runFootprint's body, also returning the inputs.
func scanFootprint(ctx context.Context, a footprintArgs, src footprintdata.Source, sc footprintScanner, cwd, madsHome string) (contracts.Footprint, footprint.Inputs) {
	in, notes := footprintInputs(ctx, src, a.Paths, cwd, madsHome)
	var fetchErrs map[string]error
	if a.Fetch {
		fetchErrs = fetchRepos(ctx, sc, sc.ResolveRepos(ctx, in.Repos))
	}
	snap := sc.Scan(ctx, in)
	for i := range snap.Repos {
		r := &snap.Repos[i]
		if err := fetchErrs[r.Path]; err != nil {
			r.Central.FetchError = err.Error()
			notes = append(notes, fmt.Sprintf("fetch failed for %s: %v", r.Name, err))
		}
	}
	snap.Notes = append(snap.Notes, notes...)
	if snap.Repos == nil {
		snap.Repos = []contracts.FootprintRepo{}
	}
	return snap, in
}

func fetchRepos(ctx context.Context, sc footprintScanner, repos []string) map[string]error {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs = map[string]error{}
		sem  = make(chan struct{}, 8)
	)
	for _, repo := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := sc.Fetch(ctx, repo); err != nil {
				mu.Lock()
				errs[repo] = err
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errs
}

// safetyLabels are the UI's words for each safety class.
var safetyLabels = map[string]string{
	contracts.SafetySafe:     "safe",
	contracts.SafetyReview:   "look first",
	contracts.SafetyKeep:     "keep",
	contracts.SafetyCheckout: "checkout",
}

var safetyOrder = map[string]int{contracts.SafetySafe: 0, contracts.SafetyReview: 1, contracts.SafetyKeep: 2, contracts.SafetyCheckout: 3}

// printFootprint writes the snapshot as JSON, or as a summary line and a
// table: repo, branch, safety, verdict, size.
func printFootprint(w io.Writer, snap contracts.Footprint, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}
	var (
		werr error
		out  = w
	)
	pf := func(format string, a ...any) {
		if werr == nil {
			_, werr = fmt.Fprintf(out, format, a...)
		}
	}
	t := snap.Totals
	pf("safe to clean up %s (%d) · look first %s (%d) · keep %s (%d)\n\n",
		humanBytes(t.Safe.Bytes), t.Safe.Items, humanBytes(t.Review.Bytes), t.Review.Items, humanBytes(t.Keep.Bytes), t.Keep.Items)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	out = tw
	pf("REPO\tBRANCH\tSAFETY\tVERDICT\tSIZE\n")
	for _, r := range snap.Repos {
		if r.Error != "" {
			pf("%s\t-\terror\t%s\t-\n", r.Name, r.Error)
			continue
		}
		items := append([]contracts.FootprintItem(nil), r.Items...)
		sort.SliceStable(items, func(i, j int) bool {
			if safetyOrder[items[i].Safety] != safetyOrder[items[j].Safety] {
				return safetyOrder[items[i].Safety] < safetyOrder[items[j].Safety]
			}
			return items[i].Branch < items[j].Branch
		})
		for _, it := range items {
			pf("%s\t%s\t%s\t%s\t%s\n", r.Name, it.Branch, safetyCell(it), verdictCell(it.Verdict), sizeCell(it.Folder))
		}
	}
	if werr != nil {
		return werr
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	out = w
	if len(snap.Notes) > 0 {
		pf("\n")
		for _, n := range snap.Notes {
			pf("note: %s\n", n)
		}
	}
	return werr
}

func safetyCell(it contracts.FootprintItem) string {
	label := safetyLabels[it.Safety]
	if label == "" {
		label = it.Safety
	}
	if len(it.Reasons) > 0 {
		label += " (" + strings.Join(it.Reasons, ", ") + ")"
	}
	return label
}

func verdictCell(v contracts.FootprintVerdict) string {
	s := strings.ReplaceAll(v.Kind, "_", " ")
	if v.KeptBy != "" {
		s += " by " + v.KeptBy
	}
	return s
}

func sizeCell(f *contracts.FootprintFolder) string {
	switch {
	case f == nil:
		return "-"
	case f.Missing:
		return "missing"
	case f.Bytes < 0:
		return "?"
	}
	return humanBytes(f.Bytes)
}

func humanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// tierOrder is how `plan` lists bags: what needs you first, nothing last.
var tierOrder = map[string]int{contracts.TierCard: 0, contracts.TierT2: 1, contracts.TierT1: 2, contracts.TierAbsent: 3}

// planSummary counts bags per tier, and cards per kind.
func planSummary(p contracts.FootprintPlan) string {
	tiers := map[string]int{}
	kinds := map[string]int{}
	var t2Bytes, t1Bytes int64
	var unclaimedInMain int
	for _, b := range p.Bags {
		tiers[b.Tier]++
		switch b.Tier {
		case contracts.TierCard:
			kinds[b.Card.Kind]++
			if b.Card.InMain {
				unclaimedInMain++
			}
		case contracts.TierT2:
			t2Bytes += b.Bytes
		case contracts.TierT1:
			t1Bytes += b.Bytes
		}
	}
	return fmt.Sprintf("%d works · t2 remove %d (%s) · t1 clear %d (%s) · cards %d (in main %d, still going %d, nobody claims %d, of those in main %d) · absent %d",
		len(p.Bags)-tiers[contracts.TierT1], tiers[contracts.TierT2], humanBytes(t2Bytes), tiers[contracts.TierT1], humanBytes(t1Bytes),
		tiers[contracts.TierCard], kinds[contracts.CardInMain], kinds[contracts.CardStillGoing], kinds[contracts.CardNobodyClaims], unclaimedInMain, tiers[contracts.TierAbsent])
}

// printFootprintPlan writes the plan as JSON, or as a summary line and one
// table row per bag: repo, work (root branch), branches, tier, what, size,
// owner, why.
func printFootprintPlan(w io.Writer, p contracts.FootprintPlan, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(p)
	}
	var werr error
	out := w
	pf := func(format string, a ...any) {
		if werr == nil {
			_, werr = fmt.Fprintf(out, format, a...)
		}
	}
	pf("%s\n\n", planSummary(p))
	bags := append([]contracts.FootprintBag(nil), p.Bags...)
	sort.SliceStable(bags, func(i, j int) bool {
		if bags[i].Repo != bags[j].Repo {
			return bags[i].Repo < bags[j].Repo
		}
		if tierOrder[bags[i].Tier] != tierOrder[bags[j].Tier] {
			return tierOrder[bags[i].Tier] < tierOrder[bags[j].Tier]
		}
		return bags[i].Key < bags[j].Key
	})
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	out = tw
	pf("REPO\tWORK\tBRANCHES\tTIER\tWHAT\tSIZE\tOWNER\tWHY\n")
	for _, b := range bags {
		pf("%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", filepath.Base(b.Repo), b.Key, len(b.Members), b.Tier, planWhat(b), humanBytes(b.Bytes), planOwner(b.Owner), planWhy(b))
	}
	if werr != nil {
		return werr
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	out = w
	if len(p.Notes) > 0 {
		pf("\n")
		for _, n := range p.Notes {
			pf("note: %s\n", n)
		}
	}
	return werr
}

func planWhat(b contracts.FootprintBag) string {
	switch {
	case b.Card != nil:
		what := strings.ReplaceAll(b.Card.Kind, "_", " ")
		if b.Card.NeedsCheck {
			what += " (needs check)"
		}
		return what
	case b.Action != "":
		return strings.ReplaceAll(b.Action, "_", " ")
	}
	return "-"
}

func planOwner(o contracts.FootprintOwner) string {
	switch {
	case o.Deleted:
		return o.SessionName + " (deleted)"
	case o.SessionName != "":
		if o.Active {
			return o.SessionName + " (running)"
		}
		return o.SessionName
	case o.SessionID != "":
		return o.SessionID
	}
	return o.Kind
}

// planWhy is the absent reason, a card's evidence and Ask reason, and the
// bag's warnings, in one cell.
func planWhy(b contracts.FootprintBag) string {
	var parts []string
	if b.AbsentReason != "" {
		parts = append(parts, b.AbsentReason)
	}
	if c := b.Card; c != nil {
		if c.Evidence != "" {
			parts = append(parts, c.Evidence)
		}
		if !c.Ask.Available {
			parts = append(parts, "ask: "+c.Ask.Reason)
		}
	}
	parts = append(parts, b.Warnings...)
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}
