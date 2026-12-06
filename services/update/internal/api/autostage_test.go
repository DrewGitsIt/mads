package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// The automatic download (decision 27, autostage.go). These tests run the
// watcher too, since that is what notices a `mads up` that appears after the
// first check.

type stageEnv struct {
	*appEnv
	srv *api.Server
}

func newStageEnv(t *testing.T, current string, rel *updatetest.Release, app *upctl.AppInfo, supervised bool) *stageEnv {
	t.Helper()
	home := t.TempDir()
	base := datatest.Start(t)
	e := &stageEnv{appEnv: &appEnv{updateEnv: &updateEnv{home: home, base: base}}}
	e.busy.Store(upctl.Busy{})
	if supervised {
		e.supervise(t, current, app)
	}
	e.srv = api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: current,
		Busy:   func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
		Update: api.UpdateOptions{ManifestURL: rel.ManifestURL, Keys: rel.Keys, HTTP: rel.Client, WatchEvery: 20 * time.Millisecond},
	})
	ctx, cancel := context.WithCancel(context.Background())
	go e.srv.Watch(ctx)
	ts := httptest.NewServer(e.srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(func() { cancel(); ts.Close() })
	e.url = ts.URL
	return e
}

// supervise makes this test process the "live mads up" of the home.
func (e *stageEnv) supervise(t *testing.T, version string, app *upctl.AppInfo) {
	t.Helper()
	if err := upctl.WriteState(e.home, upctl.State{PID: os.Getpid(), Version: version, App: app}); err != nil {
		t.Fatal(err)
	}
}

// waitStaged waits for the services (and, when wantApp, the app package) to be on disk.
func (e *stageEnv) waitStaged(t *testing.T, wantApp bool) statusJSON {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := e.status(t)
		a := e.app(t)
		if st.Stage.Phase == "staged" && (!wantApp || (a != nil && a.StagedVersion != "")) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("not staged: stage %+v app %+v", st.Stage, a)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stays asserts that nothing is staged and no download starts, over a short while.
func (e *stageEnv) staysUnstaged(t *testing.T) {
	t.Helper()
	for range 10 {
		if st := e.status(t); st.Stage.Phase != "idle" {
			t.Fatalf("stage = %+v, want nothing downloaded", st.Stage)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(e.home, "staged", "app")); err == nil {
		t.Error("an app package was staged")
	}
}

var imageShell = &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1}

// A check that finds a release stages the services and this shell's package
// with no click; absent update_auto_download means on. update.staged is
// written, update.requested is not (nobody has asked yet).
func TestAutoDownloadStagesServicesAndAppAfterACheck(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	e := newStageEnv(t, "v1.0.0", rel, imageShell, true)
	if c := e.check(t); !c.UpdateAvailable {
		t.Fatalf("check = %+v", c)
	}
	e.waitStaged(t, true)
	if a := e.app(t); a.Action != "install" {
		t.Errorf("app = %+v, want the package ready to install", a)
	}
	wantTypes(t, e.base, "update.staged")

	// Another check, and a click on the button that used to download: nothing
	// is fetched twice.
	sidecar := filepath.Join(e.home, "staged", "app", "v1.1.0", "app.json")
	before, err := os.Stat(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	e.check(t)
	e.srv.AutoStageTick(context.Background())
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("stage of what is staged = %d, want 200", resp.StatusCode)
	}
	time.Sleep(100 * time.Millisecond)
	if after, err := os.Stat(sidecar); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the staged app package was written again: %v %v", after, err)
	}
	wantTypes(t, e.base, "update.staged")
}

// Off means a check records the release and downloads nothing; turning it on
// again acts on the next look, without waiting for the next check.
func TestAutoDownloadOffStagesNothing(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	e := newStageEnv(t, "v1.0.0", rel, imageShell, true)
	e.setAutoDownload(t, ptr(false))
	if c := e.check(t); !c.UpdateAvailable {
		t.Fatalf("check = %+v", c)
	}
	e.staysUnstaged(t)
	if _, err := os.Stat(filepath.Join(e.home, "versions", "v1.1.0")); err == nil {
		t.Error("the services were staged with the switch off")
	}

	e.setAutoDownload(t, ptr(true))
	e.srv.AutoStageTick(context.Background())
	e.waitStaged(t, true)
}

// A dev build learns the newest release but never takes it (decision 7).
func TestAutoDownloadDevBuildNeverStages(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	e := newStageEnv(t, "v1.0.0-dirty", rel, imageShell, true)
	if c := e.check(t); !c.DevBuild || c.UpdateAvailable {
		t.Fatalf("check = %+v", c)
	}
	e.srv.AutoStageTick(context.Background())
	e.staysUnstaged(t)
}

// Without a live `mads up` nothing can carry out a switch, so nothing is
// downloaded for it (the same device a remote request refuses as
// not_supervised). The first check at start can come before `mads up` has
// written its state, so the watcher looks again, and stages once it appears,
// the shell's package included.
func TestAutoDownloadWaitsForTheSupervisor(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	e := newStageEnv(t, "v1.0.0", rel, imageShell, false)
	if c := e.check(t); !c.UpdateAvailable {
		t.Fatalf("check = %+v", c)
	}
	e.staysUnstaged(t)

	e.supervise(t, "v1.0.0", imageShell)
	e.waitStaged(t, true)
}

// The services may already be staged when the shell shows up (a plain `mads
// up` first, the app opened after): the package for it is fetched then.
func TestAutoDownloadStagesTheAppWhenTheShellAppearsLater(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true})
	e := newStageEnv(t, "v1.0.0", rel, nil, true) // headless `mads up`
	e.check(t)
	e.waitStaged(t, false)
	if _, err := os.Stat(filepath.Join(e.home, "staged", "app")); err == nil {
		t.Fatal("an app package was staged with no shell")
	}
	e.supervise(t, "v1.0.0", imageShell)
	e.waitStaged(t, true)
}

// A failed download is not retried until the next check: the status says it
// failed, and the click (or the next check) tries again.
func TestAutoDownloadDoesNotRetryAFailure(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{WithApp: true, CorruptApp: true})
	e := newStageEnv(t, "v1.0.0", rel, imageShell, true)
	e.check(t)
	e.waitStaged(t, false)
	deadline := time.Now().Add(10 * time.Second)
	for a := e.app(t); a == nil || !a.Failed; a = e.app(t) {
		if time.Now().After(deadline) {
			t.Fatalf("app = %+v, want a failure", a)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Several watcher ticks later the failure is still the status, and nothing
	// is downloading again.
	time.Sleep(200 * time.Millisecond)
	if st := e.status(t); st.Stage.Phase != "staged" {
		t.Errorf("stage = %+v, want left alone", st.Stage)
	}
}
