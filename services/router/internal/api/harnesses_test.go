package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/harnessaction"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// harnessServer is a Router whose harness inventory scans a scratch device
// (empty HOME and PATH, the catalog minus host-absolute paths) with goose
// installed twice: on PATH (" 1.45.0") and in the installer's ~/.local/bin
// (" 1.57.1"). Probes run the stand-in scripts for real.
func harnessServer(t *testing.T) (srv *httptest.Server, onPath, installer string) {
	t.Helper()
	t.Cleanup(harnesscatalog.SetForTesting(harnesscatalog.Hermetic(harnesscatalog.All())))
	home, madsHome, pathDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MADS_HOME", madsHome)
	t.Setenv("PATH", pathDir)
	t.Setenv(binlocate.EnvAgentBinDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	onPath = filepath.Join(pathDir, "goose")
	installer = filepath.Join(home, ".local", "bin", "goose")
	for path, version := range map[string]string{onPath: "1.45.0", installer: "1.57.1"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho ' "+version+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	data := dataclient.New(datatest.Start(t), "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	// Latest versions come from a local stub registry, never the network.
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/aaif-goose/goose/releases" {
			_, _ = w.Write([]byte(`[{"tag_name":"v1.61.1","prerelease":false}]`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(registry.Close)
	opts.Harnesses = harnessinv.NewService(madsHome, harnessinv.Options{
		Latest: harnessinv.LatestOptions{NPMBase: registry.URL, GitHubBase: registry.URL, BrewBase: registry.URL},
	})
	opts.HarnessActions = harnessaction.New(opts.Harnesses, hostaction.AppendTo(data))
	lastData = data
	inner := api.New(opts)
	// What the Router's mesh layer does for a relayed request.
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if node, ok := r.Header[contracts.MeshRelayHeader]; ok {
			ctx := dataclient.WithMeshRelay(r.Context(), node[0])
			ctx = dataclient.WithMeshActor(ctx, r.Header.Get("X-Mads-Actor"))
			if fp := r.Header.Get(contracts.MeshDeviceHeader); fp != "" {
				ctx = dataclient.WithMeshDevice(ctx, fp)
			}
			r = r.WithContext(ctx)
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, onPath, installer
}

// lastData is the latest harnessServer's Data Service client.
var lastData *dataclient.Client

func goose(t *testing.T, inv harnessinv.Inventory) harnessinv.Harness {
	t.Helper()
	for _, h := range inv.Harnesses {
		if h.ID == "goose" {
			return h
		}
	}
	t.Fatalf("no goose in %+v", inv)
	return harnessinv.Harness{}
}

func harnessCall(t *testing.T, method, url, body string, headers ...map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range headers {
		for k, v := range h {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestHarnessesInventoryPinAndClear(t *testing.T) {
	srv, onPath, installer := harnessServer(t)

	resp := harnessCall(t, "GET", srv.URL+"/harnesses", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /harnesses = %d", resp.StatusCode)
	}
	g := goose(t, decodeJSON[harnessinv.Inventory](t, resp))
	if g.Chosen != onPath || len(g.Copies) != 2 || g.Copies[0].Version != "1.45.0" || g.Copies[1].Version != "1.57.1" {
		t.Fatalf("goose = %+v", g)
	}

	resp = harnessCall(t, "PUT", srv.URL+"/harnesses/goose/pin", `{"path":"`+installer+`"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT pin = %d", resp.StatusCode)
	}
	if g := goose(t, decodeJSON[harnessinv.Inventory](t, resp)); g.Chosen != installer || g.ChosenBy != "pin" {
		t.Errorf("after pinning: chosen %q by %q", g.Chosen, g.ChosenBy)
	}
	// The pin is what spawns use: binlocate reads the same file.
	if got, _ := binlocate.Find("goose"); got != installer {
		t.Errorf("binlocate.Find(goose) = %q after pinning; want %q", got, installer)
	}

	resp = harnessCall(t, "DELETE", srv.URL+"/harnesses/goose/pin", "")
	if g := goose(t, decodeJSON[harnessinv.Inventory](t, resp)); g.Chosen != onPath || g.Pin != "" {
		t.Errorf("after clearing: chosen %q, pin %q", g.Chosen, g.Pin)
	}
}

func TestHarnessPinRefusesWhatTheScanDidntFind(t *testing.T) {
	srv, _, _ := harnessServer(t)
	for name, c := range map[string]struct {
		url, body string
		want      int
	}{
		"arbitrary binary": {"/harnesses/goose/pin", `{"path":"/bin/sh"}`, http.StatusBadRequest},
		"unknown harness":  {"/harnesses/nope/pin", `{"path":"/bin/sh"}`, http.StatusNotFound},
		"empty path":       {"/harnesses/goose/pin", `{}`, http.StatusBadRequest},
	} {
		resp := harnessCall(t, "PUT", srv.URL+c.url, c.body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d; want %d", name, resp.StatusCode, c.want)
		}
	}
}

func TestHarnessRescanFindsANewInstall(t *testing.T) {
	srv, _, _ := harnessServer(t)
	decodeJSON[harnessinv.Inventory](t, harnessCall(t, "GET", srv.URL+"/harnesses", ""))

	codex := filepath.Join(filepath.SplitList(os.Getenv("PATH"))[0], "codex")
	if err := os.WriteFile(codex, []byte("#!/bin/sh\necho 'codex-cli 0.173.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	inv := decodeJSON[harnessinv.Inventory](t, harnessCall(t, "POST", srv.URL+"/harnesses/rescan", ""))
	for _, h := range inv.Harnesses {
		if h.ID == "codex" && h.Chosen == codex && h.Copies[0].Version == "0.173.0" {
			return
		}
	}
	t.Errorf("rescan didn't find the new codex: %+v", inv.Harnesses)
}

func TestHarnessesUnavailableWithoutService(t *testing.T) {
	srv := newTestServer(t)
	resp := harnessCall(t, "GET", srv.URL+"/harnesses", "")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d; want 503", resp.StatusCode)
	}
}

func TestHarnessLatestAndExplicitUpdate(t *testing.T) {
	srv, _, installer := harnessServer(t)

	latest := decodeJSON[map[string]harnessinv.Latest](t, harnessCall(t, "GET", srv.URL+"/harnesses/updates", ""))
	if latest["goose"].Version != "1.61.1" {
		t.Errorf("latest = %+v", latest)
	}

	// The PATH copy's channel isn't known, and goose has no fallback: no
	// command, so no update (never `goose update` on a copy mads can't place).
	resp := harnessCall(t, "POST", srv.URL+"/harnesses/goose/update", "")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("update of an unplaceable copy: status %d; want 400", resp.StatusCode)
	}

	// The installer's copy runs `goose update`, as a hostaction action.
	decodeJSON[harnessinv.Inventory](t, harnessCall(t, "PUT", srv.URL+"/harnesses/goose/pin", `{"path":"`+installer+`"}`))
	resp = harnessCall(t, "POST", srv.URL+"/harnesses/goose/update", "")
	v := decodeJSON[harnessaction.UpdateView](t, resp)
	if resp.StatusCode != http.StatusAccepted || v.ID == "" || v.Job.Argv[0] != installer || v.Job.Argv[1] != "update" {
		t.Fatalf("POST update = %d, %+v", resp.StatusCode, v)
	}
	for !v.Ended {
		v = decodeJSON[harnessaction.UpdateView](t, harnessCall(t, "GET", fmt.Sprintf("%s/harnesses/goose/update?action=%s&after=%d", srv.URL, v.ID, v.Version), ""))
	}
	if v.Job.State != harnessinv.UpdateSucceeded {
		t.Fatalf("finished update = %+v", v)
	}
	resp = harnessCall(t, "GET", srv.URL+"/harnesses/codex/update?action=nope", "")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown action: %d; want 404", resp.StatusCode)
	}
}

// A paired device, relayed by this host's Mesh Service.
func relayed(level string) map[string]string {
	return map[string]string{
		contracts.MeshRelayHeader:  "phone",
		"X-Mads-Actor":             "device:phone/ABCD-EFGH-IJKL-MNOP",
		contracts.MeshDeviceHeader: "PHONEFP",
		contracts.MeshLevelHeader:  level,
	}
}

func TestRemoteHarnessActionsNeedAdmin(t *testing.T) {
	srv, _, installer := harnessServer(t)
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/harnesses/goose/pin", `{"path":"` + installer + `"}`},
		{"DELETE", "/harnesses/goose/pin", ""},
		{"POST", "/harnesses/goose/update", ""},
	} {
		resp := harnessCall(t, c.method, srv.URL+c.path, c.body, relayed("control"))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s at control: %d; want 403", c.method, c.path, resp.StatusCode)
		}
	}
	// A relayed request that names no device is refused outright.
	noDevice := relayed("admin")
	delete(noDevice, contracts.MeshDeviceHeader)
	resp := harnessCall(t, "PUT", srv.URL+"/harnesses/goose/pin", `{"path":"`+installer+`"}`, noDevice)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("relayed without a device: %d; want 403", resp.StatusCode)
	}
}

// waitEvents polls the host's log for n events of the given types.
func waitEvents(t *testing.T, n int, types ...contracts.EventType) []contracts.Envelope {
	t.Helper()
	names := make([]string, len(types))
	for i, ty := range types {
		names[i] = string(ty)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		evs, err := lastData.Events(context.Background(), 0, "", names)
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) >= n || time.Now().After(deadline) {
			return evs
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRemotePinAndUpdateAreRecordedUnderTheDevice(t *testing.T) {
	srv, _, installer := harnessServer(t)
	admin := relayed("admin")

	resp := harnessCall(t, "PUT", srv.URL+"/harnesses/goose/pin", `{"path":"`+installer+`"}`, admin)
	if g := goose(t, decodeJSON[harnessinv.Inventory](t, resp)); g.Chosen != installer {
		t.Fatalf("remote pin: chosen %q", g.Chosen)
	}
	pins := waitEvents(t, 1, contracts.HarnessPinChanged)
	if len(pins) != 1 || pins[0].Actor != "device:phone/ABCD-EFGH-IJKL-MNOP" || pins[0].SessionID != "" {
		t.Fatalf("pin milestones = %+v", pins)
	}

	resp = harnessCall(t, "POST", srv.URL+"/harnesses/goose/update", "", admin)
	v := decodeJSON[harnessaction.UpdateView](t, resp)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("remote update: %d", resp.StatusCode)
	}
	// Only its starter can read it: this device's own user gets 404.
	r2 := harnessCall(t, "GET", fmt.Sprintf("%s/harnesses/goose/update?action=%s", srv.URL, v.ID), "")
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusNotFound {
		t.Errorf("another starter read the action: %d", r2.StatusCode)
	}
	for !v.Ended {
		v = decodeJSON[harnessaction.UpdateView](t, harnessCall(t, "GET", fmt.Sprintf("%s/harnesses/goose/update?action=%s&after=%d", srv.URL, v.ID, v.Version), "", admin))
	}
	evs := waitEvents(t, 2, contracts.HarnessUpdateRequested, contracts.HarnessUpdateDone, contracts.HarnessUpdateFailed)
	if len(evs) != 2 || evs[0].Type != contracts.HarnessUpdateRequested || evs[1].Type != contracts.HarnessUpdateDone {
		t.Fatalf("update milestones = %+v", evs)
	}
	var p contracts.HarnessActionPayload
	if err := json.Unmarshal(evs[1].Payload, &p); err != nil || p.Harness != "goose" || p.Command != installer+" update" || evs[1].Actor != "device:phone/ABCD-EFGH-IJKL-MNOP" {
		t.Errorf("done milestone = %+v (%+v, %v)", evs[1], p, err)
	}
}

// A local action records nothing: the activity log is for devices.
func TestLocalPinRecordsNoMilestone(t *testing.T) {
	srv, _, installer := harnessServer(t)
	decodeJSON[harnessinv.Inventory](t, harnessCall(t, "PUT", srv.URL+"/harnesses/goose/pin", `{"path":"`+installer+`"}`))
	time.Sleep(200 * time.Millisecond)
	if evs := waitEvents(t, 0, contracts.HarnessPinChanged); len(evs) != 0 {
		t.Errorf("local pin recorded %+v", evs)
	}
}
