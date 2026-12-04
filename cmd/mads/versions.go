package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
)

const versionsUsage = `usage:
  mads versions list [--json]
  mads versions current
  mads versions install DIR [--switch | --apply [--now]] [--force]
  mads versions switch NAME
  mads versions gc [--keep N]

Manages $MADS_HOME/versions/<name>/ and the current/previous pointers
(docs/RELEASES-DESIGN.md). DIR holds bin/<program> and ui/; whatever it
lacks is taken from the current install.

install --switch moves current at once. install --apply does what a release
update does: with a live mads up it asks that mads up to switch when nothing
is working (--now: without waiting); with none running it switches current,
so the next start uses it.
`

// cmdVersions is `mads versions`: the versioned install layout under
// $MADS_HOME (pkg/installdir).
func cmdVersions(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("versions: a subcommand is required\n%s", versionsUsage)
	}
	st := installdir.New(defaultMadsHome())
	sub, rest := args[0], args[1:]
	switch sub {
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(out, versionsUsage)
		return nil
	case "list":
		return versionsList(st, rest, out)
	case "current":
		if len(rest) > 0 {
			return fmt.Errorf("versions current: unexpected argument %s", rest[0])
		}
		v, err := st.Current()
		if errors.Is(err, installdir.ErrNoCurrent) {
			return fmt.Errorf("versions current: nothing is installed under %s (make install-local)", st.Home)
		}
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, v.Name)
		return nil
	case "install":
		return versionsInstall(st, rest, out)
	case "switch":
		if len(rest) != 1 {
			return fmt.Errorf("versions switch: want exactly one NAME")
		}
		return versionsSwitch(st, rest[0], out)
	case "gc":
		return versionsGC(st, rest, out)
	}
	return fmt.Errorf("versions: unknown subcommand %q\n%s", sub, versionsUsage)
}

// splitArgs separates positional arguments from flags, so flags may come
// after them (`install DIR --switch`).
func splitArgs(args []string, valueFlags ...string) (flags, pos []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		for _, vf := range valueFlags {
			if (a == "-"+vf || a == "--"+vf) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	return flags, pos
}

func versionsList(st *installdir.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("versions list", flag.ContinueOnError)
	fs.SetOutput(out)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	vs, err := st.List()
	if err != nil {
		return err
	}
	if *asJSON {
		if vs == nil {
			vs = []installdir.Version{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(vs)
	}
	if len(vs) == 0 {
		_, _ = fmt.Fprintf(out, "no versions installed under %s\n", st.Home)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tINSTALLED\tSTATE\tSERVICES")
	for _, v := range vs {
		var marks []string
		if v.Current {
			marks = append(marks, "current")
		}
		if v.Previous {
			marks = append(marks, "previous")
		}
		if v.InUse {
			marks = append(marks, "in use")
		}
		installed := "?"
		if !v.Info.InstalledAt.IsZero() {
			installed = v.Info.InstalledAt.Local().Format("2006-01-02 15:04")
		}
		svc := ""
		if v.Err != "" {
			svc = "(no readable VERSION.json)"
		} else {
			for _, p := range installdir.Programs {
				if sv := v.Info.Services[p]; sv != "" && sv != v.Info.Version {
					svc += fmt.Sprintf("%s=%s ", p, sv)
				}
			}
			svc = strings.TrimSpace(svc)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", v.Name, installed, strings.Join(marks, ", "), svc)
	}
	return tw.Flush()
}

func versionsInstall(st *installdir.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("versions install", flag.ContinueOnError)
	fs.SetOutput(out)
	sw := fs.Bool("switch", false, "make it current once installed")
	apply := fs.Bool("apply", false, "switch through a running mads up (when idle), or switch current if none runs")
	now := fs.Bool("now", false, "with --apply, don't wait for agents and pipelines to finish")
	force := fs.Bool("force", false, "reinstall a clean version that is already installed")
	flags, pos := splitArgs(args)
	if err := fs.Parse(flags); err != nil {
		return err
	}
	if *apply && *sw {
		return fmt.Errorf("versions install: --apply and --switch are alternatives")
	}
	if *now && !*apply {
		return fmt.Errorf("versions install: --now goes with --apply")
	}
	if len(pos) != 1 {
		return fmt.Errorf("versions install: want exactly one DIR (holding bin/ and optionally ui/)")
	}
	res, err := st.Install(pos[0], installdir.InstallOptions{Force: *force})
	if err != nil {
		return fmt.Errorf("versions install: %w", err)
	}
	if res.AlreadyInstalled {
		_, _ = fmt.Fprintf(out, "%s is already installed (--force to reinstall)\n", res.Name)
	} else {
		_, _ = fmt.Fprintf(out, "installed %s\n", res.Name)
	}
	if *apply {
		return versionsApply(st, res.Name, *now, out)
	}
	if *sw {
		return versionsSwitch(st, res.Name, out)
	}
	return nil
}

// applyAction is what `install --apply` does with an installed version.
type applyAction int

const (
	applySwitch  applyAction = iota // no live mads up: move current
	applyRequest                    // a live mads up: ask it to switch
	applyRunning                    // a live mads up already runs it
	applyDirty                      // a live mads up never switches to a dirty build
	applyRefused                    // a live mads up would refuse it (why says why)
)

// planApply decides what to do with the installed version name, given the
// live mads up running from this home (nil for none).
// It reuses validateRequest, so what is refused here is what mads up would
// refuse once it read the request.
func planApply(store *installdir.Store, live *upctl.State, name string) (applyAction, string) {
	if live == nil {
		return applySwitch, ""
	}
	running := filepath.Base(live.Install)
	err := validateRequest(store, upctl.Request{Name: name, Mode: upctl.ModeWhenIdle}, running, "")
	switch {
	case err == nil:
		return applyRequest, ""
	case name == running:
		return applyRunning, ""
	}
	if info, ierr := installdir.ReadInfo(store.Dir(name)); ierr == nil && (info.Dirty || buildinfo.IsDirty(info.Version)) {
		return applyDirty, err.Error()
	}
	return applyRefused, err.Error()
}

func versionsApply(st *installdir.Store, name string, now bool, out io.Writer) error {
	live, _ := upctl.ReadState(st.Home)
	if !otherSupervisor(live) { // not running, or a crashed one's leftover
		live = nil
	}
	action, why := planApply(st, live, name)
	switch action {
	case applySwitch:
		if err := st.Switch(name); err != nil {
			return fmt.Errorf("versions install: %w", err)
		}
		_, _ = fmt.Fprintf(out, "current is now %s; no mads up is running from %s, so restart mads to use it.\n", name, st.Home)
		return nil
	case applyRunning:
		_, _ = fmt.Fprintf(out, "mads up already runs %s; nothing to switch\n", name)
		return nil
	case applyDirty:
		_, _ = fmt.Fprintf(out, "installed %s, but it is a dirty build and mads up never switches to one by itself.\n", name)
		_, _ = fmt.Fprintf(out, "To use it: `mads versions switch %s`, then restart mads.\n", name)
		return nil
	case applyRefused:
		return fmt.Errorf("versions install: installed %s, but mads up would not switch to it: %s", name, why)
	}
	mode := upctl.ModeWhenIdle
	if now {
		mode = upctl.ModeNow
	}
	if err := upctl.WriteRequest(st.Home, upctl.Request{Name: name, Mode: mode, RequestedAt: time.Now().UTC()}); err != nil {
		return fmt.Errorf("versions install: %w", err)
	}
	if now {
		_, _ = fmt.Fprintf(out, "installed %s; mads up is switching to it now\n", name)
		return nil
	}
	busy := "busy state unknown"
	tok, _ := localauth.ClientToken(st.Home)
	if b, _, detail := busyCheck(context.Background(), http.DefaultClient, live.RouterAddr, tok); detail == "" {
		busy = busyText(b)
	}
	_, _ = fmt.Fprintf(out, "installed %s; mads up will switch to it when idle (%s now), or run `mads versions install DIR --apply --now`\n", name, busy)
	return nil
}

func versionsSwitch(st *installdir.Store, name string, out io.Writer) error {
	if err := st.Switch(name); err != nil {
		return fmt.Errorf("versions switch: %w", err)
	}
	_, _ = fmt.Fprintf(out, "current is now %s\n", name)
	_, _ = fmt.Fprintln(out, "Running services keep their version until restarted (scripts/app.sh --installed --restart).")
	return nil
}

func versionsGC(st *installdir.Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("versions gc", flag.ContinueOnError)
	fs.SetOutput(out)
	keep := fs.Int("keep", 3, "keep this many newest versions (besides current, previous and any in use)")
	flags, pos := splitArgs(args, "keep")
	if err := fs.Parse(flags); err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("versions gc: unexpected argument %s", pos[0])
	}
	if *keep < 0 {
		return fmt.Errorf("versions gc: --keep must be 0 or more")
	}
	res, err := st.GC(*keep)
	if err != nil {
		return fmt.Errorf("versions gc: %w", err)
	}
	for _, n := range res.Removed {
		_, _ = fmt.Fprintf(out, "removed %s\n", n)
	}
	for n, why := range res.Kept {
		if why == "in use by a running process" {
			_, _ = fmt.Fprintf(out, "kept %s (%s)\n", n, why)
		}
	}
	if len(res.Removed) == 0 {
		_, _ = fmt.Fprintln(out, "nothing to remove")
	}
	return nil
}
