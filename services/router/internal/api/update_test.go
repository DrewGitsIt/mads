package api_test

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// updateEnv is a Router that thinks it is version, with a temp mads home and
// the update flow pointed at a test manifest server.
type updateEnv struct {
	url  string
	home string
	base string // Data Service
	sup  *supervisor.Supervisor
}

func newUpdateEnv(t *testing.T, version, manifestURL string, keys []ed25519.PublicKey, client *http.Client) *updateEnv {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	opts.Version = version
	opts.Home = t.TempDir()
	opts.Update = api.UpdateOptions{ManifestURL: manifestURL, Keys: keys, HTTP: client}
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return &updateEnv{url: srv.URL, home: opts.Home, base: base, sup: sup}
}

func newReleaseEnv(t *testing.T, current string, rel *updatetest.Release) *updateEnv {
	t.Helper()
	return newUpdateEnv(t, current, rel.ManifestURL, rel.Keys, rel.Client)
}

type checkJSON struct {
	CurrentVersion     string `json:"current_version"`
	LatestVersion      string `json:"latest_version"`
	UpdateAvailable    bool   `json:"update_available"`
	Notes              string `json:"notes"`
	Detail             string `json:"detail"`
	DevBuild           bool   `json:"dev_build"`
	AppUpdateAvailable bool   `json:"app_update_available"`
	AppReleaseURL      string `json:"app_release_url"`
}

type statusJSON struct {
	CurrentVersion string     `json:"current_version"`
	ManifestURL    string     `json:"manifest_url"`
	Check          *checkJSON `json:"check"`
	Stage          struct {
		Phase   string `json:"phase"`
		Version string `json:"version"`
		Done    int64  `json:"done"`
		Total   int64  `json:"total"`
		Detail  string `json:"detail"`
	} `json:"stage"`
	Supervisor struct {
		Present bool               `json:"present"`
		Version string             `json:"version"`
		Switch  *upctl.SwitchState `json:"switch"`
	} `json:"supervisor"`
	PendingRequest *upctl.Request `json:"pending_request"`
	Busy           upctl.Busy     `json:"busy"`
}

func (e *updateEnv) status(t *testing.T) statusJSON {
	t.Helper()
	resp, err := http.Get(e.url + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	return decodeJSON[statusJSON](t, resp)
}

func (e *updateEnv) check(t *testing.T) checkJSON {
	t.Helper()
	resp := postJSON(t, e.url+"/update/check", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("check status = %d, want 200 (failures are data)", resp.StatusCode)
	}
	return decodeJSON[checkJSON](t, resp)
}

// stage runs a download to completion.
func (e *updateEnv) stage(t *testing.T) statusJSON {
	t.Helper()
	resp := postJSON(t, e.url+"/update/stage", nil)
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		t.Fatalf("stage status = %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(60 * time.Second)
	for {
		st := e.status(t)
		if st.Stage.Phase == "staged" || st.Stage.Phase == "failed" {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("stage still %q", st.Stage.Phase)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestUpdateCheckDevBuildIsNotAnError(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	for _, v := range []string{"test", "unstamped", "v1.0.0-dirty", ""} {
		e := newReleaseEnv(t, v, rel)
		c := e.check(t)
		if !c.DevBuild || c.UpdateAvailable || c.Detail == "" {
			t.Errorf("version %q: %+v, want a dev-build detail and no update", v, c)
		}
	}
}

func TestUpdateCheckAvailable(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{Notes: "big release", WithApp: true})
	e := newReleaseEnv(t, "v1.0.0", rel)
	c := e.check(t)
	if !c.UpdateAvailable || c.LatestVersion != "v1.1.0" || c.Notes != "big release" || c.Detail != "" {
		t.Fatalf("check = %+v", c)
	}
	if !c.AppUpdateAvailable || c.AppReleaseURL != "https://github.com/DrewGitsIt/mads/releases/tag/v1.1.0" {
		t.Errorf("app notice = %+v", c)
	}
	// The last check is what status reports.
	if st := e.status(t); st.Check == nil || !st.Check.UpdateAvailable || st.CurrentVersion != "v1.0.0" {
		t.Errorf("status check = %+v", st.Check)
	}
}

func TestUpdateCheckNoAppPackage(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	if c := newReleaseEnv(t, "v1.0.0", rel).check(t); !c.UpdateAvailable || c.AppUpdateAvailable {
		t.Fatalf("check = %+v, want an update and no app notice", c)
	}
}

func TestUpdateCheckUpToDateAndOlder(t *testing.T) {
	rel := updatetest.Serve(t, "v1.0.0", updatetest.Options{})
	if c := newReleaseEnv(t, "v1.0.0", rel).check(t); c.UpdateAvailable || c.Detail != "" || c.LatestVersion != "v1.0.0" {
		t.Errorf("same version: %+v, want up to date", c)
	}
	// A validly signed but older manifest is a replay, not an update.
	if c := newReleaseEnv(t, "v1.2.0", rel).check(t); c.UpdateAvailable || c.Detail == "" {
		t.Errorf("older manifest: %+v, want refused with a detail", c)
	}
}

func TestUpdateCheckFailuresAreData(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	cases := map[string]*updateEnv{
		"unreachable":   newUpdateEnv(t, "v1.0.0", "http://127.0.0.1:1/manifest.json", rel.Keys, rel.Client),
		"untrusted key": newUpdateEnv(t, "v1.0.0", rel.ManifestURL, []ed25519.PublicKey{updatetest.Key(t)}, rel.Client),
	}
	for name, e := range cases {
		if c := e.check(t); c.UpdateAvailable || c.Detail == "" {
			t.Errorf("%s: %+v, want a detail and no update", name, c)
		}
	}
	// A platform without a services build can't be offered an update.
	none := updatetest.Serve(t, "v1.1.0", updatetest.Options{NoServices: true})
	if c := newReleaseEnv(t, "v1.0.0", none).check(t); c.UpdateAvailable || c.Detail == "" {
		t.Errorf("no services build: %+v", c)
	}
}

func TestUpdateCheckUsesConfiguredManifestURL(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newUpdateEnv(t, "v1.0.0", "http://127.0.0.1:1/manifest.json", rel.Keys, rel.Client)
	if c := e.check(t); c.UpdateAvailable {
		t.Fatalf("injected URL is dead, got %+v", c)
	}
	setUpdateFeedURL(t, e.url, rel.ManifestURL)
	if c := e.check(t); !c.UpdateAvailable {
		t.Fatalf("configured URL should win: %+v", c)
	}
	if st := e.status(t); st.ManifestURL != rel.ManifestURL {
		t.Errorf("status manifest_url = %q", st.ManifestURL)
	}
}

func TestUpdateStatusFresh(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	st := newReleaseEnv(t, "v1.0.0", rel).status(t)
	if st.Check != nil || st.Stage.Phase != "idle" || st.Supervisor.Present || st.PendingRequest != nil || !st.Busy.Idle() {
		t.Fatalf("fresh status = %+v", st)
	}
}

func TestUpdateStageRequiresCheck(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("stage before check = %d, want 409", resp.StatusCode)
	}
}

func TestUpdateStageAndApply(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)

	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "now"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("apply with nothing staged = %d, want 409", resp.StatusCode)
	}
	e.check(t)
	st := e.stage(t)
	if st.Stage.Phase != "staged" || st.Stage.Version != "v1.1.0" {
		t.Fatalf("after stage: %+v", st.Stage)
	}
	if _, err := os.Stat(filepath.Join(e.home, "versions", "v1.1.0", "RELEASE-MANIFEST.json")); err != nil {
		t.Errorf("staged tree has no signed manifest: %v", err)
	}
	// Staging again is idempotent.
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("second stage = %d, want 200", resp.StatusCode)
	}

	// A bad mode is refused before anything is written.
	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "soon"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad mode = %d, want 400", resp.StatusCode)
	}
	if r, _ := upctl.ReadRequest(e.home); r != nil {
		t.Fatalf("request written for a bad mode: %+v", r)
	}

	// No `mads up`: the request is written anyway, and status says nobody listens.
	resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply = %d", resp.StatusCode)
	}
	got := decodeJSON[statusJSON](t, resp)
	if got.Supervisor.Present || got.PendingRequest == nil || got.PendingRequest.Name != "v1.1.0" || got.PendingRequest.Mode != upctl.ModeWhenIdle {
		t.Fatalf("apply status = %+v", got)
	}
	if r, err := upctl.ReadRequest(e.home); err != nil || r == nil || r.Name != "v1.1.0" {
		t.Fatalf("request file = %+v, %v", r, err)
	}

	// With a live `mads up` its switch state comes through.
	if err := upctl.WriteState(e.home, upctl.State{
		PID: os.Getpid(), Version: "v1.0.0", StartedAt: time.Now(),
		Switch: &upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v1.1.0", Busy: &upctl.Busy{Turns: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	st = e.status(t)
	if !st.Supervisor.Present || st.Supervisor.Version != "v1.0.0" || st.Supervisor.Switch == nil || st.Supervisor.Switch.Busy.Turns != 2 {
		t.Fatalf("supervisor = %+v", st.Supervisor)
	}
	// A state left by a dead `mads up` doesn't count.
	if err := upctl.WriteState(e.home, upctl.State{PID: 1 << 22, Version: "v1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if e.status(t).Supervisor.Present {
		t.Error("a dead pid reads as a live supervisor")
	}

	// "Later" withdraws the request.
	resp = httpDelete(t, e.url+"/update/apply")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel = %d", resp.StatusCode)
	}
	if got := decodeJSON[statusJSON](t, resp); got.PendingRequest != nil {
		t.Errorf("request still pending after cancel: %+v", got.PendingRequest)
	}
	if r, _ := upctl.ReadRequest(e.home); r != nil {
		t.Errorf("request file survives cancel: %+v", r)
	}
	// Cancelling with nothing pending is fine.
	if resp := httpDelete(t, e.url+"/update/apply"); resp.StatusCode != http.StatusOK {
		t.Errorf("second cancel = %d", resp.StatusCode)
	}
}

// A staged release is found on disk, so it survives a Router restart.
func TestUpdateStagedSurvivesRestart(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	e.stage(t)

	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	opts := testOptions(t, data, supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil))
	opts.Version, opts.Home = "v1.0.0", e.home
	opts.Update = api.UpdateOptions{ManifestURL: rel.ManifestURL, Keys: rel.Keys, HTTP: rel.Client}
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	again := &updateEnv{url: srv.URL, home: e.home}
	if st := again.status(t); st.Check != nil || st.Stage.Phase != "staged" || st.Stage.Version != "v1.1.0" {
		t.Fatalf("restarted status = %+v", st)
	}
}

func TestUpdateStageOneAtATime(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{Delay: 400 * time.Millisecond})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first stage = %d, want 202", resp.StatusCode)
	}
	if st := e.status(t); st.Stage.Phase != "downloading" || st.Stage.Version != "v1.1.0" || st.Stage.Total == 0 {
		t.Errorf("mid-download stage = %+v", st.Stage)
	}
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("second stage while running = %d, want 409", resp.StatusCode)
	}
	deadline := time.Now().Add(30 * time.Second)
	for e.status(t).Stage.Phase == "downloading" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if p := e.status(t).Stage.Phase; p != "staged" {
		t.Fatalf("finished as %q", p)
	}
}

func TestUpdateStageFailureIsReported(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	// The artifact host goes away between check and download.
	rel.Close()
	st := e.stage(t)
	if st.Stage.Phase != "failed" || st.Stage.Detail == "" {
		t.Fatalf("stage = %+v, want failed with a detail", st.Stage)
	}
}

func TestUpdateBusy(t *testing.T) {
	e := newUpdateEnv(t, "v1.0.0", "http://127.0.0.1:1/manifest.json", nil, nil)
	ctx := context.Background()
	data := dataclient.New(e.base, "session")

	resp := postJSON(t, e.url+"/sessions", map[string]string{"name": "busy", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session = %d", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}](t, resp)
	id := created.Session.ID

	// An open session that is idle doesn't count (decision 16).
	if b := e.status(t).Busy; !b.Idle() {
		t.Fatalf("idle session counted: %+v", b)
	}
	set := func(state string) {
		t.Helper()
		if err := data.SetSessionAgentState(ctx, id, contracts.AgentState{State: state, Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	set(contracts.AgentWorking)
	if b := e.status(t).Busy; b.Turns != 1 || b.PipelineTasks != 0 || b.Idle() {
		t.Fatalf("working session: %+v, want 1 turn", b)
	}
	// A record that says inactive while its child runs (another Router's
	// boot sweep on a shared database) still counts: the agent is working.
	sess, err := data.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	sess.Activity = contracts.SessionInactive
	if err := data.UpdateSession(ctx, &sess); err != nil {
		t.Fatal(err)
	}
	if b := e.status(t).Busy; b.Turns != 1 {
		t.Fatalf("working session recorded inactive: %+v, want 1 turn", b)
	}
	set(contracts.AgentIdle)
	if b := e.status(t).Busy; !b.Idle() {
		t.Fatalf("after the turn ended: %+v", b)
	}

	// A running pipeline counts.
	if _, err := e.sup.SpawnPipeline(ctx, "run_busy", id, "tpl_test", nil); err != nil {
		t.Fatalf("SpawnPipeline: %v", err)
	}
	if b := e.status(t).Busy; b.PipelineTasks != 1 || b.Turns != 0 {
		t.Fatalf("running pipeline: %+v, want 1 pipeline task", b)
	}
	if err := e.sup.TerminatePipeline(ctx, "run_busy"); err != nil {
		t.Fatal(err)
	}
	if b := e.status(t).Busy; !b.Idle() {
		t.Fatalf("after the pipeline ended: %+v", b)
	}

	// A "working" record with no live child (the process died and the record
	// wasn't cleared) is not a turn in progress.
	if err := e.sup.TerminateSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	set(contracts.AgentWorking)
	if b := e.status(t).Busy; !b.Idle() {
		t.Fatalf("stale working record counted: %+v", b)
	}
}

func setUpdateFeedURL(t *testing.T, baseURL, feedURL string) {
	t.Helper()
	getResp, err := http.Get(baseURL + "/config") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	cfg := decodeJSON[contracts.Config](t, getResp)
	cfg.UpdateFeedURL = feedURL
	putResp := putJSON(t, baseURL+"/config", cfg)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("set update feed url: status %d", putResp.StatusCode)
	}
}

// The W7.5 smoke: the real `mads update` CLI against a real Router handler
// and a signed release: check, stage, apply, status, cancel. scripts/release-gate.sh
// runs it as TestUpdateSmoke.
func TestUpdateSmoke(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{Notes: "smoke notes"})
	e := newReleaseEnv(t, "v1.0.0", rel)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("mads", append([]string{"update"}, args...)...)
		cmd.Env = append(os.Environ(), "MADS_HOME="+e.home, "MADS_ROUTER_URL="+e.url)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mads update %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	mustContain := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("output lacks %q:\n%s", w, out)
			}
		}
	}

	mustContain(run("check"), "current version: v1.0.0", "update available: v1.1.0", "smoke notes")
	mustContain(run("stage"), "staged v1.1.0")
	mustContain(run("apply"), "recorded the switch to v1.1.0", "mads up isn't running")
	mustContain(run("status"), "pending: switch to v1.1.0 (when_idle)", "download: staged v1.1.0", "mads up: not running")
	if r, _ := upctl.ReadRequest(e.home); r == nil || r.Name != "v1.1.0" {
		t.Fatalf("request file after apply = %+v", r)
	}
	mustContain(run("apply", "--now"), "v1.1.0")
	if r, _ := upctl.ReadRequest(e.home); r == nil || r.Mode != upctl.ModeNow {
		t.Fatalf("request after apply --now = %+v", r)
	}
	mustContain(run("cancel"), "no switch pending")
	if r, _ := upctl.ReadRequest(e.home); r != nil {
		t.Fatalf("request survives cancel: %+v", r)
	}
}
