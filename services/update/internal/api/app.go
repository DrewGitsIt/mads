package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

// The app layer of an update (docs/RELEASES-DESIGN.md decisions 20-22): the
// Electron shell that started `mads up` says what it is (up.json's App); the
// Update Service stages the package that matches it next to the services,
// says in /update/status what the shell should do with it, and refuses a
// services switch that needs a newer shell than the one running. The shell
// installs the package (ui/electron/appUpdate.ts); nothing here does.

// What the shell should do about the app, in appStatus.Action.
const (
	appActionNone     = ""         // nothing: up to date, or not something this device can do
	appActionDownload = "download" // a package exists but isn't downloaded yet
	appActionInstall  = "install"  // downloaded; the shell installs it
	appActionRelaunch = "relaunch" // installed on disk; the running app is the old one
)

// appStatus is /update/status's `app`: null with no shell (a headless or dev
// run, or one whose shell predates this field).
type appStatus struct {
	Kind string `json:"kind"`
	// Installer is "services" for a shell from before the update bridge: the
	// Update Service installs its package (POST /update/app/install), the
	// shell can't. Empty: the shell installs itself.
	Installer      string `json:"installer,omitempty"`
	CurrentVersion string `json:"current_version,omitempty"`
	// ShellAPI is the running shell's; ShellAPIRequired is the release's
	// (manifest shell_api). NeedsNewerApp is the first falling short of the second.
	ShellAPI         int    `json:"shell_api,omitempty"`
	ShellAPIRequired int    `json:"shell_api_required,omitempty"`
	NeedsNewerApp    bool   `json:"needs_newer_app,omitempty"`
	TargetVersion    string `json:"target_version,omitempty"`
	StagedVersion    string `json:"staged_version,omitempty"`
	StagedPath       string `json:"staged_path,omitempty"`
	Action           string `json:"action"`
	// Failed: the app can't be updated from here (the download failed, or the
	// release has no package for this app); Detail says why and ReleaseURL is
	// where to get it by hand.
	Failed     bool   `json:"failed,omitempty"`
	Detail     string `json:"detail,omitempty"`
	ReleaseURL string `json:"release_url,omitempty"`
}

// appInput is what decideApp needs; everything is already looked up.
type appInput struct {
	Info             *upctl.AppInfo
	Target           string // the release the app should be at; "" when there is none
	HasPackage       bool   // the manifest lists a package for this kind (known when Target came from a check)
	Staged           *update.StagedApp
	Installed        bool // Staged is what is installed on disk
	Downloading      bool
	StageErr         string
	ShellAPIRequired int
}

// decideApp is the whole policy, as a pure function. nil: no shell to update.
func decideApp(in appInput) *appStatus {
	if !in.Info.HasApp() {
		return nil
	}
	st := &appStatus{
		Kind: in.Info.Kind, Installer: in.Info.Installer, CurrentVersion: in.Info.Version, ShellAPI: in.Info.ShellAPI,
		ShellAPIRequired: in.ShellAPIRequired, TargetVersion: in.Target,
	}
	st.NeedsNewerApp = in.ShellAPIRequired > 0 && in.Info.ShellAPI > 0 && in.ShellAPIRequired > in.Info.ShellAPI
	if in.Target == "" || !update.AppLags(in.Info.Version, in.Target) {
		st.TargetVersion = ""
		st.NeedsNewerApp = false
		return st // up to date
	}
	st.ReleaseURL = releasePageURL + in.Target
	switch {
	case in.Staged != nil:
		st.StagedVersion, st.StagedPath = in.Staged.Version, in.Staged.Path()
		st.Action = appActionInstall
		if in.Installed {
			st.Action = appActionRelaunch
			st.NeedsNewerApp = false // the newer app is on disk
		}
	case in.Downloading:
		// The stage phase says so; the app has nothing to add yet.
	case in.StageErr != "":
		st.Failed, st.Detail = true, in.StageErr
	case !in.HasPackage:
		st.Failed = true
		st.Detail = fmt.Sprintf("This release has no app package for %s on %s/%s.", in.Info.Kind, runtime.GOOS, runtime.GOARCH)
	default:
		st.Action = appActionDownload
	}
	return st
}

// shellGate is decision 22's refusal: a release that needs a newer shell
// than the running one can't be switched to until the app package is
// installed on disk. No shell, or one that didn't say its API, never blocks:
// there is nothing to compare.
func shellGate(info *upctl.AppInfo, required int, appInstalled bool) (ok bool, detail string) {
	if !info.HasApp() || info.ShellAPI <= 0 || required <= info.ShellAPI || appInstalled {
		return true, ""
	}
	return false, fmt.Sprintf("this release needs a newer mads app (shell API %d; the running app is %d); install the app update first", required, info.ShellAPI)
}

// ---- reading the world ----

// appInfo is what the running `mads up` says its shell is; nil when there is
// no live `mads up` or it was started without a shell's word.
func (s *Server) appInfo() *upctl.AppInfo {
	if s.home == "" {
		return nil
	}
	us, err := upctl.ReadState(s.home)
	if err != nil || !us.Alive() {
		return nil
	}
	return us.App
}

// appState is the app part of a status, from the world as it is now.
func (s *Server) appState() *appStatus {
	info := s.appInfo()
	if !info.HasApp() {
		return nil
	}
	in := appInput{Info: info}
	in.Target = s.appTarget(info)
	if in.Target == "" {
		return decideApp(in)
	}
	u := s.upd
	u.mu.Lock()
	in.Downloading = u.stage.Phase == stageDownloading && u.stage.Part == partApp
	if u.appErr != nil && u.appErr.version == in.Target {
		in.StageErr = u.appErr.msg
	}
	m := u.manifest
	u.mu.Unlock()
	if m != nil && m.Version == in.Target {
		_, err := update.PickApp(m, runtime.GOOS, runtime.GOARCH, info.Kind)
		in.HasPackage = err == nil
	} else {
		in.HasPackage = true // not checked in this run; a staged package or a check says
	}
	for _, sa := range update.ListStagedApps(s.home) {
		if sa.Version == in.Target && sa.Kind == info.Kind {
			sa := sa
			in.Staged = &sa
			in.Installed = s.appInstalled(*info, sa)
			break
		}
	}
	in.ShellAPIRequired = s.requiredShellAPI(in.Target)
	return decideApp(in)
}

// appTarget is the release the app should be at: the checked one if the
// app lags it, else a staged services release or app package the app lags.
func (s *Server) appTarget(info *upctl.AppInfo) string {
	u := s.upd
	u.mu.Lock()
	c := u.check
	u.mu.Unlock()
	if c != nil && c.AppUpdateAvailable && c.LatestVersion != "" && update.AppLags(info.Version, c.LatestVersion) {
		return c.LatestVersion
	}
	best := ""
	consider := func(v string) {
		if !update.AppLags(info.Version, v) {
			return
		}
		if best == "" {
			best = v
		} else if cmp, err := update.CompareVersions(v, best); err == nil && cmp > 0 {
			best = v
		}
	}
	consider(s.stagedVersion())
	for _, sa := range update.ListStagedApps(s.home) {
		consider(sa.Version)
	}
	return best
}

// requiredShellAPI is the shell_api of release version: from its signed
// manifest kept beside the installed services (verified again), else from
// this run's checked manifest. 0: not known, which never blocks.
func (s *Server) requiredShellAPI(version string) int {
	if st := s.store(); st != nil && version != "" {
		if keys, err := s.trustedKeys(); err == nil {
			if m, err := update.ReadProvenance(st.Dir(version), keys); err == nil && m.Version == version {
				return m.ShellAPI
			}
		}
	}
	u := s.upd
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.manifest != nil && u.manifest.Version == version {
		return u.manifest.ShellAPI
	}
	return 0
}

// switchGate asks shellGate about switching to the installed release name.
func (s *Server) switchGate(name string) (ok bool, detail string) {
	info := s.appInfo()
	if !info.HasApp() {
		return true, ""
	}
	required := s.requiredShellAPI(name)
	installed := false
	if required > info.ShellAPI {
		for _, sa := range update.ListStagedApps(s.home) {
			if sa.Version == name && sa.Kind == info.Kind && s.appInstalled(*info, sa) {
				installed = true
			}
		}
	}
	return shellGate(info, required, installed)
}

// pruneApps drops staged packages the running app has caught up with.
func (s *Server) pruneApps(info *upctl.AppInfo) {
	if s.home == "" || !info.HasApp() {
		return
	}
	for _, sa := range update.ListStagedApps(s.home) {
		if !update.AppLags(info.Version, sa.Version) {
			_ = os.RemoveAll(sa.Dir)
		}
	}
}

// ---- staging ----

// stageApp downloads the app package that matches the shell, recording a
// failure for the status. A release without one is not a failure here:
// the status says so.
func (s *Server) stageApp(ctx context.Context, m *update.Manifest, art update.Artifact, kind string) {
	u := s.upd
	u.mu.Lock()
	u.stage = updateStage{Phase: stageDownloading, Part: partApp, Version: m.Version, Total: art.Size}
	u.appErr = nil
	u.mu.Unlock()
	_, err := update.StageApp(ctx, s.opts.HTTP, m, art, kind, s.home, func(done, total int64) {
		u.mu.Lock()
		u.stage.Done, u.stage.Total = done, total
		u.mu.Unlock()
	})
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stage = updateStage{Phase: stageIdle}
	if err != nil {
		log.Printf("update: stage app %s: %v", m.Version, err)
		u.appErr = &appFailure{version: m.Version, msg: err.Error()}
	}
}

// appToStage is the package the stage request should fetch, if any: the
// shell has a kind, the release has a package for it, the app lags the
// release, and it isn't staged already.
func (s *Server) appToStage(m *update.Manifest) (update.Artifact, string, bool) {
	info := s.appInfo()
	if !info.HasApp() || !update.AppLags(info.Version, m.Version) {
		return update.Artifact{}, "", false
	}
	art, err := update.PickApp(m, runtime.GOOS, runtime.GOARCH, info.Kind)
	if err != nil {
		return update.Artifact{}, "", false
	}
	for _, sa := range update.ListStagedApps(s.home) {
		if sa.Version == m.Version && sa.SHA256 == strings.ToLower(art.SHA256) && sa.Kind == info.Kind {
			return update.Artifact{}, "", false
		}
	}
	return art, info.Kind, true
}

// ---- is it installed? ----

// AppProbe says whether the staged package is what is installed on disk:
// the file at the app's path for an AppImage (by its sha256, so no
// executing of anything), dpkg's version for a deb, the bundle's
// CFBundleShortVersionString on macOS. The running app is the old one until
// it relaunches, so this is the shell's install having happened.
type AppProbe func(info upctl.AppInfo, sa update.StagedApp) bool

func (s *Server) appInstalled(info upctl.AppInfo, sa update.StagedApp) bool {
	if s.opts.AppInstalled != nil {
		return s.opts.AppInstalled(info, sa)
	}
	return defaultAppInstalled(&s.hashes, info, sa)
}

type fileHashes struct {
	mu   sync.Mutex
	path string
	size int64
	mod  time.Time
	sum  string
}

func defaultAppInstalled(h *fileHashes, info upctl.AppInfo, sa update.StagedApp) bool {
	switch info.Kind {
	case upctl.AppAppImage:
		sum, err := h.sha256(info.Path)
		return err == nil && sum == strings.ToLower(sa.SHA256)
	case upctl.AppDeb:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Version}", "mads").Output()
		return err == nil && update.SameAppVersion(string(out), sa.Version)
	case upctl.AppMac:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "/usr/libexec/PlistBuddy", "-c", "Print :CFBundleShortVersionString",
			filepath.Join(info.Path, "Contents", "Info.plist")).Output()
		return err == nil && update.SameAppVersion(strings.TrimSpace(string(out)), sa.Version)
	}
	return false
}

// sha256 of the file at path, remembered by its size and mtime so a status
// poll doesn't read a 160 MB AppImage every two seconds.
func (h *fileHashes) sha256(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("no path")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.path == path && h.size == fi.Size() && h.mod.Equal(fi.ModTime()) {
		return h.sum, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	h.path, h.size, h.mod, h.sum = path, fi.Size(), fi.ModTime(), hex.EncodeToString(hash.Sum(nil))
	return h.sum, nil
}
