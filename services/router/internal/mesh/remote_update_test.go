package mesh

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/update/updateservicetest"
)

// updateHost is a host whose Router is the real one (its update routes, its
// events, its remote-update runner) behind a real Mesh Service gate, with the
// real Update Service handler checking a signed test release.
func newUpdateHost(t *testing.T, name, version string, rel *updatetest.Release) (*node, *updateservicetest.Service) {
	t.Helper()
	var us *updateservicetest.Service
	n := newNodeWith(t, name, true, func(n *node) http.Handler {
		us = updateservicetest.Start(t, updateservicetest.Options{
			Version: version, DataURL: n.dataURL, Token: n.token,
			ManifestURL: rel.ManifestURL, Keys: rel.Keys, HTTP: rel.Client, WatchEvery: 20 * time.Millisecond,
		})
		runs := api.NewRemoteUpdates(n.data, us.URL, nil)
		t.Cleanup(func() { runs.Close(context.Background()) })
		return api.New(api.Options{Data: n.data, Devices: n.mgr.Devices(), UpdateURL: us.URL, RemoteUpdates: runs})
	})
	return n, us
}

func remoteOf(t *testing.T, from, host *node) func(method, path string, in any) (int, []byte) {
	t.Helper()
	row, _ := from.device(t, string(host.id.Fingerprint()))
	return func(method, path string, in any) (int, []byte) {
		code, body, err := from.mgr.peerCall(context.Background(), row.Peer, method, path, in)
		if err != nil {
			t.Fatal(err)
		}
		return code, body
	}
}

func updateEventsOf(t *testing.T, n *node) []contracts.Envelope {
	t.Helper()
	evs, err := n.data.Events(context.Background(), 0, "", []string{"update.*"})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func typesOf(evs []contracts.Envelope) string {
	var out []string
	for _, e := range evs {
		out = append(out, string(e.Type))
	}
	return strings.Join(out, ",")
}

// An admin device updates another through the real gate: the request reaches
// the host's Router and its runner, the host's Update Service stages the
// release and writes the switch request naming the device, and the host's own
// log carries the milestones, which the asking device reads back through the
// same gate. A device below admin is refused at the gate.
func TestAdminDeviceUpdatesAHostOverTheMesh(t *testing.T) {
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	host, us := newUpdateHost(t, "pop-os", "v1.0.0", rel)
	mac := newNode(t, "mac", false)
	pairNodes(t, host, mac, "control")
	macFP, hostFP := string(mac.id.Fingerprint()), string(host.id.Fingerprint())
	remote := remoteOf(t, mac, host)

	// At control: refused by the gate, before the host's Router sees it.
	for _, c := range []struct{ method, path string }{{"POST", "/update/remote"}, {"GET", "/update/remote/abc"}, {"DELETE", "/update/remote/abc"}} {
		code, body := remote(c.method, c.path, map[string]string{"version": "v1.1.0"})
		if code != http.StatusForbidden {
			t.Fatalf("%s %s as control = %d %s, want 403 from the gate", c.method, c.path, code, body)
		}
	}
	// The Update Service's own routes stay shut to every device, admin too.
	if host.call(t, "PUT", "/devices/"+macFP+"/grant", GrantRequest{Level: "admin"}, nil) != http.StatusOK {
		t.Fatal("host grants admin")
	}
	waitFor(t, "the host's gate to see admin", func() bool {
		code, _ := remote("GET", "/devices", nil)
		return code == http.StatusOK
	})
	for _, c := range []struct{ method, path string }{{"POST", "/update/stage"}, {"POST", "/update/apply"}, {"POST", "/update/check"}, {"GET", "/update/status"}} {
		if code, _ := remote(c.method, c.path, map[string]string{"mode": "now"}); code != http.StatusForbidden {
			t.Errorf("%s %s as admin = %d, want 403 (the host's user's alone)", c.method, c.path, code)
		}
	}

	// No `mads up` on the host (a source checkout's app.sh): refused before
	// anything is downloaded, since nothing would carry out the switch.
	if code, body := remote("POST", "/update/remote", map[string]string{"version": "v1.1.0"}); code != http.StatusConflict || !strings.Contains(string(body), "not_supervised") {
		t.Fatalf("unsupervised host = %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(us.Home, "versions", "v1.1.0")); err == nil {
		t.Fatal("an unsupervised host staged the release")
	}
	if err := upctl.WriteState(us.Home, upctl.State{PID: os.Getpid(), Version: "v1.0.0", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// A version the host's own check doesn't offer: 409, nothing staged.
	if code, body := remote("POST", "/update/remote", map[string]string{"version": "v9.9.9"}); code != http.StatusConflict || !strings.Contains(string(body), "not_offered") {
		t.Fatalf("wrong version = %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(us.Home, "versions", "v9.9.9")); err == nil {
		t.Fatal("staged a version nobody offered")
	}

	// The real thing.
	code, body := remote("POST", "/update/remote", map[string]string{"version": "v1.1.0"})
	if code != http.StatusCreated {
		t.Fatalf("start = %d %s", code, body)
	}
	var v struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Version int64  `json:"version"`
	}
	_ = json.Unmarshal(body, &v)
	deadline := time.Now().Add(30 * time.Second)
	for v.State != "switch_requested" {
		if time.Now().After(deadline) || v.State == "failed" || v.State == "cancelled" {
			t.Fatalf("request ended as %s: %s", v.State, body)
		}
		code, body = remote("GET", "/update/remote/"+v.ID+"?after="+itoa(v.Version), nil)
		if code != http.StatusOK {
			t.Fatalf("poll = %d %s", code, body)
		}
		_ = json.Unmarshal(body, &v)
	}

	// Staged on the host, and the switch asked for when idle, naming the device.
	if _, err := os.Stat(filepath.Join(us.Home, "versions", "v1.1.0")); err != nil {
		t.Fatalf("not staged: %v", err)
	}
	req, err := upctl.ReadRequest(us.Home)
	if err != nil || req == nil || req.Name != "v1.1.0" || req.Mode != upctl.ModeWhenIdle || req.By == nil || req.By.Device != macFP || req.By.Name != "mac" {
		t.Fatalf("update-request.json = %+v, %v", req, err)
	}
	// update.requested is the mac's (the device activity log's actor), then staged.
	waitFor(t, "update.requested and update.staged", func() bool { return typesOf(updateEventsOf(t, host)) == "update.requested,update.staged" })
	evs := updateEventsOf(t, host)
	if !strings.HasPrefix(evs[0].Actor, "device:mac/") || evs[0].SessionID != "" {
		t.Errorf("requested = %+v, want actor device:mac/…, no session", evs[0])
	}
	var staged contracts.UpdateStagedPayload
	_ = json.Unmarshal(evs[1].Payload, &staged)
	if staged.By == nil || staged.By.Device != macFP {
		t.Errorf("staged = %+v", staged)
	}

	// `mads up` takes over: the state it writes becomes the host's milestones,
	// once (the Update Service's watcher runs here at 20 ms).
	sw := upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, From: "v1.0.0", To: "v1.1.0", By: req.By, RequestedAt: req.RequestedAt, Busy: &upctl.Busy{Turns: 1}}
	writeUpState(t, us.Home, sw)
	waitFor(t, "update.waiting", func() bool { return strings.HasSuffix(typesOf(updateEventsOf(t, host)), "update.waiting") })
	sw.Phase, sw.Busy = upctl.PhaseDone, nil
	writeUpState(t, us.Home, sw)
	waitFor(t, "update.switched", func() bool { return strings.HasSuffix(typesOf(updateEventsOf(t, host)), "update.switched") })
	time.Sleep(150 * time.Millisecond)
	if got := typesOf(updateEventsOf(t, host)); got != "update.requested,update.staged,update.waiting,update.switched" {
		t.Fatalf("host log = %s", got)
	}

	// The mac reads them back through the gate: an admin sees who asked.
	code, body = remote("GET", "/events?types=update.*", nil)
	if code != http.StatusOK || !strings.Contains(string(body), "update.switched") || !strings.Contains(string(body), macFP) {
		t.Fatalf("mac reads the host's events = %d %s", code, body)
	}

	// Dropped below admin, the gate shuts the routes.
	if code := host.call(t, "PUT", "/devices/"+macFP+"/grant", GrantRequest{Level: "chat"}, nil); code != http.StatusOK {
		t.Fatalf("host lowers the grant: %d", code)
	}
	waitFor(t, "the gate to see chat", func() bool {
		code, _ := remote("GET", "/devices", nil)
		return code == http.StatusForbidden
	})
	if code, _ := remote("POST", "/update/remote", map[string]string{"version": "v1.1.0"}); code != http.StatusForbidden {
		t.Fatalf("start as chat = %d, want 403", code)
	}
	_ = hostFP
}

func writeUpState(t *testing.T, home string, sw upctl.SwitchState) {
	t.Helper()
	if err := upctl.WriteState(home, upctl.State{PID: os.Getpid(), Version: "v1.0.0", StartedAt: time.Now(), Switch: &sw}); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
