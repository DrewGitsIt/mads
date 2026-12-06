package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// updateEnv is an Update Service that thinks it is version, with a temp
// mads home, a Data Service for the Settings feed URL, and the update flow
// pointed at a test manifest server. Busy is a stub: the real count is the
// Router's (see its update_proxy_test.go).
type updateEnv struct {
	url  string
	home string
	base string // Data Service
	busy atomic.Value
}

func newUpdateEnv(t *testing.T, version, manifestURL string, keys []ed25519.PublicKey, client *http.Client) *updateEnv {
	t.Helper()
	return newUpdateEnvAt(t, version, manifestURL, keys, client, t.TempDir())
}

func newUpdateEnvAt(t *testing.T, version, manifestURL string, keys []ed25519.PublicKey, client *http.Client, home string) *updateEnv {
	t.Helper()
	base := datatest.Start(t)
	e := &updateEnv{home: home, base: base}
	e.busy.Store(upctl.Busy{})
	srv := api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: version,
		Busy:   func(context.Context) (upctl.Busy, error) { return e.busy.Load().(upctl.Busy), nil },
		Update: api.UpdateOptions{ManifestURL: manifestURL, Keys: keys, HTTP: client},
	})
	ts := httptest.NewServer(srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(ts.Close)
	e.url = ts.URL
	e.setAutoDownload(t, ptr(false))
	return e
}

// setAutoDownload sets Settings' automatic download. The helpers that build an
// env turn it off: those tests drive the download themselves, and the
// automatic one (decision 27, autostage_test.go) is on by default and would
// race them.
func (e *updateEnv) setAutoDownload(t *testing.T, v *bool) {
	t.Helper()
	cfg := e.getConfig(t)
	cfg.UpdateAutoDownload = v
	if resp := putJSON(t, e.base+"/config", cfg); resp.StatusCode != http.StatusOK {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
}

func (e *updateEnv) getConfig(t *testing.T) contracts.Config {
	t.Helper()
	resp, err := http.Get(e.base + "/config") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return decodeJSON[contracts.Config](t, resp)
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	if c := newReleaseEnv(t, "v1.0.0", rel).check(t); !c.UpdateAvailable || c.AppUpdateAvailable {
		t.Fatalf("check = %+v, want an update and no app notice", c)
	}
}

func TestUpdateCheckUpToDateAndOlder(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newUpdateEnv(t, "v1.0.0", "http://127.0.0.1:1/manifest.json", rel.Keys, rel.Client)
	if c := e.check(t); c.UpdateAvailable {
		t.Fatalf("injected URL is dead, got %+v", c)
	}
	setUpdateFeedURL(t, e.base, rel.ManifestURL)
	if c := e.check(t); !c.UpdateAvailable {
		t.Fatalf("configured URL should win: %+v", c)
	}
	if st := e.status(t); st.ManifestURL != rel.ManifestURL {
		t.Errorf("status manifest_url = %q", st.ManifestURL)
	}
}

// With the developer flag off the stored URL is kept but ignored: the
// injected/default manifest is used, and the newest-known record (keyed by
// URL) follows whichever feed is in force.
func TestStoredManifestURLNeedsDeveloperFlag(t *testing.T) {
	t.Parallel()
	rc := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	stable := updatetest.Serve(t, "v1.0.5", updatetest.Options{})
	e := newUpdateEnv(t, "v1.0.0", stable.ManifestURL, append(stable.Keys, rc.Keys...), stable.Client)
	// Flag off (the default), stored rc URL: the injected (stable) feed wins.
	setUpdateFeed(t, e.base, rc.ManifestURL, false)
	if st := e.status(t); st.ManifestURL != stable.ManifestURL {
		t.Fatalf("flag off: manifest_url = %q, want %q", st.ManifestURL, stable.ManifestURL)
	}
	if c := e.check(t); c.LatestVersion != "v1.0.5" {
		t.Fatalf("flag off: check = %+v", c)
	}
	if nk := e.newest(t); nk == nil || nk.Version != "v1.0.5" {
		t.Fatalf("flag off: newest known = %+v", nk)
	}
	// Flag on: the stored URL is used; the stable feed's record is not shown.
	setUpdateFeed(t, e.base, rc.ManifestURL, true)
	if st := e.status(t); st.ManifestURL != rc.ManifestURL {
		t.Fatalf("flag on: manifest_url = %q, want %q", st.ManifestURL, rc.ManifestURL)
	}
	if nk := e.newest(t); nk != nil {
		t.Fatalf("flag on: another feed's record leaked: %+v", nk)
	}
	if c := e.check(t); c.LatestVersion != "v1.1.0" {
		t.Fatalf("flag on: check = %+v", c)
	}
	// Flag off again: the stored value is still there, unused. The one saved
	// record belongs to the rc feed, so it is hidden until the next check
	// re-learns the stable one.
	setUpdateFeed(t, e.base, rc.ManifestURL, false)
	if nk := e.newest(t); nk != nil {
		t.Fatalf("flag off again: rc record shown for the stable feed: %+v", nk)
	}
	if c := e.check(t); c.LatestVersion != "v1.0.5" {
		t.Fatalf("flag off again: check = %+v", c)
	}
	if nk := e.newest(t); nk == nil || nk.Version != "v1.0.5" {
		t.Fatalf("flag off again: newest known = %+v", nk)
	}
}

func TestUpdateStatusFresh(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	st := newReleaseEnv(t, "v1.0.0", rel).status(t)
	if st.Check != nil || st.Stage.Phase != "idle" || st.Supervisor.Present || st.PendingRequest != nil || !st.Busy.Idle() {
		t.Fatalf("fresh status = %+v", st)
	}
}

func TestUpdateStageRequiresCheck(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("stage before check = %d, want 409", resp.StatusCode)
	}
}

func TestUpdateStageAndApply(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)

	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"}); resp.StatusCode != http.StatusConflict {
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

	// A bad mode is refused before anything is written; so is "now" (decision
	// 29: an update always waits for running work).
	for _, mode := range []string{"soon", "now"} {
		if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": mode}); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("mode %q = %d, want 400", mode, resp.StatusCode)
		}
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
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	e.stage(t)

	again := newUpdateEnvAt(t, "v1.0.0", rel.ManifestURL, rel.Keys, rel.Client, e.home)
	if st := again.status(t); st.Check != nil || st.Stage.Phase != "staged" || st.Stage.Version != "v1.1.0" {
		t.Fatalf("restarted status = %+v", st)
	}
}

// One download at a time: a second request (the automatic download is already
// on its way when a click or a paired device's request arrives) joins it
// rather than failing or starting another, and a paired device's asking is
// what the staged milestone then names.
func TestUpdateStageOneAtATime(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{Delay: 400 * time.Millisecond})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first stage = %d, want 202", resp.StatusCode)
	}
	if st := e.status(t); st.Stage.Phase != "downloading" || st.Stage.Version != "v1.1.0" || st.Stage.Total == 0 {
		t.Errorf("mid-download stage = %+v", st.Stage)
	}
	by := &upctl.By{Device: "FP-MAC", Name: "mac"}
	if resp := postJSON(t, e.url+"/update/stage", map[string]any{"version": "v1.1.0", "by": by}); resp.StatusCode != http.StatusOK {
		t.Errorf("second stage while running = %d, want 200 (joins)", resp.StatusCode)
	}
	deadline := time.Now().Add(30 * time.Second)
	for e.status(t).Stage.Phase == "downloading" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if p := e.status(t).Stage.Phase; p != "staged" {
		t.Fatalf("finished as %q", p)
	}
	evs := wantTypes(t, e.base, "update.staged")
	var staged contracts.UpdateStagedPayload
	if err := json.Unmarshal(evs[0].Payload, &staged); err != nil || staged.By == nil || staged.By.Device != "FP-MAC" {
		t.Errorf("staged = %+v, %v; want the joining device named", staged, err)
	}
}

func TestUpdateStageFailureIsReported(t *testing.T) {
	t.Parallel()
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

func TestUpdateStatusReportsBusy(t *testing.T) {
	t.Parallel()
	e := newUpdateEnv(t, "v1.0.0", "http://127.0.0.1:1/manifest.json", nil, nil)
	e.busy.Store(upctl.Busy{Turns: 2, PipelineTasks: 1})
	if b := e.status(t).Busy; b.Turns != 2 || b.PipelineTasks != 1 {
		t.Fatalf("busy = %+v", b)
	}
}

func TestUpdateStatusFailsWhenBusyUnknown(t *testing.T) {
	t.Parallel()
	// Not knowing the busy count must never read as idle to mads up.
	srv := api.New(api.Options{
		Data: dataclient.New(datatest.Start(t), "update"), Home: t.TempDir(), Version: "v1.0.0",
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, errors.New("router down") },
	})
	ts := httptest.NewServer(srv.Handler(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(ts.Close)
	resp, err := http.Get(ts.URL + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
}

// setUpdateFeedURL stores feedURL with the developer flag on, the only state
// in which the Update Service reads it.
func setUpdateFeedURL(t *testing.T, baseURL, feedURL string) {
	t.Helper()
	setUpdateFeed(t, baseURL, feedURL, true)
}

func setUpdateFeed(t *testing.T, baseURL, feedURL string, developer bool) {
	t.Helper()
	getResp, err := http.Get(baseURL + "/config") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	cfg := decodeJSON[contracts.Config](t, getResp)
	cfg.UpdateFeedURL = feedURL
	cfg.FeatureFlags.Developer = developer
	putResp := putJSON(t, baseURL+"/config", cfg)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("set update feed url: status %d", putResp.StatusCode)
	}
}

func postJSON(t *testing.T, url string, body any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw)) //nolint:gosec,noctx // test helper, local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func putJSON(t *testing.T, url string, body any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) //nolint:noctx // test helper, local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func httpDelete(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:noctx // test helper, local httptest server
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decodeJSON[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return v
}
