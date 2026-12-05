// Package upctl is the contract between the Router and `mads up` for
// switching to a staged release (docs/RELEASES-DESIGN.md, R4).
//
// The Router can't restart itself, so it never switches versions. It writes
// a Request; `mads up`, which supervises the services, picks the request up,
// waits until the device is idle (no agent mid-turn, no pipeline task
// running; decision 16) unless told "now", stops the services, switches
// `current`, and starts the new version, rolling back if it doesn't come up.
// `mads up` reports what it is doing in a State file, which the Router reads
// to tell the UI. Both files live in $MADS_HOME/run/ and are written
// atomically (temp file + rename), mode 0600.
package upctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Switch modes.
const (
	ModeWhenIdle = "when_idle" // wait until nothing is working
	ModeNow      = "now"       // the user clicked "Restart now"
)

// Switch phases, as `mads up` reports them in State.Switch.Phase.
const (
	PhaseWaitingIdle = "waiting_idle" // a request is pending; Busy says why
	PhaseCountdown   = "countdown"    // idle, with a shell attached: the window counts down to Deadline
	PhaseSwitching   = "switching"    // services stopped, starting the new version
	PhaseDone        = "done"         // running To; From is the previous version
	PhaseRolledBack  = "rolled_back"  // To didn't come up; running From again; Detail says why
	PhaseFailed      = "failed"       // couldn't switch (e.g. To isn't installed); still on From
)

// Request asks `mads up` to switch to an installed version. The Router
// writes it; `mads up` deletes it once it has acted on it.
type Request struct {
	Name        string    `json:"name"` // a directory under versions/
	Mode        string    `json:"mode"` // ModeWhenIdle or ModeNow
	RequestedAt time.Time `json:"requested_at"`
	// By is the paired device that asked for this update (docs/RELEASES-
	// DESIGN.md decision 25); nil when this device's own user did. Optional
	// so a request file written before remote updates reads the same.
	By *By `json:"by,omitempty"`
}

// By names the paired device an update was asked for by: its fingerprint,
// and the name this device knows it by.
type By struct {
	Device string `json:"device"`
	Name   string `json:"name,omitempty"`
}

// Busy is what keeps a when-idle switch waiting.
type Busy struct {
	Turns         int `json:"turns"`          // sessions with an agent mid-turn
	PipelineTasks int `json:"pipeline_tasks"` // pipeline tasks running
}

// Idle reports whether nothing is working.
func (b Busy) Idle() bool { return b.Turns == 0 && b.PipelineTasks == 0 }

// SwitchState is the latest switch `mads up` worked on.
type SwitchState struct {
	Phase  string `json:"phase"`
	To     string `json:"to"`
	From   string `json:"from,omitempty"`
	Mode   string `json:"mode,omitempty"`
	Busy   *Busy  `json:"busy,omitempty"` // while waiting_idle
	Detail string `json:"detail,omitempty"`
	// Warnings are things that didn't stop the switch but are worth saying,
	// e.g. a peer that did not answer a hello once the new services were up.
	Warnings []string  `json:"warnings,omitempty"`
	At       time.Time `json:"at"`
	// By and RequestedAt are the Request this switch acts on (nil and zero
	// for one this device's own user made before they existed). They ride
	// through the exec into the new version's state, so the Update Service
	// can say who asked and tell one switch from another (its milestone
	// events are written once per RequestedAt).
	By          *By       `json:"by,omitempty"`
	RequestedAt time.Time `json:"requested_at,omitzero"`
	// Deadline and CountdownSeconds are set in PhaseCountdown: the window
	// shows a countdown of CountdownSeconds and answers with WriteProceed (or
	// withdraws the request); `mads up` goes ahead at Deadline whether or not
	// anything answered, so a host nobody is looking at is not held up.
	Deadline         time.Time `json:"deadline,omitzero"`
	CountdownSeconds int       `json:"countdown_seconds,omitempty"`
	// Recorded is true in a carried PhaseDone or PhaseRolledBack once the
	// Update Service has put that outcome's milestone event in the log. A
	// shell that relaunches itself waits for it: quitting clears this file,
	// and the watcher that reads it would never see the outcome.
	Recorded bool `json:"recorded,omitempty"`
}

// State is written by the running `mads up` when its services are ready,
// and updated while it handles a Request.
type State struct {
	PID        int          `json:"pid"`
	Install    string       `json:"install"` // the resolved versions/<name> dir it runs from
	Version    string       `json:"version"`
	RouterAddr string       `json:"router_addr"`
	StartedAt  time.Time    `json:"started_at"`
	Switch     *SwitchState `json:"switch,omitempty"`
	// App is the Electron shell that started this `mads up`, as the shell
	// told it (AppFromEnv). Absent for a headless or dev run, and in an
	// up.json written before the app layer updated itself.
	App *AppInfo `json:"app,omitempty"`
}

// App kinds, as the shell names them.
const (
	AppAppImage = "appimage" // Linux AppImage; replaced in place by the shell
	AppDeb      = "deb"      // Linux .deb; installed with pkexec
	AppMac      = "mac"      // macOS .app bundle; swapped by the shell
	AppNone     = "none"     // no shell: headless, or a dev run
)

// The environment the shell starts `mads up` with.
const (
	EnvAppKind     = "MADS_APP_KIND"
	EnvAppVersion  = "MADS_APP_VERSION"
	EnvAppShellAPI = "MADS_SHELL_API"
	EnvAppPath     = "MADS_APP_PATH" // $APPIMAGE, or the .app bundle's path
	// EnvAppInstaller is set to InstallerServices for a shell `mads up` found
	// for itself (see AppInfo.Installer); a switch carries it across.
	EnvAppInstaller = "MADS_APP_INSTALLER"
)

// InstallerServices: the app has no update bridge (a shell from before it),
// so the Update Service installs the new app file for it.
const InstallerServices = "services"

// AppInfo says what app is running the services: the shell's own identity,
// not anything the services can learn for themselves.
type AppInfo struct {
	Kind     string `json:"kind"`
	Version  string `json:"version,omitempty"` // the app's own version, e.g. 0.1.0-rc.3
	ShellAPI int    `json:"shell_api,omitempty"`
	Path     string `json:"path,omitempty"`
	// Installer is "services" when the shell didn't introduce itself: `mads up`
	// found its AppImage from outside (pkg/appdiscover) and the Update Service,
	// not the shell, replaces the file. Empty: the shell installs itself.
	Installer string `json:"installer,omitempty"`
}

// HasApp reports whether there is a shell to update.
func (a *AppInfo) HasApp() bool {
	return a != nil && a.Kind != "" && a.Kind != AppNone
}

// AppFromEnv reads the shell's identity; nil when the shell said nothing
// (a plain `mads up`). An unknown kind is kept as given: the Update Service
// then has no package to match it with and says so.
func AppFromEnv(getenv func(string) string) *AppInfo {
	kind := getenv(EnvAppKind)
	if kind == "" {
		return nil
	}
	a := &AppInfo{Kind: kind, Version: getenv(EnvAppVersion), Path: getenv(EnvAppPath), Installer: getenv(EnvAppInstaller)}
	if n, err := strconv.Atoi(getenv(EnvAppShellAPI)); err == nil && n > 0 {
		a.ShellAPI = n
	}
	return a
}

// AppEnv is AppFromEnv's inverse: what to put in the environment of the
// `mads up` that replaces this one, so a switch keeps what the shell said.
func AppEnv(a *AppInfo) []string {
	if a == nil || a.Kind == "" {
		return nil
	}
	env := []string{EnvAppKind + "=" + a.Kind}
	if a.Version != "" {
		env = append(env, EnvAppVersion+"="+a.Version)
	}
	if a.ShellAPI > 0 {
		env = append(env, EnvAppShellAPI+"="+strconv.Itoa(a.ShellAPI))
	}
	if a.Path != "" {
		env = append(env, EnvAppPath+"="+a.Path)
	}
	if a.Installer != "" {
		env = append(env, EnvAppInstaller+"="+a.Installer)
	}
	return env
}

// IsAppEnv reports whether an environment entry ("K=V") is one of the
// shell's. The services and the agent CLIs they start must not inherit them.
func IsAppEnv(entry string) bool {
	for _, k := range []string{EnvAppKind, EnvAppVersion, EnvAppShellAPI, EnvAppPath, EnvAppInstaller} {
		if strings.HasPrefix(entry, k+"=") {
			return true
		}
	}
	return false
}

// Alive reports whether the process that wrote s is still running. A
// State left behind by a crash (or by `mads up` not running at all) means
// nothing will act on a Request.
func (s *State) Alive() bool {
	if s == nil || s.PID <= 0 {
		return false
	}
	err := syscall.Kill(s.PID, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

const (
	requestFile = "update-request.json"
	stateFile   = "up.json"
	proceedFile = "update-proceed.json"
)

// Proceed is the window's answer to a countdown: go ahead now. It names the
// request it answers, so a stale file can't release a later one. Cancelling
// is withdrawing the request (ClearRequest), as "Later" does.
type Proceed struct {
	RequestedAt time.Time `json:"requested_at"`
}

// WriteProceed answers the countdown of the request made at requestedAt.
func WriteProceed(home string, requestedAt time.Time) error {
	return writeJSON(home, proceedFile, Proceed{RequestedAt: requestedAt})
}

// ProceedFor reports whether the countdown of the request made at
// requestedAt has been answered.
func ProceedFor(home string, requestedAt time.Time) bool {
	var p Proceed
	ok, err := readJSON(home, proceedFile, &p)
	return ok && err == nil && p.RequestedAt.Equal(requestedAt)
}

// ClearProceed removes the answer; none is not an error.
func ClearProceed(home string) error {
	err := os.Remove(filepath.Join(runDir(home), proceedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func runDir(home string) string { return filepath.Join(home, "run") }

// RunDir is the directory the request, state and answer files live in.
func RunDir(home string) string { return runDir(home) }

// EnsureRunDir creates it (a file watch needs it to exist).
func EnsureRunDir(home string) error { return os.MkdirAll(runDir(home), 0o700) }

// RequestFileName is the request file's name inside RunDir, for a file watch.
const RequestFileName = requestFile

// WriteRequest replaces any pending request.
func WriteRequest(home string, r Request) error {
	if r.Name == "" || (r.Mode != ModeWhenIdle && r.Mode != ModeNow) {
		return fmt.Errorf("upctl: bad request %+v", r)
	}
	if r.RequestedAt.IsZero() {
		r.RequestedAt = time.Now().UTC()
	}
	return writeJSON(home, requestFile, r)
}

// ReadRequest returns the pending request, or nil if there is none.
func ReadRequest(home string) (*Request, error) {
	var r Request
	if ok, err := readJSON(home, requestFile, &r); !ok || err != nil {
		return nil, err
	}
	return &r, nil
}

// ClearRequest removes the pending request; no request is not an error.
func ClearRequest(home string) error {
	err := os.Remove(filepath.Join(runDir(home), requestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// WriteState records what `mads up` is doing.
func WriteState(home string, s State) error { return writeJSON(home, stateFile, s) }

// ReadState returns the last State written, or nil if there is none.
// Check Alive before trusting it.
func ReadState(home string) (*State, error) {
	var s State
	if ok, err := readJSON(home, stateFile, &s); !ok || err != nil {
		return nil, err
	}
	return &s, nil
}

// ClearState removes the state file (a clean `mads up` exit).
func ClearState(home string) error {
	err := os.Remove(filepath.Join(runDir(home), stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func writeJSON(home, name string, v any) error {
	dir := runDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op after the rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func readJSON(home, name string, v any) (bool, error) {
	b, err := os.ReadFile(filepath.Join(runDir(home), name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("upctl: %s: %w", name, err)
	}
	return true, nil
}
