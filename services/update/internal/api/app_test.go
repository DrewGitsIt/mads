package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// appEnv is an updateEnv whose `mads up` reports a shell, and whose "is the
// package installed" answer the test sets.
type appEnv struct {
	*updateEnv
	installed atomic.Bool
}

func newAppEnv(t *testing.T, current string, rel *updatetest.Release, app *upctl.AppInfo) *appEnv {
	t.Helper()
	return newAppEnvAt(t, current, rel, app, t.TempDir())
}

func newAppEnvAt(t *testing.T, current string, rel *updatetest.Release, app *upctl.AppInfo, home string) *appEnv {
	t.Helper()
	if app != nil {
		// This test process is the "live mads up".
		if err := upctl.WriteState(home, upctl.State{PID: os.Getpid(), Version: current, App: app}); err != nil {
			t.Fatal(err)
		}
	}
	e := &appEnv{}
	base := datatest.Start(t)
	e.updateEnv = &updateEnv{home: home, base: base}
	e.busy.Store(upctl.Busy{})
	e.setAutoDownload(t, ptr(false))
	srv := api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: current,
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
		Update: api.UpdateOptions{
			ManifestURL: rel.ManifestURL, Keys: rel.Keys, HTTP: rel.Client,
			AppInstalled: func(upctl.AppInfo, update.StagedApp) bool { return e.installed.Load() },
		},
	})
	ts := httptest.NewServer(srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(ts.Close)
	e.url = ts.URL
	return e
}

type appJSON struct {
	Kind          string `json:"kind"`
	Installer     string `json:"installer"`
	StagedVersion string `json:"staged_version"`
	StagedPath    string `json:"staged_path"`
	Action        string `json:"action"`
	Failed        bool   `json:"failed"`
	NeedsNewerApp bool   `json:"needs_newer_app"`
	ShellAPI      int    `json:"shell_api"`
	Required      int    `json:"shell_api_required"`
	Detail        string `json:"detail"`
	TargetVersion string `json:"target_version"`
}

func (e *appEnv) app(t *testing.T) *appJSON {
	t.Helper()
	resp, err := http.Get(e.url + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return decodeJSON[struct {
		App *appJSON `json:"app"`
	}](t, resp).App
}

func (e *appEnv) apply(t *testing.T) (int, string) {
	t.Helper()
	resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"})
	defer func() { _ = resp.Body.Close() }()
	var b struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&b)
	return resp.StatusCode, b.Error
}

func TestAppStagedWithServices(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{AppKinds: []string{upctl.AppAppImage, upctl.AppDeb}})
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: "/x/mads.AppImage"})
	if c := e.check(t); !c.UpdateAvailable || !c.AppUpdateAvailable {
		t.Fatalf("check = %+v", c)
	}
	if a := e.app(t); a == nil || a.Action != "download" || a.TargetVersion != "v1.1.0" {
		t.Fatalf("before staging: %+v", a)
	}
	if st := e.stage(t); st.Stage.Phase != "staged" {
		t.Fatalf("stage = %+v", st.Stage)
	}
	a := e.app(t)
	want := rel.Apps[upctl.AppAppImage]
	if a == nil || a.Action != "install" || a.StagedVersion != "v1.1.0" || a.Failed {
		t.Fatalf("after staging: %+v", a)
	}
	// The package that matches the shell's kind, and only that one, is on disk, hash-verified.
	wantPath := filepath.Join(e.home, "staged", "app", "v1.1.0", want.Name)
	if a.StagedPath != wantPath {
		t.Errorf("staged_path = %q, want %q", a.StagedPath, wantPath)
	}
	b, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != want.SHA256 {
		t.Errorf("staged bytes do not match the manifest hash")
	}
	if ents, _ := os.ReadDir(filepath.Join(e.home, "staged", "app", "v1.1.0")); len(ents) != 2 {
		t.Errorf("staged dir has %d entries, want the package and its sidecar", len(ents))
	}
	// Once the shell has put it on disk, the running app is the old one.
	e.installed.Store(true)
	if a := e.app(t); a.Action != "relaunch" {
		t.Errorf("installed: %+v, want relaunch", a)
	}
}

func TestAppDebKindStagesTheDeb(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{AppKinds: []string{upctl.AppAppImage, upctl.AppDeb}})
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppDeb, Version: "1.0.0", ShellAPI: 1})
	e.check(t)
	e.stage(t)
	a := e.app(t)
	if a == nil || a.Action != "install" || !strings.HasSuffix(a.StagedPath, ".deb") {
		t.Fatalf("app = %+v", a)
	}
}

func TestAppHeadlessAndUnknownShellStageNothing(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	for name, app := range map[string]*upctl.AppInfo{"none": {Kind: upctl.AppNone}, "no up.json app": nil} {
		e := newAppEnv(t, "v1.0.0", rel, app)
		e.check(t)
		e.stage(t)
		if a := e.app(t); a != nil {
			t.Errorf("%s: app = %+v, want null", name, a)
		}
		if _, err := os.Stat(filepath.Join(e.home, "staged", "app")); err == nil {
			t.Errorf("%s: an app package was staged", name)
		}
	}
}

func TestAppDownloadFailureLeavesServicesStaged(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true, CorruptApp: true})
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1})
	e.check(t)
	if st := e.stage(t); st.Stage.Phase != "staged" {
		t.Fatalf("stage = %+v, want the services staged", st.Stage)
	}
	a := e.app(t)
	if a == nil || !a.Failed || a.Action != "" || !strings.Contains(a.Detail, "sha256") {
		t.Fatalf("app = %+v, want a sha256 failure", a)
	}
	if ents, _ := os.ReadDir(filepath.Join(e.home, "staged", "app")); len(ents) != 0 {
		t.Errorf("a failed download left %d entries", len(ents))
	}
}

func TestAppNoPackageForThisKind(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true}) // an AppImage only
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppMac, Version: "1.0.0", ShellAPI: 1, Path: "/Applications/mads.app"})
	if c := e.check(t); !c.UpdateAvailable || c.AppUpdateAvailable {
		t.Fatalf("check = %+v, want services only", c)
	}
	e.stage(t)
	a := e.app(t)
	if a == nil || !a.Failed || a.Action != "" || !strings.Contains(a.Detail, "no app package") {
		t.Fatalf("app = %+v", a)
	}
}

func TestAppOnlyUpdateWhenServicesAreCurrent(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	// The services already run v1.1.0 (switched without the app); the app lags.
	e := newAppEnv(t, "v1.1.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1})
	c := e.check(t)
	if c.UpdateAvailable || !c.AppUpdateAvailable {
		t.Fatalf("check = %+v, want an app-only update", c)
	}
	resp := postJSON(t, e.url+"/update/stage", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("stage = %d, want 202 for the app alone", resp.StatusCode)
	}
	var a *appJSON
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if a = e.app(t); a != nil && a.Action == "install" {
			break
		}
	}
	if a == nil || a.Action != "install" {
		t.Fatalf("app = %+v", a)
	}
	// Caught up: the next check drops the package.
	if err := upctl.WriteState(e.home, upctl.State{PID: os.Getpid(), Version: "v1.1.0", App: &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.1.0", ShellAPI: 1}}); err != nil {
		t.Fatal(err)
	}
	if c := e.check(t); c.AppUpdateAvailable {
		t.Errorf("check after relaunch = %+v", c)
	}
	if ents, _ := os.ReadDir(filepath.Join(e.home, "staged", "app")); len(ents) != 0 {
		t.Errorf("staged app packages kept after the app caught up: %d", len(ents))
	}
}

func TestShellAPIGateRefusesApplyUntilAppInstalled(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true, ShellAPI: 2})
	e := newAppEnv(t, "v1.0.0", rel, &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1})
	e.check(t)
	e.stage(t)
	if a := e.app(t); a == nil || !a.NeedsNewerApp || a.Required != 2 || a.ShellAPI != 1 || a.Action != "install" {
		t.Fatalf("app = %+v", a)
	}
	code, msg := e.apply(t)
	if code != http.StatusConflict || !strings.Contains(msg, "newer mads app") {
		t.Fatalf("apply = %d %q, want 409 naming the app", code, msg)
	}
	if req, _ := upctl.ReadRequest(e.home); req != nil {
		t.Fatalf("a request was written: %+v", req)
	}
	e.installed.Store(true)
	if code, msg := e.apply(t); code != http.StatusOK {
		t.Fatalf("apply after the app was installed = %d %q", code, msg)
	}
	if a := e.app(t); a.NeedsNewerApp || a.Action != "relaunch" {
		t.Errorf("app = %+v", a)
	}
}

func TestShellAPIGateAllowsWhenNoShellOrEnough(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true, ShellAPI: 2})
	for name, app := range map[string]*upctl.AppInfo{
		"headless":     {Kind: upctl.AppNone},
		"no shell":     nil,
		"shell enough": {Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 2},
	} {
		e := newAppEnv(t, "v1.0.0", rel, app)
		e.check(t)
		e.stage(t)
		if code, msg := e.apply(t); code != http.StatusOK {
			t.Errorf("%s: apply = %d %q", name, code, msg)
		}
	}
}

func TestShellAPIGateUsesTheSignedManifestOnDisk(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true, ShellAPI: 2})
	app := &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1}
	e := newAppEnv(t, "v1.0.0", rel, app)
	e.check(t)
	e.stage(t)
	// A fresh Update Service (a restart) has no checked manifest in memory;
	// it must still know the release needs shell API 2.
	e2 := newAppEnvAt(t, "v1.0.0", rel, app, e.home)
	if code, _ := e2.apply(t); code != http.StatusConflict {
		t.Fatalf("apply after restart = %d, want 409", code)
	}
	// A manifest whose signature no longer verifies is not believed.
	if err := os.WriteFile(filepath.Join(e.home, "versions", "v1.1.0", "RELEASE-MANIFEST.json"), []byte(`{"version":"v1.1.0","shell_api":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e3 := newAppEnvAt(t, "v1.0.0", rel, app, e.home)
	if code, _ := e3.apply(t); code != http.StatusOK {
		t.Fatalf("apply with a tampered provenance = %d, want the gate to know nothing", code)
	}
}
