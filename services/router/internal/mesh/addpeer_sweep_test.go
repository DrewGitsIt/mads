package mesh

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A device being added is dialled and probed before its row exists, so
// its key isn't among the peers' yet. A connection sweep (a Reload, the
// upgrade tick) landing in that window must not close the probe's
// connection: adding a device would fail with "use of closed network
// connection". Once the probe is over, the sweep owns the connection
// again.
func TestSweepSparesAPeerBeingProbed(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	inHello, release := make(chan struct{}), make(chan struct{})
	p.mu.Lock()
	p.answer = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/mesh/hello") {
			select {
			case inHello <- struct{}{}:
			default:
			}
			<-release
		}
		p.mu.Lock()
		hello := p.hello
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, hello)
	}
	p.mu.Unlock()

	done := make(chan contractsAdd, 1)
	go func() {
		resp, err := http.Post(h.srv.URL+"/peers", "application/json", strings.NewReader(`{"mesh_url":"`+p.URL+`","fingerprint":"`+p.fp+`"}`))
		if err != nil {
			done <- contractsAdd{err: err}
			return
		}
		_ = resp.Body.Close()
		done <- contractsAdd{code: resp.StatusCode}
	}()
	select {
	case <-inHello:
	case <-time.After(10 * time.Second):
		t.Fatal("the probe never reached the peer")
	}
	// The sweep, as a Reload or the upgrade tick runs it: no peer has this key.
	h.mgr.dropConns(nil, nil)
	close(release)
	select {
	case r := <-done:
		if r.err != nil || r.code != http.StatusCreated {
			t.Fatalf("POST /peers during a sweep: %d %v, want 201", r.code, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("POST /peers never answered")
	}
}

type contractsAdd struct {
	code int
	err  error
}

// The protection ends with the probe: a connection to a key no peer has
// is closed by the next sweep, as before.
func TestSweepClosesAnUnknownPeersConnectionAfterTheProbe(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	row := *p.row("pop-os")
	row.ID = "per_probe"
	if got := h.mgr.ProbePeer(t.Context(), row); got.Status != http.StatusOK {
		t.Fatalf("probe: %+v", got)
	}
	h.mgr.connsMu.Lock()
	before := len(h.mgr.conns)
	h.mgr.connsMu.Unlock()
	if before == 0 {
		t.Fatal("the probe left no pooled connection")
	}
	h.mgr.dropConns(nil, nil)
	h.mgr.connsMu.Lock()
	after, paths := len(h.mgr.conns), len(h.mgr.paths)
	h.mgr.connsMu.Unlock()
	if after != 0 || paths != 0 {
		t.Fatalf("after the sweep: %d conns, %d paths, want none", after, paths)
	}
}
