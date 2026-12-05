package upctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRequestRoundTrip(t *testing.T) {
	home := t.TempDir()
	if r, err := ReadRequest(home); r != nil || err != nil {
		t.Fatalf("empty home: %+v %v", r, err)
	}
	if err := WriteRequest(home, Request{Name: "v0.2.0", Mode: "later"}); err == nil {
		t.Fatal("a bad mode was accepted")
	}
	if err := WriteRequest(home, Request{Name: "v0.2.0", Mode: ModeWhenIdle}); err != nil {
		t.Fatal(err)
	}
	r, err := ReadRequest(home)
	if err != nil || r == nil || r.Name != "v0.2.0" || r.Mode != ModeWhenIdle || r.RequestedAt.IsZero() {
		t.Fatalf("read back %+v %v", r, err)
	}
	fi, err := os.Stat(filepath.Join(home, "run", requestFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("request file mode: %v %v", fi.Mode(), err)
	}
	if err := ClearRequest(home); err != nil {
		t.Fatal(err)
	}
	if err := ClearRequest(home); err != nil {
		t.Fatalf("clearing twice: %v", err)
	}
	if r, _ := ReadRequest(home); r != nil {
		t.Fatal("request still there after ClearRequest")
	}
}

func TestStateAndAlive(t *testing.T) {
	home := t.TempDir()
	s := State{PID: os.Getpid(), Install: "/x/versions/v0.1.0", Version: "v0.1.0", RouterAddr: "localhost:1",
		Switch: &SwitchState{Phase: PhaseWaitingIdle, To: "v0.2.0", Busy: &Busy{Turns: 2}}}
	if err := WriteState(home, s); err != nil {
		t.Fatal(err)
	}
	got, err := ReadState(home)
	if err != nil || got == nil || !got.Alive() || got.Switch.Busy.Turns != 2 || got.Switch.Busy.Idle() {
		t.Fatalf("read back %+v %v", got, err)
	}
	got.PID = 1 << 30 // no such process
	if got.Alive() {
		t.Fatal("a dead pid reads as alive")
	}
	var none *State
	if none.Alive() {
		t.Fatal("nil state reads as alive")
	}
	if err := ClearState(home); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadState(home); got != nil {
		t.Fatal("state still there after ClearState")
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "run", stateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(home); err == nil {
		t.Fatal("a corrupt state file read without error")
	}
}

func TestStateAppRoundTripAndOlderFile(t *testing.T) {
	home := t.TempDir()
	app := &AppInfo{Kind: AppAppImage, Version: "0.1.0-rc.3", ShellAPI: 1, Path: "/home/u/mads.AppImage"}
	if err := WriteState(home, State{PID: os.Getpid(), Version: "v0.1.0-rc.3", App: app}); err != nil {
		t.Fatal(err)
	}
	s, err := ReadState(home)
	if err != nil || s == nil || s.App == nil || *s.App != *app || !s.App.HasApp() {
		t.Fatalf("read back %+v %v", s, err)
	}
	// An up.json written before the app field existed has no app, and no error.
	old := `{"pid": 1, "install": "/x", "version": "v0.1.0-rc.2", "router_addr": "localhost:1", "started_at": "2026-12-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(home, "run", stateFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = ReadState(home)
	if err != nil || s == nil || s.App != nil || s.App.HasApp() {
		t.Fatalf("older file: %+v %v", s, err)
	}
	// A state with no app writes no app key at all.
	if err := WriteState(home, State{PID: 1}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, "run", stateFile))
	if strings.Contains(string(b), `"app"`) {
		t.Errorf("an absent app was written: %s", b)
	}
}

func TestAppEnvRoundTrip(t *testing.T) {
	app := &AppInfo{Kind: AppDeb, Version: "0.1.0", ShellAPI: 2, Path: "/opt/mads/mads"}
	env := AppEnv(app)
	get := func(k string) string {
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, k+"="); ok {
				return v
			}
		}
		return ""
	}
	got := AppFromEnv(get)
	if got == nil || *got != *app {
		t.Fatalf("round trip = %+v, want %+v", got, app)
	}
	for _, e := range env {
		if !IsAppEnv(e) {
			t.Errorf("%q is not recognised as the shell's", e)
		}
	}
	if IsAppEnv("MADS_APP_LOG_DIR=/x") || IsAppEnv("MADS_HOME=/x") {
		t.Error("an unrelated MADS_ variable was taken for the shell's")
	}
	if AppFromEnv(func(string) string { return "" }) != nil || AppEnv(nil) != nil {
		t.Error("no shell should be nil")
	}
	// A bad shell api is dropped, the rest kept.
	g := AppFromEnv(func(k string) string {
		return map[string]string{EnvAppKind: AppMac, EnvAppShellAPI: "x"}[k]
	})
	if g == nil || g.Kind != AppMac || g.ShellAPI != 0 {
		t.Errorf("bad api: %+v", g)
	}
	if (&AppInfo{Kind: AppNone}).HasApp() {
		t.Error("none counts as an app")
	}
}

func TestAppInstallerSurvivesTheEnvironment(t *testing.T) {
	a := &AppInfo{Kind: AppAppImage, Version: "0.1.0-rc.2", ShellAPI: 1, Path: "/x/mads.AppImage", Installer: InstallerServices}
	env := map[string]string{}
	for _, e := range AppEnv(a) {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
		if !IsAppEnv(e) {
			t.Errorf("%s is not recognised as the shell's", k)
		}
	}
	if got := AppFromEnv(func(k string) string { return env[k] }); got == nil || *got != *a {
		t.Errorf("round trip = %+v, want %+v", got, a)
	}
}

// The countdown's answer names the request it answers; a stale one releases nothing.
func TestProceedIsPerRequest(t *testing.T) {
	home := t.TempDir()
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if ProceedFor(home, at) {
		t.Fatal("proceed with no file")
	}
	if err := WriteProceed(home, at); err != nil {
		t.Fatal(err)
	}
	if !ProceedFor(home, at) {
		t.Error("the answer to this request was not seen")
	}
	if ProceedFor(home, at.Add(time.Second)) {
		t.Error("the answer to one request released another")
	}
	if err := ClearProceed(home); err != nil || ProceedFor(home, at) {
		t.Errorf("cleared: %v", err)
	}
	if err := ClearProceed(home); err != nil {
		t.Errorf("clearing nothing: %v", err)
	}
}

// The countdown and the recorded flag survive the state file.
func TestCountdownStateRoundTrip(t *testing.T) {
	home := t.TempDir()
	dl := time.Date(2026, 12, 5, 10, 0, 7, 0, time.UTC)
	in := State{PID: 1, Switch: &SwitchState{Phase: PhaseCountdown, To: "v2", Deadline: dl, CountdownSeconds: 3}}
	if err := WriteState(home, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadState(home)
	if err != nil || out.Switch == nil || out.Switch.Phase != PhaseCountdown || !out.Switch.Deadline.Equal(dl) || out.Switch.CountdownSeconds != 3 || out.Switch.Recorded {
		t.Fatalf("round trip: %+v %v", out, err)
	}
	in.Switch = &SwitchState{Phase: PhaseDone, Recorded: true}
	if err := WriteState(home, in); err != nil {
		t.Fatal(err)
	}
	if out, _ := ReadState(home); out == nil || !out.Switch.Recorded {
		t.Errorf("recorded lost: %+v", out)
	}
}
