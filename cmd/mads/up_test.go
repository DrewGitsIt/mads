package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
)

func TestParseUpArgs(t *testing.T) {
	cases := []struct {
		args    []string
		want    upOptions
		help    bool
		wantErr string
	}{
		{nil, upOptions{}, false, ""},
		{[]string{"--exit-on-stdin-close"}, upOptions{ExitOnStdinClose: true}, false, ""},
		{[]string{"--restart", "--reuse-any"}, upOptions{Restart: true, ReuseAny: true}, false, ""},
		{[]string{"-restart"}, upOptions{Restart: true}, false, ""},
		{[]string{"--help"}, upOptions{}, true, ""},
		{[]string{"-h"}, upOptions{}, true, ""},
		{[]string{"--bogus"}, upOptions{}, false, "bogus"},
		{[]string{"extra"}, upOptions{}, false, "unexpected argument extra"},
	}
	for _, c := range cases {
		got, help, err := parseUpArgs(c.args)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%v: err = %v, want %q", c.args, err, c.wantErr)
			}
			continue
		}
		if err != nil || got != c.want || help != c.help {
			t.Errorf("%v: got %+v help=%v err=%v", c.args, got, help, err)
		}
	}
}

func TestResolveInstall(t *testing.T) {
	root := t.TempDir()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	inst := filepath.Join(real, "versions", "v1")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(inst, "bin"), 0o755))
	must(os.WriteFile(filepath.Join(inst, "bin", "mads"), nil, 0o755))
	must(os.WriteFile(filepath.Join(inst, "VERSION.json"), []byte("{}"), 0o644))
	must(os.Symlink(filepath.Join("versions", "v1"), filepath.Join(real, "current")))

	// By way of current, the real versions/<name> comes back.
	got, err := resolveInstall(filepath.Join(real, "current", "bin", "mads"))
	if err != nil || got != inst {
		t.Errorf("through current: %q, %v; want %q", got, err, inst)
	}
	if got, err = resolveInstall(filepath.Join(inst, "bin", "mads")); err != nil || got != inst {
		t.Errorf("direct: %q, %v", got, err)
	}

	// A checkout's bin/mads has no VERSION.json beside bin/.
	co := filepath.Join(real, "checkout")
	must(os.MkdirAll(filepath.Join(co, "bin"), 0o755))
	must(os.WriteFile(filepath.Join(co, "bin", "mads"), nil, 0o755))
	// A mads outside any bin/.
	must(os.WriteFile(filepath.Join(inst, "mads"), nil, 0o755))
	for _, p := range []string{filepath.Join(co, "bin", "mads"), filepath.Join(inst, "mads"), filepath.Join(real, "missing")} {
		if _, err := resolveInstall(p); !errors.Is(err, errNotInstall) {
			t.Errorf("%s: err = %v, want errNotInstall", p, err)
		}
	}
	if !strings.Contains(errNotInstall.Error(), "in a checkout use scripts/app.sh") {
		t.Errorf("message: %v", errNotInstall)
	}
}

func TestUpReuseDecision(t *testing.T) {
	const dir = "/home/u/.mads/versions/v1.2.0"
	const other = "/home/u/.mads/versions/v1.1.0/bin/data"
	cases := []struct {
		name     string
		r        upRunning
		want     string
		reuseAny bool
		verdict  upVerdict
	}{
		{"nothing running", upRunning{}, "v1.2.0", false, upStart},
		{"same clean version, other dir", upRunning{Answering: true, Version: "v1.2.0", Exe: other}, "v1.2.0", false, upReuse},
		{"same clean version, exe unknown", upRunning{Answering: true, Version: "v1.2.0"}, "v1.2.0", false, upReuse},
		{"different version", upRunning{Answering: true, Version: "v1.1.0", Exe: other}, "v1.2.0", false, upRefuse},
		{"older build, no version", upRunning{Answering: true}, "v1.2.0", false, upRefuse},
		{"dirty, same dir", upRunning{Answering: true, Version: "v1.2.0-3-gabc-dirty", Exe: dir + "/bin/data"}, "v1.2.0-3-gabc-dirty", false, upReuse},
		{"dirty, other dir", upRunning{Answering: true, Version: "v1.2.0-3-gabc-dirty", Exe: other}, "v1.2.0-3-gabc-dirty", false, upRefuse},
		{"dirty, exe unknown", upRunning{Answering: true, Version: "v1.2.0-3-gabc-dirty"}, "v1.2.0-3-gabc-dirty", false, upRefuse},
		{"dirty vs clean", upRunning{Answering: true, Version: "v1.2.0-dirty", Exe: dir + "/bin/data"}, "v1.2.0", false, upRefuse},
		{"reuse-any, different version", upRunning{Answering: true, Version: "v0.1.0", Exe: other}, "v1.2.0", true, upReuse},
		{"reuse-any, older build", upRunning{Answering: true}, "v1.2.0", true, upReuse},
		{"reuse-any, nothing running", upRunning{}, "v1.2.0", true, upStart},
		{"sibling dir with the install's name as prefix", upRunning{Answering: true, Version: "v1-dirty", Exe: dir + "-x/bin/data"}, "v1-dirty", false, upRefuse},
	}
	for _, c := range cases {
		if got := upReuseDecision(c.r, c.want, dir, c.reuseAny); got != c.verdict {
			t.Errorf("%s: verdict %d, want %d", c.name, got, c.verdict)
		}
	}
}

func TestUpMeshReuseDecision(t *testing.T) {
	const dir = "/h/versions/v1"
	cases := []struct {
		name     string
		pid      int
		exe      string
		reuseAny bool
		want     upVerdict
	}{
		{"none", 0, "", false, upStart},
		{"from this install", 7, dir + "/bin/mesh", false, upReuse},
		{"from another install", 7, "/h/versions/v0/bin/mesh", false, upRefuse},
		{"exe unknown", 7, "", false, upRefuse},
		{"reuse-any", 7, "/h/versions/v0/bin/mesh", true, upReuse},
	}
	for _, c := range cases {
		if got := upMeshReuseDecision(c.pid, c.exe, dir, c.reuseAny); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestUpHelp(t *testing.T) {
	var out strings.Builder
	if err := cmdUp([]string{"--help"}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"--exit-on-stdin-close", "--restart", "--reuse-any", "mads up: ready", "MADS_APP_LOG_DIR"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("help lacks %q", w)
		}
	}
}

// TestUpRefusesOutsideInstall: the test binary is not in an install.
func TestUpRefusesOutsideInstall(t *testing.T) {
	if err := cmdUp(nil, nil, io.Discard, io.Discard); !errors.Is(err, errNotInstall) {
		t.Fatalf("err = %v", err)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// buildInstall builds the seven programs, stamped version, into a temp
// MADS_HOME's current install.
func buildInstall(t *testing.T, home, version string) {
	t.Helper()
	installVersion(t, home, version, true, nil)
}

// installVersion builds the seven programs stamped version and installs
// them, switching to it if asked. tweak may change the built tree before
// it is installed; it returns the installed directory's name.
func installVersion(t *testing.T, home, version string, switchTo bool, tweak func(dist string)) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	pkgs := map[string]string{"mads": "./cmd/mads", "data": "./services/data", "router": "./services/router",
		"session": "./services/session", "pipeline": "./services/pipeline", "mesh": "./services/mesh", "update": "./services/update"}
	for name, pkg := range pkgs {
		cmd := exec.Command("go", "build", "-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version="+version,
			"-o", filepath.Join(dist, "bin", name), pkg)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, b)
		}
	}
	if err := os.MkdirAll(filepath.Join(dist, "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "ui", "index.html"), []byte("<html>ui</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tweak != nil {
		tweak(dist)
	}
	st := installdir.New(home)
	res, err := st.Install(dist, installdir.InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if switchTo {
		if err := st.Switch(res.Name); err != nil {
			t.Fatal(err)
		}
	}
	return res.Name
}

type upProc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	ready chan string
	errB  *strings.Builder
	done  chan error
}

// upTestEnv is the environment for every mads up a test starts: the
// services it runs must never reach the user's own state. A test Router on
// the real database runs its boot sweep on the user's live sessions, and its
// Mesh Service probes their paired devices (2026-12-02). mads.db follows
// MADS_HOME now; HOME goes too, so no other default lands in ~.
func upTestEnv(home string, env []string) []string {
	return append(os.Environ(), append([]string{"MADS_HOME=" + home, "HOME=" + home}, env...)...)
}

func startUp(t *testing.T, home string, env []string, args ...string) *upProc {
	t.Helper()
	cmd := exec.Command(filepath.Join(home, "current", "bin", "mads"), append([]string{"up"}, args...)...)
	cmd.Env = upTestEnv(home, env)
	p := &upProc{cmd: cmd, ready: make(chan string, 4), errB: &strings.Builder{}, done: make(chan error, 1)}
	var err error
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = p.errB
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			p.ready <- sc.Text()
		}
		p.done <- cmd.Wait()
		close(exited)
	}()
	// Closing stdin makes mads up stop its services and exit. Killing it
	// straight away orphaned data/router/mesh, which kept writing into home
	// while t.TempDir removed it ("directory not empty") and outlived the test.
	t.Cleanup(func() {
		_ = p.stdin.Close()
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	return p
}

func (p *upProc) waitReady(t *testing.T) string {
	t.Helper()
	select {
	case line := <-p.ready:
		return line
	case err := <-p.done:
		t.Fatalf("mads up exited before ready: %v\n%s", err, p.errB)
	case <-time.After(60 * time.Second):
		t.Fatalf("no ready line in 60s\n%s", p.errB)
	}
	return ""
}

func (p *upProc) waitExit(t *testing.T) error {
	t.Helper()
	select {
	case err := <-p.done:
		return err
	case <-time.After(60 * time.Second):
		t.Fatalf("mads up did not exit in 60s\n%s", p.errB)
	}
	return nil
}

// runningFrom lists pids whose executable lives under dir/bin (linux /proc).
func runningFrom(dir string) []string {
	var out []string
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if p, err := os.Readlink("/proc/" + e.Name() + "/exe"); err == nil && strings.HasPrefix(p, dir+"/bin/") {
			out = append(out, e.Name()+" "+filepath.Base(p))
		}
	}
	return out
}

// TestUpLifecycle builds a real install and runs mads up on free ports: the
// ready line, the Router's /health, then stdin's EOF stops them all.
func TestUpLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds seven programs")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	home := t.TempDir()
	buildInstall(t, home, "v9.9.9-test")
	instDir, err := installdir.New(home).CurrentDir()
	if err != nil {
		t.Fatal(err)
	}
	instDir, _ = filepath.EvalSymlinks(instDir)
	dataAddr, routerAddr := freeAddr(t), freeAddr(t)
	logs := t.TempDir()
	env := []string{"MADS_DATA_ADDR=" + dataAddr, "MADS_ROUTER_ADDR=" + routerAddr, "MADS_UPDATE_ADDR=" + freeAddr(t), "MADS_APP_LOG_DIR=" + logs}

	p := startUp(t, home, env, "--exit-on-stdin-close")
	if got, want := p.waitReady(t), "mads up: ready http://"+routerAddr; got != want {
		t.Fatalf("ready line = %q, want %q", got, want)
	}
	resp, err := http.Get("http://" + routerAddr + "/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("router /health = %d", resp.StatusCode)
	}
	if procs := runningFrom(instDir); len(procs) < 5 { // mads, data, update, router, mesh
		t.Errorf("running from the install: %v", procs)
	}
	for _, n := range []string{"data", "update", "router", "mesh"} {
		if _, err := os.Stat(filepath.Join(logs, "mads-"+n+".log")); err != nil {
			t.Errorf("log: %v", err)
		}
	}

	// A second mads up reuses all four and leaves them running when it ends.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	second := exec.CommandContext(ctx, filepath.Join(home, "current", "bin", "mads"), "up", "--exit-on-stdin-close")
	second.Env = upTestEnv(home, env)
	second.Stdin = strings.NewReader("")
	var sErr strings.Builder
	second.Stderr = &sErr
	b, err := second.Output()
	if err != nil || !strings.Contains(string(b), "ready") {
		t.Fatalf("second up: %v %q\n%s", err, b, &sErr)
	}
	if !strings.Contains(sErr.String(), "reusing the Router") {
		t.Errorf("second up stderr: %s", &sErr)
	}
	if procs := runningFrom(instDir); len(procs) < 4 {
		t.Errorf("reused services were stopped: %v", procs)
	}

	_ = p.stdin.Close()
	if err := p.waitExit(t); err != nil {
		t.Fatalf("exit: %v\n%s", err, p.errB)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(runningFrom(instDir)) > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if procs := runningFrom(instDir); len(procs) > 0 {
		t.Errorf("still running after stdin close: %v\n%s", procs, p.errB)
	}
	for _, a := range []string{routerAddr, dataAddr} {
		if _, err := http.Get(fmt.Sprintf("http://%s/health", a)); err == nil {
			t.Errorf("%s still answers", a)
		}
	}
}

func TestUpdateBackoff(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for n, w := range want {
		if got := updateBackoff(n); got != w {
			t.Errorf("updateBackoff(%d) = %s, want %s", n, got, w)
		}
	}
	if got := updateBackoff(-3); got != time.Second {
		t.Errorf("updateBackoff(-3) = %s", got)
	}
	if got := updateBackoff(1000); got != 30*time.Second {
		t.Errorf("updateBackoff(1000) = %s", got)
	}
}

// pidOf returns the pid of the program named prog running from dir/bin.
func pidOf(dir, prog string) int {
	for _, p := range runningFrom(dir) {
		var pid int
		var name string
		if _, err := fmt.Sscanf(p, "%d %s", &pid, &name); err == nil && name == prog {
			return pid
		}
	}
	return 0
}

// TestUpUpdateServiceCrashIsNotFatal: the Update Service is not critical.
// Kill it and mads up keeps running (it exits 1 for a dead Data, Router or
// Mesh Service), the Router answers 502 on /update/* meanwhile, and the
// service comes back on its own.
func TestUpUpdateServiceCrashIsNotFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("builds seven programs")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	home := t.TempDir()
	buildInstall(t, home, "v9.9.9-test")
	instDir, err := installdir.New(home).CurrentDir()
	if err != nil {
		t.Fatal(err)
	}
	instDir, _ = filepath.EvalSymlinks(instDir)
	routerAddr, updateAddr := freeAddr(t), freeAddr(t)
	env := []string{"MADS_DATA_ADDR=" + freeAddr(t), "MADS_ROUTER_ADDR=" + routerAddr, "MADS_UPDATE_ADDR=" + updateAddr, "MADS_APP_LOG_DIR=" + t.TempDir()}
	tok, err := localauth.LoadOrCreate(home)
	if err != nil {
		t.Fatal(err)
	}
	updateStatus := func() int {
		req, _ := http.NewRequest(http.MethodGet, "http://"+routerAddr+"/update/status", nil)
		localauth.SetBearer(req, tok.Token())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	p := startUp(t, home, env, "--exit-on-stdin-close")
	p.waitReady(t)
	first := pidOf(instDir, "update")
	if first == 0 {
		t.Fatalf("no update service running: %v", runningFrom(instDir))
	}
	if got := updateStatus(); got != http.StatusOK {
		t.Fatalf("/update/status before the crash = %d", got)
	}

	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Down: 502 through the Router, which itself stays up.
	deadline := time.Now().Add(10 * time.Second)
	for updateStatus() != http.StatusBadGateway {
		if time.Now().After(deadline) {
			t.Fatalf("/update/status never answered 502 while the service was down\n%s", p.errB)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Back, as a new process, within the first backoff step or so.
	deadline = time.Now().Add(20 * time.Second)
	for updateStatus() != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatalf("the update service did not come back\n%s", p.errB)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if again := pidOf(instDir, "update"); again == 0 || again == first {
		t.Errorf("update pid %d after restart, was %d", again, first)
	}
	select {
	case err := <-p.done:
		t.Fatalf("mads up exited after the update service died: %v\n%s", err, p.errB)
	default:
	}
	if resp, err := http.Get("http://" + routerAddr + "/health"); err != nil || resp.StatusCode != 200 {
		t.Errorf("router /health after the crash: %v", err)
	} else {
		_ = resp.Body.Close()
	}

	_ = p.stdin.Close()
	if err := p.waitExit(t); err != nil {
		t.Fatalf("exit: %v\n%s", err, p.errB)
	}
	if !strings.Contains(p.errB.String(), "restarting in") {
		t.Errorf("the crash was not logged:\n%s", p.errB)
	}
}

func TestChildEnvDropsTheShellsIdentity(t *testing.T) {
	in := []string{"PATH=/bin", "MADS_APP_KIND=appimage", "MADS_APP_VERSION=0.1.0", "MADS_SHELL_API=1",
		"MADS_APP_PATH=/x/mads.AppImage", "MADS_APP_LOG_DIR=/logs", "MADS_HOME=/h"}
	got := childEnv(in)
	want := []string{"PATH=/bin", "MADS_APP_LOG_DIR=/logs", "MADS_HOME=/h"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("childEnv = %v, want %v", got, want)
	}
}

// An install an updater from before the Update Service made (v0.1.0-rc.3
// and older copy only the programs they knew) has no bin/update. mads up
// still starts it, without updates, instead of refusing the install and
// making the switch roll back (found updating Drew's workstation rc.3 to
// rc.8, 2026-12-03).
func TestUpStartsAnInstallWithoutTheUpdateService(t *testing.T) {
	if testing.Short() {
		t.Skip("builds seven programs")
	}
	// pidOf reads linux /proc to see which services run.
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	home := t.TempDir()
	buildInstall(t, home, "v9.9.9-test")
	instDir, err := installdir.New(home).CurrentDir()
	if err != nil {
		t.Fatal(err)
	}
	instDir, _ = filepath.EvalSymlinks(instDir)
	if err := os.Remove(filepath.Join(instDir, "bin", "update")); err != nil {
		t.Fatal(err)
	}
	routerAddr := freeAddr(t)
	env := []string{"MADS_DATA_ADDR=" + freeAddr(t), "MADS_ROUTER_ADDR=" + routerAddr, "MADS_UPDATE_ADDR=" + freeAddr(t), "MADS_APP_LOG_DIR=" + t.TempDir()}
	p := startUp(t, home, env, "--exit-on-stdin-close")
	if got, want := p.waitReady(t), "mads up: ready http://"+routerAddr; got != want {
		t.Fatalf("ready line %q, want %q", got, want)
	}
	if pid := pidOf(instDir, "update"); pid != 0 {
		t.Fatalf("an update service is running (pid %d) from an install without one", pid)
	}
	for _, name := range []string{"data", "router", "mesh"} {
		if pidOf(instDir, name) == 0 {
			t.Errorf("%s isn't running: %v", name, runningFrom(instDir))
		}
	}
}
