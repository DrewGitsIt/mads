package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// fakeMeshRouter is the Router's /devices, /devices/self and redial, as the
// switch's mesh health reads them. No real mesh, no real peers.
type fakeMeshRouter struct {
	answering atomic.Value // *bool; nil: the Router says nothing
	rows      string
	redial    map[string]string // fingerprint -> reachability ("" = 500)
	redialed  atomic.Int32
}

func (f *fakeMeshRouter) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /devices/self", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		a, _ := f.answering.Load().(*bool)
		_ = json.NewEncoder(w).Encode(map[string]any{"mesh": map[string]any{"service_answering": a}})
	})
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, f.rows) })
	mux.HandleFunc("POST /devices/{fp}/redial", func(w http.ResponseWriter, r *http.Request) {
		f.redialed.Add(1)
		state := f.redial[r.PathValue("fp")]
		if state == "" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if state == "hang" {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"reachability": state})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return strings.TrimPrefix(ts.URL, "http://")
}

func (f *fakeMeshRouter) setAnswering(v bool) { f.answering.Store(&v) }

const meshRows = `[
 {"name":"mac","fingerprint":"MMMM","mesh_url":"http://mac:17380","reachability":"connected"},
 {"name":"nas","fingerprint":"NNNN","mesh_url":"http://nas:17380","reachability":"denied"},
 {"name":"old","fingerprint":"OOOO","mesh_url":"http://old:17380","reachability":"unreachable"},
 {"name":"phone","fingerprint":"PPPP","reachability":"connected"},
 {"name":"grant-only","fingerprint":"","mesh_url":"http://x:1","reachability":"connected"}
]`

func TestSnapshotMeshKeepsPeersThatAnswered(t *testing.T) {
	f := &fakeMeshRouter{rows: meshRows}
	f.setAnswering(true)
	snap := snapshotMesh(context.Background(), http.DefaultClient, f.serve(t), "tok")
	if !snap.Answering || len(snap.Peers) != 2 || snap.Peers[0].Name != "mac" || snap.Peers[1].Name != "nas" {
		t.Fatalf("snapshot = %+v", snap)
	}
	// A Router that can't say holds nobody to anything.
	if got := snapshotMesh(context.Background(), http.DefaultClient, "127.0.0.1:1", "tok"); got.Answering || len(got.Peers) != 0 {
		t.Errorf("unreachable Router: %+v", got)
	}
}

func TestMeshBeforeEnvRoundTrips(t *testing.T) {
	want := meshSnapshot{Answering: true, Peers: []meshPeerRef{{Name: "mac", Fingerprint: "MMMM"}}}
	kv := meshBeforeEnv(want)
	t.Setenv(envMeshBefore, strings.TrimPrefix(kv, envMeshBefore+"="))
	got := readMeshBefore()
	if !got.Answering || len(got.Peers) != 1 || got.Peers[0] != want.Peers[0] {
		t.Errorf("got %+v", got)
	}
	if os.Getenv(envMeshBefore) != "" {
		t.Error("the snapshot is ours alone: it must be unset for the services")
	}
}

// The new local mesh not answering fails the health check (so the switch
// rolls back); answering, even late, passes.
func TestRequireLocalMesh(t *testing.T) {
	f := &fakeMeshRouter{}
	addr := f.serve(t)
	f.setAnswering(false)
	err := requireLocalMesh(context.Background(), http.DefaultClient, addr, "tok", 700*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "Mesh Service did not answer") {
		t.Fatalf("not answering: %v", err)
	}
	// A Router that says nothing about the mesh is not an answer either.
	f.answering = atomic.Value{}
	if err := requireLocalMesh(context.Background(), http.DefaultClient, addr, "tok", 700*time.Millisecond); err == nil {
		t.Fatal("silent Router passed")
	}
	f.setAnswering(false)
	time.AfterFunc(600*time.Millisecond, func() { f.setAnswering(true) })
	if err := requireLocalMesh(context.Background(), http.DefaultClient, addr, "tok", 5*time.Second); err != nil {
		t.Fatalf("answering late: %v", err)
	}
}

func TestHelloPeersWarnsOnlyForThoseThatDoNotAnswer(t *testing.T) {
	f := &fakeMeshRouter{redial: map[string]string{"MMMM": "connected", "NNNN": "unreachable", "OOOO": "denied", "PPPP": "hang", "QQQQ": ""}}
	peers := []meshPeerRef{{"mac", "MMMM"}, {"nas", "NNNN"}, {"old", "OOOO"}, {"slow", "PPPP"}, {"broken", "QQQQ"}}
	got := helloPeers(context.Background(), http.DefaultClient, f.serve(t), "tok", peers, 800*time.Millisecond)
	want := []string{
		"broken did not answer a hello after the switch (the Router couldn't ask it)",
		"nas did not answer a hello after the switch (unreachable)",
		"slow did not answer a hello after the switch (no answer in time)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n := f.redialed.Load(); n != 5 {
		t.Errorf("redialed %d, want 5", n)
	}
}

// Warnings land on the done switch in up.json, and only on it.
func TestAddWarningsRecordsOnDoneSwitch(t *testing.T) {
	home := t.TempDir()
	u := &upRun{home: home, supervisor: true, stderr: io.Discard, name: "v2", info: installdir.Info{Version: "v2"}}
	u.sw = &upctl.SwitchState{Phase: upctl.PhaseDone, To: "v2", From: "v1"}
	u.addWarnings([]string{"nas did not answer a hello after the switch (unreachable)"})
	st, err := upctl.ReadState(home)
	if err != nil || st == nil || st.Switch == nil || len(st.Switch.Warnings) != 1 || st.Switch.Phase != upctl.PhaseDone {
		t.Fatalf("state = %+v, %v", st, err)
	}
	// A later switch under way is left alone.
	u.sw = &upctl.SwitchState{Phase: upctl.PhaseSwitching, To: "v3"}
	u.addWarnings([]string{"late"})
	if len(u.sw.Warnings) != 0 {
		t.Errorf("warnings leaked onto %+v", u.sw)
	}
	// Old states without warnings still read.
	if !sameSwitch(&upctl.SwitchState{Phase: "done"}, &upctl.SwitchState{Phase: "done"}) || sameSwitch(&upctl.SwitchState{Phase: "done"}, &upctl.SwitchState{Phase: "done", Warnings: []string{"x"}}) {
		t.Error("sameSwitch ignores warnings")
	}
}
