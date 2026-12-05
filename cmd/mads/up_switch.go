package main

// Switching versions from `mads up` (docs/RELEASES-DESIGN.md, R4). The
// Router can't restart itself, so it writes an upctl.Request; this file
// is the half that acts on it: wait for idle, stop the services, back up
// the database, switch `current`, exec the new install's `mads up`, and
// roll back if that one's services don't come up.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
)

const (
	// envSwitchedFrom tells the exec'd `mads up` it is the new version of a
	// switch from the named one. envRolledBack tells the rolled-back one
	// which version failed, so it doesn't try it again by itself.
	envSwitchedFrom = "MADS_UP_SWITCHED_FROM"
	envRolledBack   = "MADS_UP_ROLLED_BACK"

	upPollEvery   = 2 * time.Second // how often the request file is read
	upIdleEvery   = 5 * time.Second // how often a waiting switch asks the Router
	upBackupsKept = 3
)

// validateRequest says why req can't be acted on, or nil. running is the
// name of the install this process runs from; rolledBack the version a
// rollback just came back from, if any.
func validateRequest(store *installdir.Store, req upctl.Request, running, rolledBack string) error {
	name := req.Name
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("%q is not a version name", name)
	}
	if name == running {
		return fmt.Errorf("already running %s", name)
	}
	dir := store.Dir(name)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("version %s is not installed", name)
	}
	info, err := installdir.ReadInfo(dir)
	if err != nil {
		return fmt.Errorf("version %s has no readable VERSION.json: %v", name, err)
	}
	// Decision 7: a dirty build is active work, never an update target.
	if info.Dirty || buildinfo.IsDirty(info.Version) {
		return fmt.Errorf("version %s is a dirty build; only clean versions can be switched to", name)
	}
	if err := checkInstallComplete(dir); err != nil {
		return err
	}
	if name == rolledBack && req.Mode != upctl.ModeNow {
		return fmt.Errorf("version %s did not come up last time; ask again with \"restart now\" to try it again", name)
	}
	return nil
}

// busyCheck asks the Router at addr whether anything is working. A
// Router without /update/status, or any failure, is not idle: never
// switch blind. detail says why when it isn't known.
func busyCheck(ctx context.Context, client *http.Client, addr, token string) (busy upctl.Busy, ok bool, detail string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/update/status", nil)
	if err != nil {
		return busy, false, "can't ask the Router: " + err.Error()
	}
	localauth.SetBearer(req, token)
	resp, err := client.Do(req)
	if err != nil {
		return busy, false, "can't ask the Router whether it is busy: " + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return busy, false, fmt.Sprintf("the Router can't say whether it is busy (GET /update/status answered %d)", resp.StatusCode)
	}
	var body struct {
		Busy *upctl.Busy `json:"busy"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.Busy == nil {
		return busy, false, "the Router's /update/status has no busy counts"
	}
	return *body.Busy, body.Busy.Idle(), ""
}

// otherSupervisor reports whether prior names a live mads up that isn't
// this process. Two supervisors would both act on one request.
func otherSupervisor(prior *upctl.State) bool {
	if prior == nil || prior.PID == os.Getpid() || !prior.Alive() {
		return false
	}
	// A crashed supervisor's pid may have been reused by anything.
	return filepath.Base(pidExe(prior.PID)) == "mads"
}

func (u *upRun) baseState() upctl.State {
	return upctl.State{PID: os.Getpid(), Install: u.installDir, Version: u.info.Version,
		RouterAddr: u.routerAddr, StartedAt: u.startedAt, App: u.app}
}

// writeState records the current Switch, if any, in the state file.
func (u *upRun) writeState() {
	if !u.supervisor {
		return
	}
	st := u.baseState()
	st.Switch = u.sw
	if err := upctl.WriteState(u.home, st); err != nil {
		u.logf("could not write run/up.json: %v", err)
	}
}

// setSwitch updates the Switch in memory and in the state file. A waiting
// switch is written only when it changed (not just its timestamp).
func (u *upRun) setSwitch(sw *upctl.SwitchState) {
	if sw != nil {
		sw.At = time.Now().UTC()
		if sw.From == "" {
			sw.From = u.name
		}
	}
	if sameSwitch(u.sw, sw) {
		return
	}
	u.sw = sw
	u.writeState()
}

func sameSwitch(a, b *upctl.SwitchState) bool {
	if a == nil || b == nil {
		return a == b
	}
	if (a.Busy == nil) != (b.Busy == nil) || (a.Busy != nil && *a.Busy != *b.Busy) {
		return false
	}
	if (a.By == nil) != (b.By == nil) || (a.By != nil && *a.By != *b.By) || !a.RequestedAt.Equal(b.RequestedAt) {
		return false
	}
	return slices.Equal(a.Warnings, b.Warnings) && a.Phase == b.Phase && a.To == b.To && a.From == b.From && a.Mode == b.Mode && a.Detail == b.Detail &&
		a.Recorded == b.Recorded && a.Deadline.Equal(b.Deadline) && a.CountdownSeconds == b.CountdownSeconds
}

// writeReadyState is the state file for a freshly ready `mads up`: it
// carries what the switch that started this process left, and no more.
func (u *upRun) writeReadyState() {
	var carried *upctl.SwitchState
	switch {
	case u.switchedFrom != "":
		carried = carryRequest(&upctl.SwitchState{Phase: upctl.PhaseDone, To: u.name, From: u.switchedFrom, Mode: priorMode(u.prior)}, u.prior)
		if u.prior != nil && u.prior.Switch != nil {
			carried.Detail = u.prior.Switch.Detail // where the database backup is
		}
	case u.rolledBack != "" && u.prior != nil && u.prior.Switch != nil && u.prior.Switch.Phase == upctl.PhaseRolledBack:
		c := *u.prior.Switch
		carried = &c
	}
	if carried != nil {
		carried.At = time.Now().UTC()
	}
	u.sw = carried
	if !u.supervisor {
		u.logf("another mads up (pid %d) supervises these services; not acting on update requests", u.prior.PID)
		return
	}
	u.writeState()
}

// addWarnings puts the peer hellos' warnings on the switch this run
// carries, so the About card can say them.
func (u *upRun) addWarnings(w []string) {
	for _, line := range w {
		u.logf("%s", line)
	}
	if u.sw == nil || u.sw.Phase != upctl.PhaseDone {
		return // a newer switch is under way; its state isn't ours to edit
	}
	sw := *u.sw
	sw.Warnings = append(slices.Clone(sw.Warnings), w...)
	u.setSwitch(&sw)
}

// sameRequest compares requests by value (By is a pointer).
func sameRequest(a, b upctl.Request) bool {
	if (a.By == nil) != (b.By == nil) || (a.By != nil && *a.By != *b.By) {
		return false
	}
	a.By, b.By = nil, nil
	return a == b
}

// forRequest stamps sw with the request it acts on (who asked, and which
// request it was), so the Update Service can name the device and write the
// switch's milestone once.
func forRequest(sw *upctl.SwitchState, req upctl.Request) *upctl.SwitchState {
	sw.By, sw.RequestedAt = req.By, req.RequestedAt
	return sw
}

// carryRequest copies the request a prior state's switch acted on.
func carryRequest(sw *upctl.SwitchState, p *upctl.State) *upctl.SwitchState {
	if p != nil && p.Switch != nil {
		sw.By, sw.RequestedAt = p.Switch.By, p.Switch.RequestedAt
	}
	return sw
}

func priorMode(p *upctl.State) string {
	if p != nil && p.Switch != nil {
		return p.Switch.Mode
	}
	return ""
}

// supervise runs until told to stop (nil) or a critical service we started
// (Data, Router, Mesh) dies, acting on update requests as they come. The
// Update Service is not critical: its death is logged and it is started
// again after a growing pause (updateBackoff).
func (u *upRun) supervise(ctx context.Context) error {
	var tick <-chan time.Time
	var nudge <-chan struct{} // the request file changed: don't wait for the tick
	if u.supervisor {
		t := time.NewTicker(upPollEvery)
		defer t.Stop()
		tick = t.C
		wctx, stop := context.WithCancel(ctx)
		defer stop()
		nudge = watchRequests(wctx, u.home, u.logf)
	}
	var retry <-chan time.Time // the Update Service's restart, when one is due
	if u.updateFails > 0 {
		// It failed to start at all, or to answer, while the others came up.
		retry = time.After(updateBackoff(u.updateFails - 1))
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case s := <-u.died:
			if s.name != "update" {
				return fmt.Errorf("up: the %s (pid %d) exited on its own; last lines of its log are in %s", s.name, s.pid, s.log.Name())
			}
			if time.Since(s.at) >= upUpdateStable {
				u.updateFails = 0
			}
			d := updateBackoff(u.updateFails)
			u.updateFails++
			u.logf("the Update Service (pid %d) exited on its own; the Router answers 502 on /update/* until it is back; restarting in %s (last lines of %s:\n%s)",
				s.pid, d, s.log.Name(), tailFile(s.log.Name(), 5))
			retry = time.After(d)
		case <-retry:
			retry = nil
			if d, ok := u.restartUpdate(); !ok {
				retry = time.After(d)
			}
		case w := <-u.warnings:
			u.addWarnings(w)
		case done := <-u.recorded:
			u.markRecorded(done)
		case <-tick:
			if err := u.pollRequest(ctx); err != nil {
				return err
			}
		case <-nudge:
			if err := u.pollRequest(ctx); err != nil {
				return err
			}
		}
	}
}

// updateBackoff is the pause before the Update Service's nth restart: 1s,
// 2s, 4s ... capped at 30s.
func updateBackoff(n int) time.Duration {
	if n < 0 {
		n = 0
	}
	if n > 5 {
		n = 5
	}
	return min(time.Second<<n, upUpdateBackoffMax)
}

// restartUpdate starts the Update Service again, unless something already
// answers on its address (a switch that fell through started it, or someone
// else did). It does not wait for it: if it dies again, supervise hears of
// it as before. ok is false when it could not even be started; retry in d.
func (u *upRun) restartUpdate() (d time.Duration, ok bool) {
	if _, up := u.health(u.updateAddr); up {
		return 0, true
	}
	s, err := u.startUpdate()
	if err != nil {
		d = updateBackoff(u.updateFails)
		u.updateFails++
		u.logf("%v; retrying in %s", err, d)
		return d, false
	}
	// The dead one's entry (and open log) is replaced by this one.
	kept := u.started[:0]
	for _, old := range u.started {
		if old.name == "update" && old != s {
			_ = old.log.Close()
			continue
		}
		kept = append(kept, old)
	}
	u.started = kept
	u.logf("restarted the Update Service (pid %d)", s.pid)
	return 0, true
}

// pollRequest reads the request file once. It returns an error only when a
// failed switch left no services running, which ends mads up.
func (u *upRun) pollRequest(ctx context.Context) error {
	req, err := upctl.ReadRequest(u.home)
	if err != nil {
		u.logf("update request: %v; discarding it", err)
		_ = upctl.ClearRequest(u.home)
		return nil
	}
	if req == nil {
		// The user said Later (or nothing was ever asked).
		if u.pending != nil && u.sw != nil && u.sw.Phase == upctl.PhaseWaitingIdle {
			u.logf("update to %s withdrawn", u.pending.Name)
			u.setSwitch(nil)
		}
		u.pending = nil
		return nil
	}
	if err := validateRequest(u.store, *req, u.name, u.rolledBack); err != nil {
		u.logf("update to %s refused: %v", req.Name, err)
		_ = upctl.ClearRequest(u.home)
		u.pending = nil
		u.setSwitch(forRequest(&upctl.SwitchState{Phase: upctl.PhaseFailed, To: req.Name, Mode: req.Mode, Detail: err.Error()}, *req))
		return nil
	}
	if req.Mode == upctl.ModeWhenIdle {
		changed := u.pending == nil || !sameRequest(*u.pending, *req)
		if !changed && time.Since(u.lastIdle) < upIdleEvery {
			return nil
		}
		u.pending, u.lastIdle = req, time.Now()
		busy, idle, detail := busyCheck(ctx, http.DefaultClient, u.routerAddr, u.token)
		if !idle {
			sw := forRequest(&upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: req.Name, Mode: req.Mode, Detail: detail}, *req)
			if detail == "" {
				sw.Busy = &busy
			}
			u.setSwitch(sw)
			return nil
		}
	}
	u.pending = nil
	if u.wantsCountdown(*req) {
		if u.runCountdown(ctx, *req) != countdownGo {
			return nil
		}
	}
	return u.doSwitch(ctx, *req)
}

// doSwitch performs the switch. It does not return if it gets as far as
// exec. It returns nil after a refusal or a failure it recovered from (the
// old services run again, phase failed), an error if it could not.
func (u *upRun) doSwitch(ctx context.Context, req upctl.Request) error {
	to := req.Name
	fail := func(why string, a ...any) error {
		detail := fmt.Sprintf(why, a...)
		u.logf("update to %s failed: %s", to, detail)
		_ = upctl.ClearRequest(u.home)
		u.setSwitch(forRequest(&upctl.SwitchState{Phase: upctl.PhaseFailed, To: to, Mode: req.Mode, Detail: detail}, req))
		return nil
	}
	// Refuse before stopping anything we couldn't stop afterwards.
	if err := u.reusedStoppable(); err != nil {
		return fail("%v", err)
	}

	u.logf("switching from %s to %s", u.name, to)
	u.setSwitch(forRequest(&upctl.SwitchState{Phase: upctl.PhaseSwitching, To: to, Mode: req.Mode}, req))

	// bringBack restarts the old version's services after an abort; if they
	// won't start either, there is nothing left to supervise.
	bringBack := func(why string, a ...any) error {
		detail := fmt.Sprintf(why, a...)
		if err := u.startServices(ctx); err != nil {
			u.shutdown()
			return fmt.Errorf("up: update to %s failed (%s), and the old services would not start again: %w", to, detail, err)
		}
		return fail("%s", detail)
	}

	// What the mesh looks like now, before it is stopped: the new version
	// is held to it (up_meshhealth.go).
	meshBefore := snapshotMesh(ctx, http.DefaultClient, u.routerAddr, u.token)

	u.shutdown()
	// Whatever we reused is still running: stop it the way --restart does.
	if err := u.restart(); err != nil {
		return bringBack("could not stop the running services: %v", err)
	}

	// The Data Service keeps mads.db in the mads home (aa9e150f), the same
	// MADS_HOME this mads up passes it.
	backup, err := backupDatabase(u.home, u.home, u.name, to, time.Now())
	if err != nil {
		// Decision 9 relies on the backup: no backup, no switch.
		return bringBack("database backup failed: %v", err)
	}
	detail := "no database to back up"
	if backup != "" {
		detail = "database backed up to " + backup
	}

	if err := u.store.Switch(to); err != nil {
		return bringBack("could not switch current to %s: %v", to, err)
	}
	_ = upctl.ClearRequest(u.home)
	u.setSwitch(forRequest(&upctl.SwitchState{Phase: upctl.PhaseSwitching, To: to, Mode: req.Mode, Detail: detail}, req))

	newMads := filepath.Join(u.store.Dir(to), "bin", "mads")
	u.logf("starting %s", newMads)
	execErr := syscall.Exec(newMads, os.Args, append(append(os.Environ(), upctl.AppEnv(u.app)...), envSwitchedFrom+"="+u.name, meshBeforeEnv(meshBefore)))
	// Exec only returns on failure. Put current back and carry on as before.
	_ = u.store.Switch(u.name)
	return bringBack("could not run %s: %v", newMads, execErr)
}

// reusedStoppable: every service we reuse must be one we can stop, as
// --restart needs its pid. Checked before anything is stopped.
func (u *upRun) reusedStoppable() error {
	started := map[string]bool{}
	for _, s := range u.started {
		started[s.name] = true
	}
	for _, c := range []struct{ name, key, addr string }{
		{"Data Service", "data", u.dataAddr}, {"Update Service", "update", u.updateAddr}, {"Router", "router", u.routerAddr},
	} {
		if started[c.key] {
			continue
		}
		if _, ok := u.health(c.addr); ok && listenerPID(c.addr) == 0 {
			return fmt.Errorf("can't find the pid of the %s on %s (no lsof, or another user's process), so it can't be stopped for a switch", c.name, c.addr)
		}
	}
	return nil
}

// rollBack runs after the version we switched to failed to come up. The
// caller has stopped what that run started. It execs the old version's
// `mads up`; it returns only if it can't.
func (u *upRun) rollBack(cause error) error {
	// The first line says what failed; the last is the service's own last
	// log line, usually why.
	lines := strings.Split(strings.TrimSpace(cause.Error()), "\n")
	why := strings.TrimSuffix(lines[0], ":")
	if len(lines) > 1 {
		why += " (" + strings.TrimSpace(lines[len(lines)-1]) + ")"
	}
	detail := fmt.Sprintf("%s did not come up: %s", u.name, strings.TrimPrefix(why, "up: "))
	if from, to, ok := u.schemaChange(); ok {
		if from != to {
			detail += fmt.Sprintf("; it migrated the database from schema v%d to v%d", from, to)
		} else {
			detail += fmt.Sprintf("; the database schema is unchanged (v%d)", to)
		}
	}
	if u.prior != nil && u.prior.Switch != nil && u.prior.Switch.Detail != "" {
		detail += "; " + u.prior.Switch.Detail
	}
	u.logf("%s", detail)

	back := u.switchedFrom
	if err := u.store.Switch(back); err != nil {
		return fmt.Errorf("up: %s; and could not switch back to %s: %w", detail, back, err)
	}
	u.sw = carryRequest(&upctl.SwitchState{Phase: upctl.PhaseRolledBack, To: u.name, From: back, Mode: priorMode(u.prior), Detail: detail, At: time.Now().UTC()}, u.prior)
	u.writeState()
	oldMads := filepath.Join(u.store.Dir(back), "bin", "mads")
	err := syscall.Exec(oldMads, os.Args, append(append(os.Environ(), upctl.AppEnv(u.app)...), envRolledBack+"="+u.name))
	return fmt.Errorf("up: %s; and could not run %s: %w", detail, oldMads, err)
}

var schemaRE = regexp.MustCompile(`data: schema v(\d+)`)

// schemaChange compares the database's schema version before this run
// with what the Data Service said it reached: the data log's last
// "data: schema vN" line before this process started, and its first line
// since. ok is false if either is missing (the new data never got that far).
func (u *upRun) schemaChange() (from, to int, ok bool) {
	b, err := os.ReadFile(filepath.Join(u.logDir, "mads-data.log"))
	if err != nil || int64(len(b)) < u.dataLogSize {
		return 0, 0, false
	}
	return schemaChange(string(b[:u.dataLogSize]), string(b[u.dataLogSize:]))
}

func schemaChange(before, added string) (from, to int, ok bool) {
	all := schemaRE.FindAllStringSubmatch(before, -1)
	first := schemaRE.FindStringSubmatch(added)
	if len(all) == 0 || first == nil {
		return 0, 0, false
	}
	from, _ = strconv.Atoi(all[len(all)-1][1])
	to, _ = strconv.Atoi(first[1])
	return from, to, true
}

const backupStamp = "20060102T150405Z"

// backupDatabase copies the database files in dataDir (with the services
// stopped a plain copy, -wal and -shm included, is consistent) into
// home/backups/<from>-to-<to>-<UTC time>/, then deletes the oldest backups
// beyond the newest 3. It returns "" if there was no database yet.
func backupDatabase(home, dataDir, from, to string, now time.Time) (string, error) {
	var files []string
	for _, f := range []string{"mads.db", "mads.db-wal", "mads.db-shm"} {
		if _, err := os.Stat(filepath.Join(dataDir, f)); err == nil {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return "", nil
	}
	root := filepath.Join(home, "backups")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(root, fmt.Sprintf("%s-to-%s-%s", from, to, now.UTC().Format(backupStamp)))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	for _, f := range files {
		if err := copyFileSync(filepath.Join(dataDir, f), filepath.Join(dir, f)); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	pruneBackups(root, upBackupsKept)
	return dir, nil
}

func copyFileSync(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// pruneBackups keeps the newest keep backups, by the time in their names.
// Only directories named like ours are touched.
func pruneBackups(root string, keep int) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || !strings.Contains(n, "-to-") || len(n) <= len(backupStamp)+1 {
			continue
		}
		if _, err := time.Parse(backupStamp, n[len(n)-len(backupStamp):]); err != nil {
			continue
		}
		names = append(names, n)
	}
	stamp := func(n string) string { return n[len(n)-len(backupStamp):] }
	sort.Slice(names, func(i, j int) bool { return stamp(names[i]) > stamp(names[j]) })
	for _, n := range names[min(keep, len(names)):] {
		_ = os.RemoveAll(filepath.Join(root, n))
	}
}
