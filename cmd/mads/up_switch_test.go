package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// fakeInstall writes versions/<name> with a VERSION.json and the files
// mads up needs.
func fakeInstall(t *testing.T, home, name string, dirty bool, complete bool) {
	t.Helper()
	dir := filepath.Join(home, "versions", name)
	files := []string{"bin/data", "bin/router", "bin/session", "bin/pipeline", "bin/mesh", "bin/update", "ui/index.html"}
	if !complete {
		files = files[:1]
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	v := name
	if dirty {
		v += "-dirty"
	}
	body := `{"version":"` + v + `","dirty":` + map[bool]string{true: "true", false: "false"}[dirty] + `}`
	if err := os.WriteFile(filepath.Join(dir, "VERSION.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRequest(t *testing.T) {
	home := t.TempDir()
	fakeInstall(t, home, "v1", false, true)
	fakeInstall(t, home, "v2", false, true)
	fakeInstall(t, home, "v3-dirty", true, true)
	fakeInstall(t, home, "v4", false, false)
	if err := os.MkdirAll(filepath.Join(home, "versions", "v5"), 0o755); err != nil { // no VERSION.json
		t.Fatal(err)
	}
	st := installdir.New(home)
	now, idle := upctl.ModeNow, upctl.ModeWhenIdle
	cases := []struct {
		name, mode, running, rolledBack string
		want                            string // "" is ok
	}{
		{"v2", idle, "v1", "", ""},
		{"nope", idle, "v1", "", "not installed"},
		{"v1", idle, "v1", "", "already running"},
		{"v3-dirty", now, "v1", "", "dirty"},
		{"v4", now, "v1", "", "incomplete"},
		{"v5", now, "v1", "", "VERSION.json"},
		{"../v2", now, "v1", "", "not a version name"},
		{"", now, "v1", "", "not a version name"},
		{"v2", idle, "v1", "v2", "did not come up"},
		{"v2", now, "v1", "v2", ""},
	}
	for _, c := range cases {
		err := validateRequest(st, upctl.Request{Name: c.name, Mode: c.mode}, c.running, c.rolledBack)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: err = %v, want %q", c, err, c.want)
		}
	}
}

func TestBusyCheck(t *testing.T) {
	serve := func(status int, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/update/status" || r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return strings.TrimPrefix(srv.URL, "http://")
	}
	cases := []struct {
		name         string
		addr         string
		idle         bool
		turns, tasks int
		detail       string
	}{
		{"idle", serve(200, `{"busy":{"turns":0,"pipeline_tasks":0},"other":1}`), true, 0, 0, ""},
		{"busy", serve(200, `{"busy":{"turns":2,"pipeline_tasks":1}}`), false, 2, 1, ""},
		{"404", serve(404, `not found`), false, 0, 0, "answered 404"},
		{"no counts", serve(200, `{}`), false, 0, 0, "no busy counts"},
		{"garbage", serve(200, `<html>`), false, 0, 0, "no busy counts"},
		{"unreachable", freeAddr(t), false, 0, 0, "can't ask"},
	}
	for _, c := range cases {
		busy, idle, detail := busyCheck(context.Background(), http.DefaultClient, c.addr, "tok")
		if idle != c.idle || busy.Turns != c.turns || busy.PipelineTasks != c.tasks || !strings.Contains(detail, c.detail) {
			t.Errorf("%s: idle=%v busy=%+v detail=%q", c.name, idle, busy, detail)
		}
	}
}

func TestBackupDatabaseRotation(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	if dir, err := backupDatabase(home, data, "a", "b", time.Now()); err != nil || dir != "" {
		t.Fatalf("no database: %q, %v", dir, err)
	}
	for f, c := range map[string]string{"mads.db": "db", "mads.db-wal": "wal", "other.txt": "x"} {
		if err := os.WriteFile(filepath.Join(data, f), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(home, "backups", "keep-me")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	var last string
	for i := 0; i < 5; i++ {
		d, err := backupDatabase(home, data, "v1", "v2", base.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		last = d
	}
	ents, _ := os.ReadDir(filepath.Join(home, "backups"))
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	want := []string{"keep-me", "v1-to-v2-20261202T100200Z", "v1-to-v2-20261202T100300Z", "v1-to-v2-20261202T100400Z"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("backups = %v, want %v", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(last, "mads.db-wal")); err != nil || string(b) != "wal" {
		t.Errorf("wal copy: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(last, "other.txt")); err == nil {
		t.Error("copied a file that is not the database")
	}
	if st, _ := os.Stat(last); st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", st.Mode())
	}
}

func TestSchemaChange(t *testing.T) {
	before := "x data: schema v4, listening\nx data: schema v5, listening\n"
	if f, to, ok := schemaChange(before, "data: schema v7, listening"); !ok || f != 5 || to != 7 {
		t.Errorf("%d %d %v", f, to, ok)
	}
	if _, _, ok := schemaChange(before, "data: listen: address in use"); ok {
		t.Error("no schema line since: should be unknown")
	}
	if _, _, ok := schemaChange("", "data: schema v1"); ok {
		t.Error("no earlier line: should be unknown")
	}
}

func TestSameSwitch(t *testing.T) {
	a := &upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v2", Busy: &upctl.Busy{Turns: 1}, At: time.Now()}
	b := &upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v2", Busy: &upctl.Busy{Turns: 1}}
	if !sameSwitch(a, b) {
		t.Error("only At differs")
	}
	b.Busy.Turns = 2
	if sameSwitch(a, b) || sameSwitch(a, nil) || !sameSwitch(nil, nil) {
		t.Error("changed counts / nil handling")
	}
}

func healthVersion(t *testing.T, addr string, home string) string {
	t.Helper()
	tok, err := localauth.ClientToken(home)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/health", nil)
	localauth.SetBearer(req, tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return body["version"]
}

// waitState polls up.json until ok(state) or 30s.
func waitState(t *testing.T, home string, ok func(*upctl.State) bool) *upctl.State {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := upctl.ReadState(home); st != nil && ok(st) {
			return st
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _ := upctl.ReadState(home)
	t.Fatalf("state never matched; last: %+v", st)
	return nil
}

func switchEnv(t *testing.T) (home string, env []string, dataAddr, routerAddr string) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds seven programs")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	home = t.TempDir()
	dataAddr, routerAddr = freeAddr(t), freeAddr(t)
	env = []string{"MADS_DATA_ADDR=" + dataAddr, "MADS_ROUTER_ADDR=" + routerAddr,
		"MADS_UPDATE_ADDR=" + freeAddr(t), "MADS_APP_LOG_DIR=" + t.TempDir()}
	return
}

// TestUpSwitch: a request in mode now switches versions in place: same
// pid, current and previous moved, database backed up, new services.
// A when_idle request switches once the Router's /update/status says
// nothing is working (here: no sessions at all). The not-idle paths,
// including a Router that can't say, are covered against a fake status
// server in the unit tests.
func TestUpSwitch(t *testing.T) {
	home, env, dataAddr, routerAddr := switchEnv(t)
	buildInstall(t, home, "v0.0.1-a")
	b := installVersion(t, home, "v0.0.2-b", false, nil)
	st := installdir.New(home)
	a, _ := st.Current()

	// The shell says what it is; up.json records it, and it survives the exec of a switch.
	app := upctl.AppInfo{Kind: upctl.AppAppImage, Version: "0.0.1", ShellAPI: 1, Path: "/x/mads.AppImage"}
	env = append(env, upctl.AppEnv(&app)...)
	// With a shell attached an idle switch counts down first; nobody answers
	// here, so it goes ahead at the deadline (up_countdown.go).
	env = append(env, envCountdown+"=200ms", envCountdownGrace+"=300ms")
	p := startUp(t, home, env, "--exit-on-stdin-close")
	p.waitReady(t)
	pid := p.cmd.Process.Pid
	s := waitState(t, home, func(s *upctl.State) bool { return s.PID == pid })
	if s.Version != "v0.0.1-a" || s.RouterAddr != routerAddr || s.Switch != nil {
		t.Fatalf("state at start: %+v", s)
	}
	if s.App == nil || *s.App != app {
		t.Fatalf("app in up.json = %+v, want %+v", s.App, app)
	}

	// A request for something that can't work is refused and cleared.
	if err := upctl.WriteRequest(home, upctl.Request{Name: "v9", Mode: upctl.ModeNow}); err != nil {
		t.Fatal(err)
	}
	s = waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseFailed })
	if !strings.Contains(s.Switch.Detail, "not installed") {
		t.Errorf("failed state: %+v", s.Switch)
	}
	if r, _ := upctl.ReadRequest(home); r != nil {
		t.Errorf("request not cleared: %+v", r)
	}

	// When idle, and nothing is working: a countdown, then the switch.
	if err := upctl.WriteRequest(home, upctl.Request{Name: b, Mode: upctl.ModeWhenIdle}); err != nil {
		t.Fatal(err)
	}
	cd := waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseCountdown })
	if cd.Switch.To != b || cd.Switch.Deadline.IsZero() {
		t.Errorf("countdown state: %+v", cd.Switch)
	}
	if got, want := p.waitReady(t), "mads up: ready http://"+routerAddr; got != want {
		t.Fatalf("ready line = %q", got)
	}
	cur, _ := st.Current()
	prev := ""
	if l, err := os.Readlink(filepath.Join(home, "previous")); err == nil {
		prev = filepath.Base(l)
	}
	if cur.Name != b || prev != a.Name {
		t.Errorf("current %s previous %s; want %s, %s", cur.Name, prev, b, a.Name)
	}
	s = waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseDone })
	if s.PID != pid || s.Switch.To != b || s.Switch.From != a.Name || s.Version != "v0.0.2-b" {
		t.Errorf("done state: %+v %+v", s, s.Switch)
	}
	if s.App == nil || *s.App != app {
		t.Errorf("app after the switch = %+v, want %+v", s.App, app)
	}
	if !strings.Contains(s.Switch.Detail, "database backed up to") {
		t.Errorf("detail: %q", s.Switch.Detail)
	}
	// The new Update Service wrote the milestone and `mads up` marked the
	// outcome recorded: that is what a relaunching shell waits for.
	rec := waitState(t, home, func(s *upctl.State) bool {
		return s.Switch != nil && s.Switch.Phase == upctl.PhaseDone && s.Switch.Recorded
	})
	if rec.Switch.To != b {
		t.Errorf("recorded state: %+v", rec.Switch)
	}
	marker, err := os.ReadFile(filepath.Join(home, "run", "update-events.json"))
	if err != nil || strings.Count(string(marker), "done|") != 1 {
		t.Errorf("update-events.json = %q, %v; want the done milestone once", marker, err)
	}
	backups, _ := filepath.Glob(filepath.Join(home, "backups", a.Name+"-to-"+b+"-*", "mads.db"))
	if len(backups) != 1 {
		t.Errorf("backups: %v", backups)
	}
	for _, addr := range []string{dataAddr, routerAddr} {
		if v := healthVersion(t, addr, home); v != "v0.0.2-b" {
			t.Errorf("%s runs %q", addr, v)
		}
	}
	if r, _ := upctl.ReadRequest(home); r != nil {
		t.Errorf("request left behind: %+v", r)
	}
	if procs := runningFrom(filepath.Join(home, "versions", a.Name)); len(procs) > 0 {
		t.Errorf("old version still running: %v", procs)
	}

	// The app's stdin pipe still stops it, and the state goes away.
	_ = p.stdin.Close()
	if err := p.waitExit(t); err != nil {
		t.Fatalf("exit: %v\n%s", err, p.errB)
	}
	if st, _ := upctl.ReadState(home); st != nil {
		t.Errorf("state left after a clean exit: %+v", st)
	}
	t.Logf("mads up stderr:\n%s", p.errB)
}

// TestUpRollback: a version whose Data Service dies at start is rolled
// back, and not retried unless asked to "now". The Mesh Service counts the
// same (decision 24): a version that can't bring it up is no update.
func TestUpRollback(t *testing.T) {
	for _, svc := range []string{"data", "mesh"} {
		t.Run(svc, func(t *testing.T) { testUpRollback(t, svc) })
	}
}

func testUpRollback(t *testing.T, svc string) {
	home, env, dataAddr, _ := switchEnv(t)
	buildInstall(t, home, "v0.0.1-a")
	bad := installVersion(t, home, "v0.0.2-b", false, func(dist string) {
		bin := filepath.Join(dist, "bin", svc)
		_ = os.Remove(bin)
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	st := installdir.New(home)
	a, _ := st.Current()

	p := startUp(t, home, env, "--exit-on-stdin-close")
	p.waitReady(t)
	pid := p.cmd.Process.Pid
	if err := upctl.WriteRequest(home, upctl.Request{Name: bad, Mode: upctl.ModeNow}); err != nil {
		t.Fatal(err)
	}
	p.waitReady(t) // the old version, again
	s := waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseRolledBack })
	if cur, _ := st.Current(); cur.Name != a.Name {
		t.Errorf("current = %s, want %s", cur.Name, a.Name)
	}
	if s.PID != pid || s.Version != "v0.0.1-a" || s.Switch.To != bad || s.Switch.From != a.Name ||
		!strings.Contains(s.Switch.Detail, "did not come up") || !strings.Contains(s.Switch.Detail, svc) || !strings.Contains(s.Switch.Detail, "database backed up to") {
		t.Errorf("rolled back state: %+v %+v", s, s.Switch)
	}
	if v := healthVersion(t, dataAddr, home); v != "v0.0.1-a" {
		t.Errorf("data runs %q", v)
	}

	// No automatic retry: a when_idle request for the failed version is refused.
	if err := upctl.WriteRequest(home, upctl.Request{Name: bad, Mode: upctl.ModeWhenIdle}); err != nil {
		t.Fatal(err)
	}
	s = waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseFailed })
	if !strings.Contains(s.Switch.Detail, "did not come up last time") {
		t.Errorf("detail: %q", s.Switch.Detail)
	}
	_ = p.stdin.Close()
	_ = p.waitExit(t)
	t.Logf("mads up stderr:\n%s", p.errB)
}

// Who asked, and which request it was, ride from the request through the
// waiting, switching and done states and a rollback, so the Update Service
// can name the device and write each milestone once.
func TestSwitchStatesCarryTheRequest(t *testing.T) {
	asked := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	req := upctl.Request{Name: "v2", Mode: upctl.ModeWhenIdle, RequestedAt: asked, By: &upctl.By{Device: "FP-MAC", Name: "mac"}}
	waiting := forRequest(&upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v2"}, req)
	if waiting.By == nil || waiting.By.Name != "mac" || !waiting.RequestedAt.Equal(asked) {
		t.Fatalf("waiting = %+v", waiting)
	}
	prior := &upctl.State{Switch: forRequest(&upctl.SwitchState{Phase: upctl.PhaseSwitching, To: "v2", Mode: req.Mode}, req)}

	// The new version's ready state.
	home := t.TempDir()
	u := &upRun{home: home, supervisor: true, stderr: io.Discard, name: "v2", switchedFrom: "v1", prior: prior, info: installdir.Info{Version: "v2"}}
	u.writeReadyState()
	st, err := upctl.ReadState(home)
	if err != nil || st == nil || st.Switch == nil || st.Switch.Phase != upctl.PhaseDone || st.Switch.By == nil || st.Switch.By.Device != "FP-MAC" || !st.Switch.RequestedAt.Equal(asked) {
		t.Fatalf("done state = %+v, %v", st, err)
	}
	// A rollback keeps it too (the old version's ready state copies it).
	rb := carryRequest(&upctl.SwitchState{Phase: upctl.PhaseRolledBack, To: "v2", From: "v1"}, prior)
	if rb.By == nil || !rb.RequestedAt.Equal(asked) {
		t.Fatalf("rolled back = %+v", rb)
	}
	// A new request for the same versions is a different switch.
	other := forRequest(&upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v2"}, upctl.Request{Name: "v2", Mode: req.Mode, RequestedAt: asked.Add(time.Hour)})
	if sameSwitch(waiting, other) {
		t.Error("two requests read as one switch")
	}
	// Requests compare by value, not by the By pointer.
	again := req
	again.By = &upctl.By{Device: "FP-MAC", Name: "mac"}
	if !sameRequest(req, again) || sameRequest(req, upctl.Request{Name: "v2", Mode: req.Mode, RequestedAt: asked}) {
		t.Error("sameRequest")
	}
}

// TestInstallApplyThroughMadsUp: `mads versions install DIR --apply` with a
// live mads up writes a when_idle request instead of moving current, and
// mads up switches to the new version once nothing is working.
func TestInstallApplyThroughMadsUp(t *testing.T) {
	home, env, dataAddr, routerAddr := switchEnv(t)
	t.Setenv("MADS_HOME", home)
	buildInstall(t, home, "v0.0.1-a")
	st := installdir.New(home)
	a, _ := st.Current()
	p := startUp(t, home, env, "--exit-on-stdin-close")
	p.waitReady(t)
	pid := p.cmd.Process.Pid
	waitState(t, home, func(s *upctl.State) bool { return s.PID == pid })

	// What install-local does after building: install the dist, applying it.
	// A second build is installed first, without switching, to get a dist
	// to hand to the command.
	b := installVersion(t, home, "v0.0.2-b", false, nil)
	var out strings.Builder
	if err := versionsApply(st, b, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "will switch to it when idle") {
		t.Errorf("output: %q", out.String())
	}
	if got, want := p.waitReady(t), "mads up: ready http://"+routerAddr; got != want {
		t.Fatalf("ready line = %q", got)
	}
	cur, _ := st.Current()
	if cur.Name != b {
		t.Errorf("current = %s, want %s", cur.Name, b)
	}
	s := waitState(t, home, func(s *upctl.State) bool { return s.Switch != nil && s.Switch.Phase == upctl.PhaseDone })
	if s.PID != pid || s.Switch.To != b || s.Switch.From != a.Name {
		t.Errorf("done state: %+v %+v", s, s.Switch)
	}
	for _, addr := range []string{dataAddr, routerAddr} {
		if v := healthVersion(t, addr, home); v != "v0.0.2-b" {
			t.Errorf("%s runs %q", addr, v)
		}
	}
	// Installing what already runs is a no-op.
	out.Reset()
	if err := versionsApply(st, b, false, &out); err != nil || !strings.Contains(out.String(), "already runs") {
		t.Errorf("reapply: %q %v", out.String(), err)
	}
	_ = p.stdin.Close()
	_ = p.waitExit(t)
}
