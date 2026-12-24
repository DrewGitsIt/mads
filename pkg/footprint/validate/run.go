package validate

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/pkg/footprintdata"
	"github.com/drewkidwell/mads/pkg/localauth"
)

// Options configures one validation run.
type Options struct {
	// Live is the live repo (read only); Scratch the clone to (re)build.
	Live, Scratch string
	// DropFile is the audit's "<branch> <sha>" file.
	DropFile string
	// Now pins the plan's clock; zero means time.Now.
	Now time.Time
	// DataURL is a Data Service to read sessions, the touch ledger and commit
	// records from (read-only requests); MadsHome holds its install token.
	// Empty DataURL: no Data Service, every owner is none.
	DataURL, MadsHome string
}

// Report is everything a run produced.
type Report struct {
	RunAt time.Time
	Opts  Options
	Setup SetupResult
	Truth []Truth
	Snap  contracts.Footprint
	Plan  contracts.FootprintPlan
	A     Result
	// Auto scores the same plan counting only what passive cleanup does by
	// itself (t2), as P7 did.
	Auto Result
	// Notes are Gather's notes (a listing that failed).
	Notes []string
	// Sessions are the session hints the plan ran with.
	Sessions []footprint.SessionHint
	// C is A with in_main cards waiting 14 days (the second open question).
	C      Result
	InMain InMainCards
	// Live repo fingerprints before and after the run.
	RefsBefore, RefsAfter     string
	CountsBefore, CountsAfter string
}

// Run rebuilds the scratch clone, scans and plans it, with owners from the
// Data Service when Options.DataURL is set (none otherwise), and scores the
// plan's own rules (A) and the automatic-only reading of them (Auto).
func Run(ctx context.Context, o Options) (Report, error) {
	rep := Report{Opts: o, RunAt: time.Now()}
	f, err := os.Open(o.DropFile)
	if err != nil {
		return rep, err
	}
	dropped, err := ParseDropFile(f)
	_ = f.Close()
	if err != nil {
		return rep, err
	}
	if rep.RefsBefore, rep.CountsBefore, err = LiveFingerprint(ctx, o.Live); err != nil {
		return rep, err
	}
	if rep.Setup, err = Setup(ctx, o.Scratch, o.Live, dropped); err != nil {
		return rep, err
	}
	rep.Truth = BuildTruth(dropped, rep.Setup.Live)

	madsHome, err := os.MkdirTemp("", "footprint-validate-home-")
	if err != nil {
		return rep, err
	}
	defer func() { _ = os.RemoveAll(madsHome) }()
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	in := footprint.Inputs{
		Repos:    []string{rep.Setup.Scratch},
		MadsHome: madsHome,
		Now:      func() time.Time { return now },
	}
	if o.DataURL != "" {
		tok, err := localauth.ClientToken(o.MadsHome)
		if err != nil {
			return rep, err
		}
		client := dataclient.New(o.DataURL, "footprint-validate", dataclient.WithToken(tok))
		// Hints and records come from the Data Service; only the scratch clone
		// is scanned, never the repos the sessions name.
		got, notes := footprintdata.GatherRepos(ctx, client, madsHome, []string{rep.Setup.Scratch})
		rep.Notes = notes
		got.Now = in.Now
		in = got
		if len(in.Sessions) == 0 {
			return rep, fmt.Errorf("the Data Service at %s listed no sessions (notes: %v)", o.DataURL, notes)
		}
	}
	rep.Sessions = in.Sessions
	rep.Snap = footprint.NewScanner().Scan(ctx, in)
	for _, r := range rep.Snap.Repos {
		if r.Error != "" {
			return rep, fmt.Errorf("scan of %s failed: %s", r.Path, r.Error)
		}
	}
	rep.Plan = footprint.BuildPlan(ctx, rep.Snap, in)
	rep.A = Score(rep.Truth, Placements(rep.Snap, rep.Plan))
	rep.Auto = ScoreAutomatic(rep.Truth, Placements(rep.Snap, rep.Plan))
	rep.C = Score(rep.Truth, Placements(rep.Snap, AgedInMain(rep.Plan, now)))
	rep.InMain = CountInMain(rep.Plan, now)

	if rep.RefsAfter, rep.CountsAfter, err = LiveFingerprint(ctx, o.Live); err != nil {
		return rep, err
	}
	return rep, nil
}
