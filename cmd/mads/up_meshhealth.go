package main

// The switch's health check covers the mesh (docs/RELEASES-DESIGN.md
// decision 24). Rolling back can break pairings made over a LAN, and a
// version that can't serve the mesh strands every other device, so:
//
//   - the local Mesh Service must answer after a switch, or the switch
//     rolls back like any other service that doesn't come up. "Answer" is
//     the Router's own check (GET /devices/self mesh.service_answering): it
//     dials this device's own reported mesh addresses over TLS with its own
//     key (GET /mesh/self) and nothing else, so nothing leaves the machine.
//     It is required only when the Mesh Service answered before the switch;
//     a device with no mesh network chosen has nothing to answer on, and
//     there the lock the new Mesh Service holds (waitMesh) is all there is.
//   - peers that answered a hello just before the switch are asked again
//     once the new services are up (the Router's redial). A peer that
//     doesn't answer is a warning in run/up.json, never a rollback: it may
//     have gone to sleep, or left the network, in those seconds.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/localauth"
)

// envMeshBefore carries the pre-switch snapshot to the exec'd new `mads up`.
const envMeshBefore = "MADS_UP_MESH_BEFORE"

// Vars so tests can shorten them.
var (
	// upMeshAnswerWait bounds the wait for the new local Mesh Service to
	// answer: its report to the Router, then the Router's own check (kept
	// for 3 s), both have to happen.
	upMeshAnswerWait = 20 * time.Second
	// upPeerHelloWait bounds all the peer hellos together.
	upPeerHelloWait = 10 * time.Second
)

// meshPeerRef is a peer that answered before the switch.
type meshPeerRef struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// meshSnapshot is what the old version saw just before the switch.
type meshSnapshot struct {
	// Answering: the local Mesh Service answered on a reported address.
	Answering bool          `json:"answering"`
	Peers     []meshPeerRef `json:"peers,omitempty"`
}

// answeredHello: the peer replied to a hello, whatever it then said about
// grants or versions (those are other states, shown elsewhere).
func answeredHello(state string) bool {
	switch contracts.PeerReachability(state) {
	case contracts.PeerConnected, contracts.PeerDenied, contracts.PeerVersionMismatch:
		return true
	}
	return false
}

// boundedRouterCall is one bounded call to the Router at addr with the install
// token; the JSON answer lands in out.
func boundedRouterCall(ctx context.Context, client *http.Client, addr, token, method, path string, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, nil)
	if err != nil {
		return err
	}
	localauth.SetBearer(req, token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s %s answered %d", method, path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

// localMeshAnswering asks the Router whether this device's Mesh Service
// answers. ok is false when the Router can't say (or doesn't know the route).
func localMeshAnswering(ctx context.Context, client *http.Client, addr, token string) (answering, ok bool) {
	var self struct {
		Mesh struct {
			ServiceAnswering *bool `json:"service_answering"`
		} `json:"mesh"`
	}
	if err := boundedRouterCall(ctx, client, addr, token, http.MethodGet, "/devices/self", 3*time.Second, &self); err != nil || self.Mesh.ServiceAnswering == nil {
		return false, false
	}
	return *self.Mesh.ServiceAnswering, true
}

// snapshotMesh records, before anything is stopped, whether the local Mesh
// Service answers and which peers answered their last hello. Any failure
// reads as "nothing to hold the new version to": it never blocks a switch.
func snapshotMesh(ctx context.Context, client *http.Client, addr, token string) meshSnapshot {
	var snap meshSnapshot
	snap.Answering, _ = localMeshAnswering(ctx, client, addr, token)
	var rows []struct {
		Name         string `json:"name"`
		Fingerprint  string `json:"fingerprint"`
		MeshURL      string `json:"mesh_url"`
		Reachability string `json:"reachability"`
	}
	if err := boundedRouterCall(ctx, client, addr, token, http.MethodGet, "/devices", 3*time.Second, &rows); err != nil {
		return snap
	}
	for _, r := range rows {
		if r.Fingerprint != "" && r.MeshURL != "" && answeredHello(r.Reachability) {
			snap.Peers = append(snap.Peers, meshPeerRef{Name: r.Name, Fingerprint: r.Fingerprint})
		}
	}
	sort.Slice(snap.Peers, func(i, j int) bool { return snap.Peers[i].Name < snap.Peers[j].Name })
	return snap
}

// meshBeforeEnv is the snapshot as the env var the exec'd mads up reads.
func meshBeforeEnv(s meshSnapshot) string {
	b, _ := json.Marshal(s)
	return envMeshBefore + "=" + string(b)
}

// readMeshBefore takes the snapshot out of the environment (ours alone: the
// services we start must not inherit it). A missing or bad one is empty.
func readMeshBefore() meshSnapshot {
	var s meshSnapshot
	_ = json.Unmarshal([]byte(os.Getenv(envMeshBefore)), &s)
	_ = os.Unsetenv(envMeshBefore)
	return s
}

// requireLocalMesh waits, up to wait, for the local Mesh Service to answer.
func requireLocalMesh(ctx context.Context, client *http.Client, addr, token string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		if ans, ok := localMeshAnswering(ctx, client, addr, token); ok && ans {
			return nil
		}
		if ctx.Err() != nil {
			return nil // stopping; not the new version's fault
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("up: the local Mesh Service did not answer within %s of the switch, though it answered before it", wait)
		}
		sleepCtx(ctx, 500*time.Millisecond)
	}
}

// helloPeers asks the Router to redial each peer at once, all together,
// within wait. It returns a warning line for each that doesn't answer.
func helloPeers(ctx context.Context, client *http.Client, addr, token string, peers []meshPeerRef, wait time.Duration) []string {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var mu sync.Mutex
	var warns []string
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out struct {
				Reachability string `json:"reachability"`
			}
			err := boundedRouterCall(ctx, client, addr, token, http.MethodPost, "/devices/"+url.PathEscape(p.Fingerprint)+"/redial", wait, &out)
			var why string
			switch {
			case err != nil && ctx.Err() != nil:
				why = "no answer in time"
			case err != nil:
				why = "the Router couldn't ask it"
			case !answeredHello(out.Reachability):
				why = strings.ReplaceAll(out.Reachability, "_", " ")
			default:
				return
			}
			mu.Lock()
			warns = append(warns, fmt.Sprintf("%s did not answer a hello after the switch (%s)", p.Name, why))
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Strings(warns)
	return warns
}
