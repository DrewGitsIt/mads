package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/appdiscover"
	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/fdhygiene"
	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/shellapi"
	"github.com/drewkidwell/mads/pkg/upctl"
)

const upUsage = `usage: mads up [--exit-on-stdin-close] [--restart] [--reuse-any]

Starts the Data Service, Update Service, Router and Mesh Service from this
install, or reuses ones already running, then stays in the foreground. It prints one
line to stdout when the Router answers:

  mads up: ready http://<router-addr>

Everything else goes to stderr. Run it from an install (make install-local,
or the app); in a checkout use scripts/app.sh.

On SIGINT or SIGTERM (or, with --exit-on-stdin-close, when stdin reaches
EOF) it stops only what it started: the Mesh Service, the Router with every
session and pipeline child, the Update Service, then the Data Service. Reused
services are left running. If the Data Service, Router or Mesh Service it
started dies, it stops the rest and exits 1. The Update Service is not
critical: if it dies, mads up restarts it with a growing pause (1s, 2s ...
30s) and the Router answers 502 on /update/* meanwhile.

The programs run from this install's own bin/, resolved now, so switching
current later never mixes versions into them. A service already answering is
reused only if its /health version is this install's (a dirty build must
also run from this install's directory), and the Mesh Service only if it runs
from this install's directory; otherwise mads up exits 1 and says what is
running.

Switching versions: while it runs, mads up polls $MADS_HOME/run for an update
request (the Router writes it when the user clicks Restart now or Later).
A request names an installed, clean version under versions/. In mode
when_idle it waits until no agent is mid-turn and no pipeline task is
running (asking the Router); in mode now it doesn't wait. With an app
attached it then counts down (phase countdown, about 3 seconds) for the
window to answer, and goes ahead at the deadline if nothing does. It then stops the
services (reused ones too), copies the database to
$MADS_HOME/backups/<from>-to-<to>-<time>/ (the newest 3 are kept), points
current at the new version and re-runs itself from there, keeping its
process and stdin. If the new version's services don't come up healthy it
points current back, runs the old version again and does not retry the
failed version unless asked with mode now. Progress is in
$MADS_HOME/run/up.json.

Options:
  --exit-on-stdin-close  Stop when stdin is closed: the app's way to stop it.
  --restart              First stop whatever runs on the Data and Router
                         addresses and the Mesh Service (any build), with
                         every session and pipeline child. A turn in
                         progress is cut off.
  --reuse-any            Reuse whatever answers, whatever its version.

Environment:
  MADS_HOME         State root (default ~/.mads).
  MADS_DATA_ADDR    Data Service address (default localhost:17374).
  MADS_ROUTER_ADDR  Router address (default localhost:17373).
  MADS_UPDATE_ADDR  Update Service address (default localhost:17376).
  MADS_APP_LOG_DIR  Where the service logs go (default $MADS_HOME/logs).
                    mads.db lives in MADS_HOME; a switch backs it up first.
`

const (
	upStartupWait      = 30 * time.Second // as scripts/app.sh wait_up
	upMeshWait         = 10 * time.Second
	upStopWait         = 30 * time.Second // SIGTERM to SIGKILL, per service
	upUpdateStable     = 30 * time.Second // an Update Service that ran this long before dying starts its backoff afresh
	upUpdateBackoffMax = 30 * time.Second
	upChildrenWait     = 15 * time.Second // a pipeline takes up to 10s to stop
)

type upOptions struct {
	ExitOnStdinClose bool
	Restart          bool
	ReuseAny         bool
}

// parseUpArgs parses mads up's arguments; help is true for -h/--help.
func parseUpArgs(args []string) (opts upOptions, help bool, err error) {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opts.ExitOnStdinClose, "exit-on-stdin-close", false, "")
	fs.BoolVar(&opts.Restart, "restart", false, "")
	fs.BoolVar(&opts.ReuseAny, "reuse-any", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, fmt.Errorf("up: %w\n%s", err, upUsage)
	}
	if fs.NArg() > 0 {
		return opts, false, fmt.Errorf("up: unexpected argument %s\n%s", fs.Arg(0), upUsage)
	}
	return opts, false, nil
}

// checkInstallComplete: dir holds every program and the UI mads up runs.
func checkInstallComplete(dir string) error {
	// bin/update is not required: an updater from before the Update Service
	// (v0.1.0-rc.3 and older) installs only the programs it knew, and mads up
	// must still start such an install (it runs without updates; see
	// startServices).
	for _, f := range []string{"bin/data", "bin/router", "bin/session", "bin/pipeline", "bin/mesh", "ui/index.html"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return fmt.Errorf("up: the install at %s is incomplete: %s is missing", dir, f)
		}
	}
	return nil
}

var errNotInstall = errors.New("mads up runs from an install (make install-local, or the app); in a checkout use scripts/app.sh")

// resolveInstall is the install dir for the mads executable exe: the
// parent of its bin/, if that holds a VERSION.json. exe is resolved through
// symlinks first, so running it by way of current still names the real
// versions/<name> directory.
func resolveInstall(exe string) (string, error) {
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", errNotInstall
	}
	binDir := filepath.Dir(real)
	if filepath.Base(binDir) != "bin" {
		return "", errNotInstall
	}
	dir := filepath.Dir(binDir)
	if _, err := os.Stat(filepath.Join(dir, "VERSION.json")); err != nil {
		return "", errNotInstall
	}
	return dir, nil
}

// upRunning is what answers on a service's address.
type upRunning struct {
	Answering bool
	Version   string // from /health; "" for a build that doesn't report one
	Exe       string // the listener's executable, "" if unknown
}

type upVerdict int

const (
	upStart  upVerdict = iota // nothing there: start our own
	upReuse                   // leave it running and use it
	upRefuse                  // something else is there: exit 1
)

// inDir reports whether path is under dir.
func inDir(path, dir string) bool {
	return path != "" && strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// upReuseDecision is scripts/app.sh's check_reuse_installed. Two dirty
// builds of one commit carry the same version string, so a dirty one must
// also run from this install's directory; a clean version is the same
// build wherever it runs from (decision 7).
func upReuseDecision(r upRunning, want, installDir string, reuseAny bool) upVerdict {
	if !r.Answering {
		return upStart
	}
	if reuseAny {
		return upReuse
	}
	if r.Version != "" && r.Version == want && (inDir(r.Exe, installDir) || !buildinfo.IsDirty(r.Version)) {
		return upReuse
	}
	return upRefuse
}

// upMeshReuseDecision is check_mesh_reuse_installed: the Mesh Service has no
// version to ask, so only where it runs from counts. pid 0 is none running.
func upMeshReuseDecision(pid int, exe, installDir string, reuseAny bool) upVerdict {
	switch {
	case pid == 0:
		return upStart
	case reuseAny || inDir(exe, installDir):
		return upReuse
	}
	return upRefuse
}

// upService is a process this invocation started.
type upService struct {
	name string
	cmd  *exec.Cmd
	pid  int
	done chan struct{} // closed once the process has been waited for
	log  *os.File
	at   time.Time // when it started
}

// upRun is one `mads up` invocation.
type upRun struct {
	opts       upOptions
	installDir string
	info       installdir.Info
	home       string
	dataAddr   string
	routerAddr string
	updateAddr string
	logDir     string
	token      string
	stdout     io.Writer
	stderr     io.Writer

	started []*upService // in start order
	died    chan *upService

	// Switching versions (up_switch.go).
	store        *installdir.Store
	name         string // this install's directory name under versions/
	switchedFrom string // MADS_UP_SWITCHED_FROM: we were exec'd by a switch from this version
	rolledBack   string // MADS_UP_ROLLED_BACK: this version failed to come up, we are the rollback
	prior        *upctl.State
	app          *upctl.AppInfo // the shell that started us (MADS_APP_*), kept across a switch
	supervisor   bool           // no other live mads up owns run/up.json
	ready        bool
	startedAt    time.Time
	sw           *upctl.SwitchState
	pending      *upctl.Request
	lastIdle     time.Time
	dataLogSize  int64 // the Data Service log's size when we started

	// The mesh as the previous version left it, after a switch
	// (up_meshhealth.go), and where the peer hellos' warnings arrive.
	meshBefore meshSnapshot
	warnings   chan []string

	// The countdown before a switch, and the record after one
	// (up_countdown.go).
	countdown, countdownGrace time.Duration
	recorded                  chan upctl.SwitchState

	updateFails int // consecutive quick deaths of the Update Service (its restart backoff)
	// noUpdateService: the install has no bin/update, so nothing starts or
	// restarts it.
	noUpdateService bool
}

func (u *upRun) logf(format string, a ...any) {
	_, _ = fmt.Fprintf(u.stderr, "mads up: "+format+"\n", a...)
}

// cmdUp is `mads up`.
func cmdUp(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	// Nothing `mads up` starts may inherit a descriptor its own parent leaked
	// (the Electron shell's DevTools socket reached an agent CLI that way).
	if _, err := fdhygiene.CloseOnExecInherited(); err != nil {
		_, _ = fmt.Fprintf(stderr, "mads up: can't check inherited descriptors: %v\n", err)
	}
	opts, help, err := parseUpArgs(args)
	if err != nil {
		return err
	}
	if help {
		_, _ = fmt.Fprint(stdout, upUsage)
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return errNotInstall
	}
	dir, err := resolveInstall(exe)
	if err != nil {
		return err
	}
	info, err := installdir.ReadInfo(dir)
	if err != nil {
		return fmt.Errorf("up: the install at %s has no readable VERSION.json: %w", dir, err)
	}
	if err := checkInstallComplete(dir); err != nil {
		return err
	}

	home := defaultMadsHome()
	// The install token (docs/LOCAL-FRONT-DOOR-DESIGN.md D7): the services
	// and the app need it, and our own /health calls send it.
	if _, err := localauth.LoadOrCreate(home); err != nil {
		return fmt.Errorf("up: token: %w", err)
	}
	tok, err := localauth.ClientToken(home)
	if err != nil {
		return fmt.Errorf("up: token: %w", err)
	}
	logDir := os.Getenv("MADS_APP_LOG_DIR")
	if logDir == "" {
		logDir = filepath.Join(home, "logs")
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return fmt.Errorf("up: %w", err)
	}

	u := &upRun{
		opts: opts, installDir: dir, info: info, home: home,
		dataAddr:   envOr("MADS_DATA_ADDR", "localhost:17374"),
		routerAddr: envOr("MADS_ROUTER_ADDR", "localhost:17373"),
		updateAddr: envOr("MADS_UPDATE_ADDR", "localhost:17376"),
		logDir:     logDir, token: tok, stdout: stdout, stderr: stderr,
		died:      make(chan *upService, 4),
		startedAt: time.Now().UTC(), store: installdir.New(home), name: filepath.Base(dir),
		switchedFrom: os.Getenv(envSwitchedFrom), rolledBack: os.Getenv(envRolledBack),
	}
	// Ours alone: the services we start must not inherit them.
	_ = os.Unsetenv(envSwitchedFrom)
	_ = os.Unsetenv(envRolledBack)
	u.meshBefore = readMeshBefore()
	u.warnings = make(chan []string, 1)
	u.recorded = make(chan upctl.SwitchState, 1)
	u.countdown = envDuration(envCountdown, upCountdown)
	u.countdownGrace = envDuration(envCountdownGrace, upCountdownGrace)
	u.prior, _ = upctl.ReadState(home)
	// The shell's identity goes to up.json, not to the services or the agent
	// CLIs under them. A switch execs us again with it (appEnv).
	u.app = upctl.AppFromEnv(os.Getenv)
	if u.app == nil && u.prior != nil && u.prior.Alive() && u.prior.PID == os.Getpid() {
		u.app = u.prior.App
	}
	if u.app == nil {
		u.app = u.discoverLegacyShell()
	}
	for _, e := range upctl.AppEnv(u.app) {
		k, _, _ := strings.Cut(e, "=")
		_ = os.Unsetenv(k)
	}
	u.supervisor = !otherSupervisor(u.prior)
	if fi, err := os.Stat(filepath.Join(logDir, "mads-data.log")); err == nil {
		u.dataLogSize = fi.Size()
	}

	defer survivePipes()()

	// Stop on a signal, or stdin's EOF. Later signals are swallowed: a
	// second Ctrl-C must not abandon the stop halfway.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		u.logf("got %v; stopping", <-sigs)
		cancel()
		for range sigs {
		}
	}()
	if opts.ExitOnStdinClose {
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			u.logf("stdin closed; stopping")
			cancel()
		}()
	}

	err = u.run(ctx)
	if err != nil && u.switchedFrom != "" && !u.ready {
		// The version we switched to didn't come up.
		u.shutdown()
		return u.rollBack(err)
	}
	u.shutdown()
	if u.supervisor {
		if st, _ := upctl.ReadState(home); st != nil && st.PID == os.Getpid() {
			_ = upctl.ClearState(home)
		}
	}
	return err
}

// discoverLegacyShell: an app shell from before the update bridge (rc.3 and
// earlier) starts `mads up` without saying what it is. Linux AppImage shells
// can still be found from outside (pkg/appdiscover); the Update Service then
// installs the new app file for them (AppInfo.Installer). nil when the
// parent isn't such a shell.
func (u *upRun) discoverLegacyShell() *upctl.AppInfo {
	if runtime.GOOS != "linux" {
		return nil
	}
	f, err := appdiscover.Parent()
	if err != nil {
		return nil
	}
	u.logf("found the AppImage app %s (%s) that started us; it can't update itself, so the Update Service will", f.Path, f.Version)
	return &upctl.AppInfo{
		Kind: upctl.AppAppImage, Version: f.Version, Path: f.Path,
		ShellAPI:  shellapi.Legacy,
		Installer: upctl.InstallerServices,
	}
}

// run starts or reuses the services and waits until told to stop (nil) or
// one of ours dies (error). It leaves stopping to shutdown.
func (u *upRun) run(ctx context.Context) error {
	if u.opts.Restart {
		if err := u.restart(); err != nil {
			return err
		}
	}
	if err := u.startServices(ctx); err != nil {
		if errors.Is(err, errStopped) {
			return nil
		}
		return err
	}

	// Last: ready means every service is in place, not just the Router.
	if _, ok := u.health(u.routerAddr); !ok {
		return fmt.Errorf("up: the Router on %s stopped answering", u.routerAddr)
	}
	// After a switch, the local Mesh Service must answer if it did before:
	// failing that, this version rolls back like any service that didn't
	// come up (decision 24).
	if u.switchedFrom != "" && u.meshBefore.Answering {
		if err := requireLocalMesh(ctx, http.DefaultClient, u.routerAddr, u.token, upMeshAnswerWait); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	u.ready = true
	// The state first: whoever sees the ready line may read it at once.
	u.writeReadyState()
	_, _ = fmt.Fprintf(u.stdout, "mads up: ready http://%s\n", u.routerAddr)
	if u.supervisor && u.sw != nil && (u.sw.Phase == upctl.PhaseDone || u.sw.Phase == upctl.PhaseRolledBack) && !u.noUpdateService {
		// Not waited for: the outcome is marked recorded once the Update
		// Service has put its milestone in the log (up_countdown.go).
		go u.recordOutcome(ctx, *u.sw)
	}
	if u.switchedFrom != "" && len(u.meshBefore.Peers) > 0 {
		// Not waited for: the window is on its way back up meanwhile.
		go func() {
			if w := helloPeers(ctx, http.DefaultClient, u.routerAddr, u.token, u.meshBefore.Peers, upPeerHelloWait); len(w) > 0 {
				u.warnings <- w
			}
		}()
	}
	return u.supervise(ctx)
}

// errStopped: a signal or stdin's EOF arrived while the services started.
var errStopped = errors.New("stopped while starting")

// startServices starts, or reuses, data, router and mesh, in that order,
// each waited for until healthy, and the Update Service alongside them.
func (u *upRun) startServices(ctx context.Context) error {
	// Check all of them before starting any, so a refusal leaves nothing behind.
	dataUp, err := u.checkHealthService("Data Service", u.dataAddr, "data")
	if err != nil {
		return err
	}
	routerUp, err := u.checkHealthService("Router", u.routerAddr, "router")
	if err != nil {
		return err
	}
	updateUp, err := u.checkHealthService("Update Service", u.updateAddr, "update")
	if err != nil {
		return err
	}
	meshUp, err := u.checkMesh()
	if err != nil {
		return err
	}

	bin := func(p string) string { return filepath.Join(u.installDir, "bin", p) }
	// The Update Service is not on the critical path: it asks Data and the
	// Router only when a request arrives. Start it first so its boot overlaps
	// Data's, and wait for it last (below).
	var upd *upService
	if !updateUp && !u.hasUpdateService() {
		u.logf("this install has no Update Service (bin/update; it was installed by an updater from before v0.1.0-rc.4): mads runs, but can't check for or install updates until a complete install replaces it")
		u.noUpdateService = true
	}
	if !updateUp && !u.noUpdateService {
		var err error
		if upd, err = u.startUpdate(); err != nil {
			// Not fatal (see supervise): the retry timer picks it up.
			u.logf("%v; will retry", err)
			u.updateFails++
		}
	}
	if !dataUp {
		s, err := u.start("data", bin("data"), "-addr", u.dataAddr)
		if err != nil {
			return err
		}
		if err := u.waitHealth(ctx, s, u.dataAddr); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errStopped
		}
		u.logf("started data service (%s)", u.dataAddr)
	}
	if !routerUp {
		s, err := u.start("router", bin("router"),
			"-addr", u.routerAddr, "-data-url", "http://"+u.dataAddr, "-update-addr", u.updateAddr,
			"-session-cmd", bin("session"), "-ui-dist", filepath.Join(u.installDir, "ui"))
		if err != nil {
			return err
		}
		if err := u.waitHealth(ctx, s, u.routerAddr); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errStopped
		}
		u.logf("started router (%s)", u.routerAddr)
	}
	if !meshUp {
		s, err := u.start("mesh", bin("mesh"),
			"-router-url", "http://"+u.routerAddr, "-data-url", "http://"+u.dataAddr)
		if err != nil {
			return err
		}
		if err := u.waitMesh(ctx, s); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errStopped
		}
		u.logf("started Mesh Service")
	}
	if upd != nil {
		// Ready waits for the Update Service too, but only as long as it
		// takes: it has been starting alongside the others. If it never
		// comes up, mads up goes on without it and keeps trying.
		if err := u.waitHealth(ctx, upd, u.updateAddr); err != nil {
			if ctx.Err() != nil {
				return errStopped
			}
			u.logf("the Update Service is not up (the Router answers 502 on /update/* until it is): %v", err)
		} else if ctx.Err() != nil {
			return errStopped
		} else {
			u.logf("started update service (%s)", u.updateAddr)
		}
	}
	return nil
}

// hasUpdateService: this install has the Update Service's binary.
func (u *upRun) hasUpdateService() bool {
	_, err := os.Stat(filepath.Join(u.installDir, "bin", "update"))
	return err == nil
}

// startUpdate starts the Update Service from this install.
func (u *upRun) startUpdate() (*upService, error) {
	return u.start("update", filepath.Join(u.installDir, "bin", "update"),
		"-addr", u.updateAddr, "-data-url", "http://"+u.dataAddr, "-router-url", "http://"+u.routerAddr)
}

// checkHealthService decides what to do about whatever answers on addr.
// It reports whether the service is already up (reuse it).
func (u *upRun) checkHealthService(name, addr, prog string) (bool, error) {
	body, answering := u.health(addr)
	r := upRunning{Answering: answering, Version: body["version"]}
	var pid int
	if answering {
		pid = listenerPID(addr)
		r.Exe = pidExe(pid)
	}
	want := u.info.Services[prog]
	if want == "" {
		want = u.info.Version
	}
	switch upReuseDecision(r, want, u.installDir, u.opts.ReuseAny) {
	case upReuse:
		u.logf("reusing the %s already running on %s (version %s)", name, addr, orUnknown(r.Version))
		return true, nil
	case upRefuse:
		what := fmt.Sprintf("a %s is already running on %s, but it is an older build that doesn't report its version", name, addr)
		if r.Version != "" {
			what = fmt.Sprintf("a %s of version %s is already running on %s", name, r.Version, addr)
			if r.Exe != "" {
				what += " from " + r.Exe
			}
		}
		dirtyNote := ""
		if buildinfo.IsDirty(want) {
			dirtyNote = ", and a dirty build only matches when it runs from that directory"
		}
		return false, fmt.Errorf("up: %s.\nThis install (%s) has %s %s%s.\nRun mads up --restart to stop it and start this install's services (stopping the Router also ends the sessions and pipeline runs it is running), or stop it yourself%s, or use --reuse-any to use it anyway",
			what, u.installDir, prog, orUnknown(want), dirtyNote, pidNote(pid))
	}
	return false, nil
}

func (u *upRun) checkMesh() (bool, error) {
	pid := meshPID(u.home)
	exe := pidExe(pid)
	switch upMeshReuseDecision(pid, exe, u.installDir, u.opts.ReuseAny) {
	case upReuse:
		u.logf("reusing the Mesh Service already running (pid %d)%s", pid, from(exe))
		return true, nil
	case upRefuse:
		return false, fmt.Errorf("up: a Mesh Service is already running (pid %d)%s.\nThis install is %s, so other devices would reach another version's code.\nRun mads up --restart to stop it and start this install's, or stop pid %d yourself, or use --reuse-any to use it anyway",
			pid, from(exe), u.installDir, pid)
	}
	return false, nil
}

func from(exe string) string {
	if exe == "" {
		return ""
	}
	return " from " + exe
}

func pidNote(pid int) string {
	if pid == 0 {
		return ""
	}
	return fmt.Sprintf(" (pid %d)", pid)
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// health asks addr's /health, with the install token so the version comes
// back. A 2xx answer counts as up, as app.sh's `curl -f` does.
func (u *upRun) health(addr string) (map[string]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		return nil, false
	}
	localauth.SetBearer(req, u.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return nil, false
	}
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return body, true
}

// start runs bin with args, appending to its log. It gets its own process
// group (as app.sh's `set -m`): a Ctrl-C at the terminal reaches mads up,
// never the services directly, so shutdown decides the stop order.
func (u *upRun) start(name, bin string, args ...string) (*upService, error) {
	logPath := filepath.Join(u.logDir, "mads-"+name+".log")
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("up: %w", err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.Env = append(childEnv(os.Environ()), "MADS_HOME="+u.home)
	// The services run from the user's home, not from wherever mads up was
	// started: the Router makes its own cwd the default directory for new
	// sessions, and the app may start mads up from "/" or from an AppImage's
	// per-launch mount, which is gone after the app quits.
	if h, err := os.UserHomeDir(); err == nil {
		cmd.Dir = h
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dieWithParent(cmd.SysProcAttr)
	if err := services.start(cmd); err != nil {
		_ = lf.Close()
		return nil, fmt.Errorf("up: start %s: %w", name, err)
	}
	s := &upService{name: name, cmd: cmd, pid: cmd.Process.Pid, done: make(chan struct{}), log: lf, at: time.Now()}
	u.started = append(u.started, s)
	died := u.died // not u.died: a failed switch starts a new set with a new channel
	go func() {
		_ = cmd.Wait()
		close(s.done)
		died <- s
	}()
	return s, nil
}

// waitHealth waits, bounded, for a service just started. A child that dies
// at once (its port taken by something else) must not be mistaken for the
// impostor that answers in its place, so liveness is checked first; its own
// log says why.
func (u *upRun) waitHealth(ctx context.Context, s *upService, addr string) error {
	deadline := time.Now().Add(upStartupWait)
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			return u.startFailed(s, "exited during startup")
		case <-ctx.Done():
			return nil
		default:
		}
		if _, ok := u.health(addr); ok {
			return nil
		}
		sleepCtx(ctx, 200*time.Millisecond)
	}
	return u.startFailed(s, fmt.Sprintf("did not answer %s within %s", addr, upStartupWait))
}

// waitMesh: the Mesh Service has no port, so it is up once it holds
// $MADS_HOME/run/mesh.lock.
func (u *upRun) waitMesh(ctx context.Context, s *upService) error {
	deadline := time.Now().Add(upMeshWait)
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			return u.startFailed(s, "exited during startup")
		case <-ctx.Done():
			return nil
		default:
		}
		if meshPID(u.home) == s.pid {
			return nil
		}
		sleepCtx(ctx, 200*time.Millisecond)
	}
	return u.startFailed(s, "did not take the mesh lock within "+upMeshWait.String())
}

func (u *upRun) startFailed(s *upService, why string) error {
	return fmt.Errorf("up: the %s %s; last lines of %s:\n%s", s.name, why, s.log.Name(), tailFile(s.log.Name(), 10))
}

func tailFile(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// stop ends a service this run started: SIGTERM, then SIGKILL after
// upStopWait, said out loud. It waits for the process to exit, not just
// for its port to free: a Router closes its listener first and stops its
// children after.
func (u *upRun) stop(s *upService, display string) {
	select {
	case <-s.done:
		return
	default:
	}
	u.logf("stopping %s (pid %d)...", display, s.pid)
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(upStopWait):
		u.logf("the %s (pid %d) is still running %s after SIGTERM; killing it", display, s.pid, upStopWait)
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

// shutdown stops what this run started, in app.sh's order: the Mesh
// Service, the Router and every session and pipeline child, then the Data
// Service (children's own shutdown may still need it). Reused services are
// not in u.started.
func (u *upRun) shutdown() {
	// Late deaths during shutdown must not block the watcher goroutines.
	oldDied := u.died
	go func() {
		for range oldDied {
		}
	}()
	byName := map[string]*upService{}
	for _, s := range u.started {
		byName[s.name] = s
	}
	if s := byName["mesh"]; s != nil {
		u.stop(s, "Mesh Service")
	}
	if s := byName["router"]; s != nil {
		u.stop(s, "Router")
		// A --restart elsewhere may have replaced our Router with a new
		// one; its children aren't ours to stop.
		if other := listenerPID(u.routerAddr); other != 0 && other != s.pid {
			u.logf("another Router (pid %d) runs on %s now; leaving its sessions alone", other, u.routerAddr)
		} else {
			u.sweepChildren()
		}
	}
	if s := byName["update"]; s != nil {
		u.stop(s, "Update Service")
	}
	if s := byName["data"]; s != nil {
		u.stop(s, "Data Service")
	}
	for _, s := range u.started {
		_ = s.log.Close()
	}
	// Start afresh if the services are started again (a switch that fell
	// through); the watcher above keeps draining the old channel.
	u.started = nil
	u.died = make(chan *upService, 4)
}

// sweepChildren stops every session and pipeline child still running after
// the Router: whatever it didn't stop, and any a Router that died left
// behind. Found the way `mads ps` finds them (their sockets under
// $MADS_HOME/run). Each child leads its own process group (the Router spawns
// them so), and the group is what's signaled, so their agent CLIs and MCP
// servers go too.
func (u *upRun) sweepChildren() {
	rows, err := psCollect(context.Background(), "http://"+u.routerAddr, io.Discard)
	if err != nil {
		u.logf("could not list session/pipeline children: %v", err)
		return
	}
	var pids []int
	for _, r := range rows {
		if pid, err := strconv.Atoi(r.PID); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	if len(pids) == 0 {
		return
	}
	u.logf("%d session/pipeline child(ren) still running after the Router stopped: %v", len(pids), pids)
	signalChildren(pids, syscall.SIGTERM)
	if !waitGone(pids, upChildrenWait) {
		u.logf("killing the children still running %s after SIGTERM", upChildrenWait)
		signalChildren(pids, syscall.SIGKILL)
	}
}

func signalChildren(pids []int, sig syscall.Signal) {
	for _, pid := range pids {
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid == pid {
			_ = syscall.Kill(-pid, sig)
		} else {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// waitGone waits for every pid to exit; false if some outlived d.
func waitGone(pids []int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		alive := false
		for _, pid := range pids {
			if pidAlive(pid) {
				alive = true
			}
		}
		if !alive {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// listenerPID is the pid listening on addr's port, 0 if none or unknown
// (lsof may be absent): best effort.
func listenerPID(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	out, err := exec.Command("lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-t").Output()
	if err != nil {
		return 0
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	pid, _ := strconv.Atoi(first)
	return pid
}

// pidExe is pid's executable path, "" if unknown: /proc on Linux, else the
// full path `ps` reports (macOS).
func pidExe(pid int) string {
	if pid <= 0 {
		return ""
	}
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		out, perr := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
		if perr != nil {
			return ""
		}
		exe = strings.TrimSpace(string(out))
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	if !filepath.IsAbs(exe) {
		return ""
	}
	return exe
}

// meshPID is the running Mesh Service's pid, 0 if none: the lock file's
// pid, if that process is alive and is a mesh binary (a stale file's pid
// may be reused). The Mesh Service has no local port to find it by.
func meshPID(home string) int {
	b, err := os.ReadFile(filepath.Join(home, "run", "mesh.lock"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || !pidAlive(pid) {
		return 0
	}
	if exe := pidExe(pid); filepath.Base(exe) != "mesh" {
		return 0
	}
	return pid
}

// restart is --restart: stop whatever is running on these ports and the
// mesh lock (any checkout, any build), the Mesh Service first, then the
// Router, then every child, then the Data Service, so none runs against a
// missing service.
func (u *upRun) restart() error {
	if pid := meshPID(u.home); pid != 0 {
		exe := pidExe(pid)
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			return fmt.Errorf("up: could not signal the Mesh Service (pid %d): %w; stop it yourself and run mads up again", pid, err)
		}
		if !waitGone([]int{pid}, upMeshWait) {
			return fmt.Errorf("up: the Mesh Service (pid %d) is still running %s after SIGTERM; stop it yourself and run mads up again", pid, upMeshWait)
		}
		u.logf("stopped Mesh Service pid %d%s", pid, from(exe))
	}
	if err := u.stopListener("Router", u.routerAddr); err != nil {
		return err
	}
	u.sweepChildren()
	if err := u.stopListener("Update Service", u.updateAddr); err != nil {
		return err
	}
	return u.stopListener("Data Service", u.dataAddr)
}

// stopListener stops whatever LISTENS on addr's port — by port, never by
// process name — and waits for that process to exit.
func (u *upRun) stopListener(name, addr string) error {
	pid := listenerPID(addr)
	if pid == 0 {
		if _, ok := u.health(addr); ok {
			return fmt.Errorf("up: --restart can't find the pid of the %s answering on %s (no lsof, or another user's process); stop it yourself and run mads up again", name, addr)
		}
		return nil
	}
	exe := pidExe(pid)
	_ = syscall.Kill(pid, syscall.SIGTERM)
	u.logf("stopping %s (pid %d)...", name, pid)
	if !waitGone([]int{pid}, upStopWait) {
		u.logf("the %s (pid %d) is still running %s after SIGTERM; killing it", name, pid, upStopWait)
		_ = syscall.Kill(pid, syscall.SIGKILL)
		waitGone([]int{pid}, 5*time.Second)
	}
	u.logf("stopped %s pid %d%s", name, pid, from(exe))
	return nil
}

// childEnv is env without the shell's identity (upctl.IsAppEnv): the services
// pass their environment on to every agent CLI, which has no use for it.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !upctl.IsAppEnv(e) {
			out = append(out, e)
		}
	}
	return out
}
