// Command footprint-validate is the P7 validation harness
// (pkg/footprint/validate): it rebuilds the 2026-11-25 branch audit in a
// scratch clone under /private/tmp and scores `mads footprint plan`'s rules
// against Drew's decisions. It only reads the live repo.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/drewkidwell/mads/pkg/footprint/validate"
	"github.com/drewkidwell/mads/pkg/footprintdata"
)

func main() {
	var o validate.Options
	var out, now string
	flag.StringVar(&o.Live, "live", "/Users/drew/repo/mads", "the live repo (read only)")
	flag.StringVar(&o.Scratch, "scratch", "/private/tmp/footprint-validate/mads", "scratch clone to (re)build; must be under /private/tmp")
	flag.StringVar(&o.DropFile, "drops", "/Users/drew/repo/.mads-branch-drop-2026-11-25.txt", "the audit's \"<branch> <sha>\" file")
	flag.StringVar(&out, "out", "", "write-up to update (only the results block between the markers); stdout when empty")
	flag.StringVar(&o.DataURL, "data-url", "", "a Data Service to take sessions, the ledger and commit records from (empty: no session data)")
	flag.StringVar(&o.MadsHome, "mads-home", "", "the MADS_HOME holding that Data Service's install token (default $MADS_HOME)")
	flag.StringVar(&now, "now", "", "pin the plan clock (RFC 3339)")
	flag.Parse()
	if now != "" {
		t, err := time.Parse(time.RFC3339, now)
		if err != nil {
			fail(err)
		}
		o.Now = t
	}
	if o.DataURL != "" && o.MadsHome == "" {
		o.MadsHome = footprintdata.DefaultMadsHome()
	}
	rep, err := validate.Run(context.Background(), o)
	if err != nil {
		fail(err)
	}
	md := rep.Markdown()
	if out == "" {
		fmt.Print(md)
		return
	}
	doc, _ := os.ReadFile(out)
	next, err := validate.Splice(string(doc), md)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(out, []byte(next), 0o644); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %s (agreement %s, automatic only %s)\n", out, pct(rep.A), pct(rep.Auto))
}

func pct(r validate.Result) string {
	if r.Total.Total-r.Total.Missing == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(r.Total.Pass)/float64(r.Total.Total-r.Total.Missing))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "footprint-validate:", err)
	os.Exit(1)
}
