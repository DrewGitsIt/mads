package mesh

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/pkg/meshnet"
)

// feed is a scripted event log served as an SSE stream the way the
// Router's GET /events serves one (id:/event:/data:, resumed strictly
// after ?since=): the local API's stand-in, or a fake peer's /events.
type feed struct {
	mu      sync.Mutex
	log     []contracts.Envelope
	changed chan struct{}
	opens   []string // RawQuery of every stream opened
	open    int      // streams open now
	// refuse answers every stream with this status and code instead.
	refuse     int
	refuseCode string
	// drop ends every open stream once (a peer's connection dropping).
	drop chan struct{}
}

func newFeed() *feed { return &feed{changed: make(chan struct{}), drop: make(chan struct{})} }

func (f *feed) append(typ string, n int) {
	f.mu.Lock()
	for range n {
		seq := int64(len(f.log) + 1)
		f.log = append(f.log, contracts.Envelope{Seq: seq, Type: contracts.EventType(typ), SessionID: "ses_" + strconv.FormatInt(seq, 10), Payload: json.RawMessage(`{"n":` + strconv.FormatInt(seq, 10) + `}`)})
	}
	close(f.changed)
	f.changed = make(chan struct{})
	f.mu.Unlock()
}

func (f *feed) dropStreams() {
	f.mu.Lock()
	close(f.drop)
	f.drop = make(chan struct{})
	f.mu.Unlock()
}

func (f *feed) opened() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.opens...)
}

func (f *feed) openNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *feed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.opens = append(f.opens, r.URL.RawQuery)
	refuse, code := f.refuse, f.refuseCode
	f.mu.Unlock()
	if refuse != 0 {
		writeError(w, refuse, code, "refused")
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	f.mu.Lock()
	f.open++
	// The drop this stream answers to: taken once, so a drop is never
	// missed between two batches.
	drop := f.drop
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.open--
		f.mu.Unlock()
	}()
	for {
		// A drop first, so a stream that wakes to both a drop and the append
		// that followed it (select picks at random among ready cases) still
		// ends before it sends that append: a dropped stream never delivers
		// what came after its drop.
		select {
		case <-drop:
			return
		default:
		}
		f.mu.Lock()
		// The log's seqs are 1..n, so what follows since starts at index since.
		var batch []contracts.Envelope
		if int(since) < len(f.log) {
			batch = append(batch, f.log[since:]...)
		}
		changed := f.changed
		f.mu.Unlock()
		for _, e := range batch {
			data, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			since = e.Seq
		}
		select {
		case <-r.Context().Done():
			return
		case <-drop:
			return
		case <-changed:
		}
	}
}

// lanePeer is a fake peer whose /events is f.
func lanePeer(t *testing.T, h *harness, name string, f *feed) *fakePeer {
	t.Helper()
	p := newFakePeer(t, name)
	h.addPeer(t, p)
	p.mu.Lock()
	p.answer = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			f.serve(w, r)
			return
		}
		if r.URL.Path == "/mesh/hello" {
			p.mu.Lock()
			hello := p.hello
			p.mu.Unlock()
			writeJSON(w, http.StatusOK, hello)
			return
		}
		http.NotFound(w, r)
	}
	p.mu.Unlock()
	return p
}

// laneServer is h's Manager in front of a local API whose GET /events is
// local.
func laneServer(t *testing.T, h *harness, local *feed) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h.mgr.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			local.serve(w, r)
			return
		}
		h.local.ServeHTTP(w, r)
	})))
	t.Cleanup(srv.Close)
	return srv
}

func fastLanes(t *testing.T) {
	t.Helper()
	minB, maxB, healthy := laneBackoffMin, laneBackoffMax, laneHealthyAfter
	laneBackoffMin, laneBackoffMax, laneHealthyAfter = 10*time.Millisecond, 50*time.Millisecond, time.Hour
	t.Cleanup(func() { laneBackoffMin, laneBackoffMax, laneHealthyAfter = minB, maxB, healthy })
}

type sseFrame struct {
	id    string // "" when the frame has no id: line
	hasID bool
	event string
	data  string
	lines int
}

// stream opens url as the UI's EventSource would and sends its frames on
// the returned channel until ctx ends or the stream does (then it closes).
func stream(t *testing.T, ctx context.Context, u string, header http.Header) (*http.Response, <-chan sseFrame) {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Accept", "text/event-stream")
	for k, vs := range header {
		req.Header[k] = vs
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan sseFrame, 4096)
	go func() {
		defer close(ch)
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		var fr sseFrame
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				ch <- fr
				fr = sseFrame{}
				continue
			}
			fr.lines++
			k, v, _ := strings.Cut(line, ": ")
			switch k {
			case "id":
				fr.id, fr.hasID = v, true
			case "event":
				fr.event = v
			case "data":
				fr.data = v
			default:
				fr.event = "MALFORMED:" + line
			}
		}
	}()
	return resp, ch
}

// collect reads frames until done says it has enough, or fails after 15 s
// (the race detector slows a burst down a lot).
func collect(t *testing.T, ch <-chan sseFrame, done func([]sseFrame) bool) []sseFrame {
	t.Helper()
	var got []sseFrame
	timeout := time.After(15 * time.Second)
	for !done(got) {
		select {
		case fr, ok := <-ch:
			if !ok {
				t.Fatalf("stream ended after %d frames: %+v", len(got), got)
			}
			got = append(got, fr)
		case <-timeout:
			t.Fatalf("timed out after %d frames: %+v", len(got), got)
		}
	}
	return got
}

type laneFrameData struct {
	Peer     string             `json:"peer"`
	State    string             `json:"state"`
	Code     string             `json:"code"`
	Envelope contracts.Envelope `json:"envelope"`
}

func decodeLane(t *testing.T, fr sseFrame) laneFrameData {
	t.Helper()
	var d laneFrameData
	if err := json.Unmarshal([]byte(fr.data), &d); err != nil {
		t.Fatalf("lane frame %q: %v", fr.data, err)
	}
	return d
}

// laneSeqs is each peer's forwarded seqs, and each peer's status states.
func laneSeqs(t *testing.T, frames []sseFrame) (map[string][]int64, map[string][]string) {
	t.Helper()
	seqs, states := map[string][]int64{}, map[string][]string{}
	for _, fr := range frames {
		switch fr.event {
		case laneEventFrame:
			d := decodeLane(t, fr)
			seqs[d.Peer] = append(seqs[d.Peer], d.Envelope.Seq)
		case laneStatusFrame:
			d := decodeLane(t, fr)
			states[d.Peer] = append(states[d.Peer], d.State+":"+d.Code)
		}
	}
	return seqs, states
}

func countLocal(frames []sseFrame) int {
	n := 0
	for _, fr := range frames {
		if fr.hasID {
			n++
		}
	}
	return n
}

func lanesURL(base string, peers string) string {
	q := url.Values{"types": {"session.agent_state"}, "since": {"0"}, "peers": {peers}, "peer_types": {"session.agent_state,session.delegate_changed"}}
	return base + "/events?" + q.Encode()
}

func waitLanesGone(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for activeLanes.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d lane goroutines still running", activeLanes.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Without peers= the request is the Router's own stream, untouched: the
// same query reaches the local API and the same bytes come back.
func TestLanesNoPeersParamIsUntouched(t *testing.T) {
	h := newHarness(t)
	thinkpad := newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	local := newFeed()
	local.append("session.agent_state", 3)
	srv := laneServer(t, h, local)
	direct := httptest.NewServer(http.HandlerFunc(local.serve))
	t.Cleanup(direct.Close)

	read := func(base, rawQuery string) (http.Header, string) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events?"+rawQuery, nil)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var b strings.Builder
		br := bufio.NewReader(resp.Body)
		for strings.Count(b.String(), "\n\n") < 3 {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("%s: %v after %q", base, err, b.String())
			}
			b.WriteString(line)
		}
		return resp.Header, b.String()
	}
	for _, rawQuery := range []string{
		"types=session.agent_state&since=0",
		// peer_types on its own is no lane: passed through as it came.
		"since=0&peer_types=session.agent_state&types=session.agent_state",
	} {
		wantHeader, want := read(direct.URL, rawQuery)
		gotHeader, got := read(srv.URL, rawQuery)
		if got != want {
			t.Errorf("%s: wire differs:\n got %q\nwant %q", rawQuery, got, want)
		}
		for _, k := range []string{"Content-Type", "Cache-Control"} {
			if gotHeader.Get(k) != wantHeader.Get(k) {
				t.Errorf("%s: %s %q, want %q", rawQuery, k, gotHeader.Get(k), wantHeader.Get(k))
			}
		}
		if opens := local.opened(); opens[len(opens)-1] != rawQuery {
			t.Errorf("local API saw %q, want %q", opens[len(opens)-1], rawQuery)
		}
	}
	if n := len(thinkpad.opened()); n != 0 {
		t.Fatalf("a peer was opened without peers=: %d", n)
	}
	if n := activeLanes.Load(); n != 0 {
		t.Fatalf("%d lanes running", n)
	}
}

// Two lanes and the local stream on one response: local frames as ever
// (id:, their own type), each peer's re-framed with no id:, from its own
// seq, filtered by peer_types.
func TestLanesMergeLocalAndTwoPeers(t *testing.T) {
	h := newHarness(t)
	thinkpad, mac := newFeed(), newFeed()
	thinkpad.append("session.agent_state", 2)
	mac.append("session.agent_state", 7)
	lanePeer(t, h, "thinkpad", thinkpad)
	lanePeer(t, h, "alexs-mac", mac)
	local := newFeed()
	local.append("session.agent_state", 2)
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0,"+url.PathEscape("alexs-mac")+":5"), nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	frames := collect(t, ch, func(got []sseFrame) bool {
		seqs, _ := laneSeqs(t, got)
		return countLocal(got) == 2 && len(seqs["thinkpad"]) == 2 && len(seqs["alexs-mac"]) == 2
	})
	seqs, states := laneSeqs(t, frames)
	if fmt.Sprint(seqs["thinkpad"]) != "[1 2]" || fmt.Sprint(seqs["alexs-mac"]) != "[6 7]" {
		t.Fatalf("lane seqs %v", seqs)
	}
	if fmt.Sprint(states["thinkpad"]) != "[live:]" || fmt.Sprint(states["alexs-mac"]) != "[live:]" {
		t.Fatalf("lane states %v", states)
	}
	for _, fr := range frames {
		switch {
		case fr.hasID:
			if fr.event != "session.agent_state" || fr.lines != 3 {
				t.Errorf("local frame %+v", fr)
			}
		case fr.event == laneEventFrame || fr.event == laneStatusFrame:
			if fr.lines != 2 {
				t.Errorf("lane frame %+v", fr)
			}
		default:
			t.Errorf("stray frame %+v", fr)
		}
	}
	// More on every log keeps flowing.
	local.append("session.agent_state", 1)
	mac.append("session.agent_state", 1)
	more := collect(t, ch, func(got []sseFrame) bool {
		seqs, _ := laneSeqs(t, got)
		return countLocal(got) == 1 && len(seqs["alexs-mac"]) == 1
	})
	if s, _ := laneSeqs(t, more); fmt.Sprint(s["alexs-mac"]) != "[8]" {
		t.Fatalf("%v", s)
	}

	// The local API got the request without the lane params; each peer its
	// own since and peer_types as its types.
	if q, _ := url.ParseQuery(local.opened()[0]); q.Has("peers") || q.Has("peer_types") || q.Get("types") != "session.agent_state" {
		t.Fatalf("local saw %v", q)
	}
	if q, _ := url.ParseQuery(mac.opened()[0]); q.Get("since") != "5" || q.Get("types") != "session.agent_state,session.delegate_changed" {
		t.Fatalf("alexs-mac saw %v", q)
	}
}

// A lane whose stream drops resumes from the last seq it forwarded: no
// gap, no repeat, a reconnecting then live; the local stream never notices.
func TestLaneResumesAfterADrop(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	thinkpad := newFeed()
	thinkpad.append("session.agent_state", 3)
	lanePeer(t, h, "thinkpad", thinkpad)
	local := newFeed()
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0"), nil)
	first := collect(t, ch, func(got []sseFrame) bool { s, _ := laneSeqs(t, got); return len(s["thinkpad"]) == 3 })

	thinkpad.dropStreams()
	thinkpad.append("session.agent_state", 2)
	local.append("session.agent_state", 1)
	second := collect(t, ch, func(got []sseFrame) bool {
		s, _ := laneSeqs(t, got)
		return len(s["thinkpad"]) == 2 && countLocal(got) == 1
	})
	seqs, states := laneSeqs(t, append(first, second...))
	if fmt.Sprint(seqs["thinkpad"]) != "[1 2 3 4 5]" {
		t.Fatalf("seqs %v", seqs)
	}
	if fmt.Sprint(states["thinkpad"]) != "[live: reconnecting:stream_ended live:]" {
		t.Fatalf("states %v", states)
	}
	opens := thinkpad.opened()
	if len(opens) != 2 {
		t.Fatalf("opens %v", opens)
	}
	if q, _ := url.ParseQuery(opens[1]); q.Get("since") != "3" {
		t.Fatalf("resumed with %v", q)
	}
	if n := len(local.opened()); n != 1 {
		t.Fatalf("local stream reopened: %d", n)
	}
}

// A lane waiting out its backoff retries as soon as its device settles
// connected, not when the wait ends (docs/MESH-MODE-DESIGN.md,
// "Reachability").
func TestLaneRetriesWhenItsDeviceComesBack(t *testing.T) {
	fastLanes(t)
	// Longer than collect waits, so only the device coming back can
	// reopen it in time; short enough that the test's server, which waits
	// for the lane, still closes if it doesn't.
	laneBackoffMin, laneBackoffMax = 30*time.Second, 30*time.Second
	h := newHarness(t)
	thinkpad := newFeed()
	thinkpad.append("session.agent_state", 1)
	lanePeer(t, h, "thinkpad", thinkpad)
	p, _ := h.mgr.peer("thinkpad")
	srv := laneServer(t, h, newFeed())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0"), nil)
	collect(t, ch, func(got []sseFrame) bool { s, _ := laneSeqs(t, got); return len(s["thinkpad"]) == 1 })

	timeout := Probe{State: contracts.PeerUnreachable, Reason: "no address answered"}
	h.mgr.observe(ctx, p.ID, timeout)
	h.mgr.observe(ctx, p.ID, timeout)
	thinkpad.dropStreams()
	collect(t, ch, func(got []sseFrame) bool {
		_, states := laneSeqs(t, got)
		return slices.Contains(states["thinkpad"], "reconnecting:stream_ended")
	})
	thinkpad.append("session.agent_state", 1)
	h.mgr.observe(ctx, p.ID, Probe{State: contracts.PeerConnected})
	collect(t, ch, func(got []sseFrame) bool { s, _ := laneSeqs(t, got); return len(s["thinkpad"]) == 1 })
	if n := len(thinkpad.opened()); n != 2 {
		t.Fatalf("opens = %d", n)
	}
}

// One lane refused, two that can't be followed, one unregistered, one
// whose device is down: each says so (the down one keeps retrying), while
// the local stream and the healthy lane keep flowing. A refusal and an
// unavailable lane are asked once, never again.
func TestOneLaneFailingLeavesTheRest(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	refusing, old, older, healthy, down := newFeed(), newFeed(), newFeed(), newFeed(), newFeed()
	refusing.refuse, refusing.refuseCode = http.StatusForbidden, "no_access"
	old.refuse, old.refuseCode = http.StatusForbidden, "not_exposed"
	older.refuse, older.refuseCode = http.StatusNotFound, "not_found"
	lanePeer(t, h, "refusing", refusing)
	lanePeer(t, h, "old", old)
	lanePeer(t, h, "older", older)
	lanePeer(t, h, "healthy", healthy)
	gone := lanePeer(t, h, "down", down)
	gone.Close()
	local := newFeed()
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "refusing:0,old:0,older:0,nobody:0,down:0,healthy:0"), nil)
	frames := collect(t, ch, func(got []sseFrame) bool {
		_, st := laneSeqs(t, got)
		return len(st["refusing"]) > 0 && len(st["old"]) > 0 && len(st["older"]) > 0 && len(st["nobody"]) > 0 &&
			len(st["down"]) > 0 && len(st["healthy"]) > 0
	})
	_, states := laneSeqs(t, frames)
	for peer, want := range map[string]string{
		"refusing": "[refused:no_access]",
		"old":      "[unavailable:not_exposed]",
		"older":    "[unavailable:not_found]",
		"nobody":   "[unavailable:peer_not_found]",
		"healthy":  "[live:]",
	} {
		if got := fmt.Sprint(states[peer]); got != want {
			t.Errorf("%s: %s, want %s", peer, got, want)
		}
	}
	if got := states["down"]; len(got) != 1 || !strings.HasPrefix(got[0], "reconnecting:peer_") {
		t.Errorf("down: %v", got)
	}

	for range 3 {
		local.append("session.agent_state", 1)
		healthy.append("session.agent_state", 1)
	}
	more := collect(t, ch, func(got []sseFrame) bool {
		s, _ := laneSeqs(t, got)
		return countLocal(got) == 3 && len(s["healthy"]) == 3
	})
	// The down device is retried (quietly: one reconnecting said), the rest
	// were asked once.
	time.Sleep(200 * time.Millisecond)
	for name, f := range map[string]*feed{"refusing": refusing, "old": old, "older": older} {
		if n := len(f.opened()); n != 1 {
			t.Errorf("%s asked %d times", name, n)
		}
	}
	if _, st := laneSeqs(t, more); len(st["down"]) != 0 {
		t.Errorf("down said more: %v", st["down"])
	}
}

// A request a peer's Mesh Service relayed never fans out: this node's own
// stream, without the lane params.
func TestRelayedLaneRequestDoesNotFanOut(t *testing.T) {
	h := newHarness(t)
	thinkpad := newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	local := newFeed()
	local.append("session.agent_state", 1)
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0"), http.Header{contracts.MeshRelayHeader: {"alexs-mac"}})
	frames := collect(t, ch, func(got []sseFrame) bool { return countLocal(got) == 1 })
	time.Sleep(100 * time.Millisecond)
	for _, fr := range frames {
		if !fr.hasID {
			t.Fatalf("lane frame on a relayed request: %+v", fr)
		}
	}
	if q, _ := url.ParseQuery(local.opened()[0]); q.Has("peers") || q.Has("peer_types") {
		t.Fatalf("local saw %v", q)
	}
	if n := len(thinkpad.opened()); n != 0 || activeLanes.Load() != 0 {
		t.Fatalf("fanned out: %d opens, %d lanes", n, activeLanes.Load())
	}
}

// The request ending ends every lane (and its stream to the peer); so does
// the local stream ending, which ends the response as it always did.
func TestLanesEndWithTheRequest(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	thinkpad, mac := newFeed(), newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	lanePeer(t, h, "alexs-mac", mac)
	local := newFeed()
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0,alexs-mac:0"), nil)
	collect(t, ch, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st) == 2 })
	cancel()
	waitLanesGone(t)
	waitFor(t, "the peer streams to close", func() bool { return thinkpad.openNow() == 0 && mac.openNow() == 0 })

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	_, ch2 := stream(t, ctx2, lanesURL(srv.URL, "thinkpad:0,alexs-mac:0"), nil)
	collect(t, ch2, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st) == 2 })
	local.dropStreams()
	for range ch2 { // drain until the response ends
	}
	waitLanesGone(t)
	waitFor(t, "the peer streams to close", func() bool { return thinkpad.openNow() == 0 && mac.openNow() == 0 })
}

// Under a burst on every log at once, every frame arrives whole: a local
// frame is exactly id/event/data with its envelope, a lane frame exactly
// event/data, and nothing is lost or repeated.
func TestLaneFramesNeverInterleave(t *testing.T) {
	h := newHarness(t)
	thinkpad, mac := newFeed(), newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	lanePeer(t, h, "alexs-mac", mac)
	local := newFeed()
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0,alexs-mac:0"), nil)
	collect(t, ch, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st) == 2 })
	const n = 150
	var wg sync.WaitGroup
	for _, f := range []*feed{local, thinkpad, mac} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range n {
				f.append("session.agent_state", 1)
			}
		}()
	}
	wg.Wait()
	frames := collect(t, ch, func(got []sseFrame) bool {
		s, _ := laneSeqs(t, got)
		return countLocal(got) == n && len(s["thinkpad"]) == n && len(s["alexs-mac"]) == n
	})
	var localSeqs []int64
	for _, fr := range frames {
		if fr.hasID {
			var env contracts.Envelope
			if fr.lines != 3 || json.Unmarshal([]byte(fr.data), &env) != nil || strconv.FormatInt(env.Seq, 10) != fr.id {
				t.Fatalf("local frame %+v", fr)
			}
			localSeqs = append(localSeqs, env.Seq)
		} else if fr.lines != 2 || (fr.event != laneEventFrame && fr.event != laneStatusFrame) {
			t.Fatalf("lane frame %+v", fr)
		}
	}
	seqs, _ := laneSeqs(t, frames)
	for name, got := range map[string][]int64{"local": localSeqs, "thinkpad": seqs["thinkpad"], "alexs-mac": seqs["alexs-mac"]} {
		for i, s := range got {
			if s != int64(i+1) {
				t.Fatalf("%s: frame %d is seq %d", name, i, s)
			}
		}
	}
}

func TestLaneParamsAreValidated(t *testing.T) {
	h := newHarness(t)
	srv := laneServer(t, h, newFeed())
	many := make([]string, maxLanes+1)
	for i := range many {
		many[i] = fmt.Sprintf("p%d:0", i)
	}
	for name, q := range map[string]url.Values{
		"empty":         {"types": {"session.agent_state"}, "peers": {""}, "peer_types": {"session.agent_state"}},
		"no seq":        {"types": {"session.agent_state"}, "peers": {"thinkpad"}, "peer_types": {"session.agent_state"}},
		"bad seq":       {"types": {"session.agent_state"}, "peers": {"thinkpad:-1"}, "peer_types": {"session.agent_state"}},
		"bad escape":    {"types": {"session.agent_state"}, "peers": {"think%zzpad:0"}, "peer_types": {"session.agent_state"}},
		"twice":         {"types": {"session.agent_state"}, "peers": {"thinkpad:0,thinkpad:3"}, "peer_types": {"session.agent_state"}},
		"too many":      {"types": {"session.agent_state"}, "peers": {strings.Join(many, ",")}, "peer_types": {"session.agent_state"}},
		"bad type":      {"types": {"session.agent_state"}, "peers": {"thinkpad:0"}, "peer_types": {"nope"}},
		"no peer_types": {"types": {"session.agent_state"}, "peers": {"thinkpad:0"}},
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/events?"+q.Encode(), nil)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"bad_request"`) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	// An unregistered but well-formed type is accepted (it matches nothing),
	// as in types=.
	if _, _, err := parseLanes(url.Values{"peers": {"thinkpad:0"}, "peer_types": {"future.thing,session.*"}}); err != nil {
		t.Fatal(err)
	}
}

// No event type can be named like a lane frame: types are domain.name in
// [a-z0-9_], and the frames have a hyphen.
func TestLaneFramesCantCollideWithEventTypes(t *testing.T) {
	for _, frame := range []string{laneEventFrame, laneStatusFrame} {
		if eventTypeShape.MatchString(frame) || contracts.EventType(frame).Valid() {
			t.Fatalf("%s could be an event type", frame)
		}
	}
	for _, typ := range contracts.EventTypes {
		if !eventTypeShape.MatchString(string(typ)) {
			t.Fatalf("registered type %q breaks the shape lane frames rely on", typ)
		}
	}
}

// A device removed from this list mid-stream stops being followed at
// once: its lane says unavailable (peer_not_found) and its stream to the
// device ends, while the local stream and the other lane carry on.
func TestLaneStopsWhenItsPeerIsRemoved(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	thinkpad, mac := newFeed(), newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	lanePeer(t, h, "alexs-mac", mac)
	local := newFeed()
	srv := laneServer(t, h, local)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0,alexs-mac:0"), nil)
	collect(t, ch, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st) == 2 })
	if code := send(t, http.MethodDelete, srv.URL+"/peers/thinkpad", ""); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", code)
	}
	frames := collect(t, ch, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st["thinkpad"]) > 0 })
	if _, st := laneSeqs(t, frames); fmt.Sprint(st["thinkpad"]) != "[unavailable:peer_not_found]" {
		t.Fatalf("thinkpad: %v", st["thinkpad"])
	}
	waitFor(t, "thinkpad's stream to end", func() bool { return thinkpad.openNow() == 0 })
	local.append("session.agent_state", 1)
	mac.append("session.agent_state", 1)
	collect(t, ch, func(got []sseFrame) bool {
		s, _ := laneSeqs(t, got)
		return countLocal(got) == 1 && len(s["alexs-mac"]) == 1
	})
}

// A peer whose head answers but whose stream refuses the request (a type
// its build rejects: 400; 422; a redirect) stops that lane, asked once:
// the Router never loops on it.
func TestLaneStreamRejectedIsAskedOnce(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	bad, unproc, healthy := newFeed(), newFeed(), newFeed()
	bad.refuse, bad.refuseCode = http.StatusBadRequest, "validation_failed"
	unproc.refuse, unproc.refuseCode = http.StatusUnprocessableEntity, "validation_failed"
	lanePeer(t, h, "thinkpad", bad)
	lanePeer(t, h, "alexs-mac", unproc)
	lanePeer(t, h, "healthy", healthy)
	redirecting := newFakePeer(t, "redirector")
	h.addPeer(t, redirecting)
	var redirected atomic.Int32
	redirecting.mu.Lock()
	redirecting.answer = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			redirected.Add(1)
		}
		http.Redirect(w, r, "https://192.0.2.10"+r.URL.RequestURI(), http.StatusFound)
	}
	redirecting.mu.Unlock()
	srv := laneServer(t, h, newFeed())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0,alexs-mac:0,redirector:0,healthy:0"), nil)
	frames := collect(t, ch, func(got []sseFrame) bool { _, st := laneSeqs(t, got); return len(st) == 4 })
	_, st := laneSeqs(t, frames)
	for peer, want := range map[string]string{
		"thinkpad":   "[unavailable:validation_failed]",
		"alexs-mac":  "[unavailable:validation_failed]",
		"redirector": "[unavailable:peer_redirect]",
		"healthy":    "[live:]",
	} {
		if got := fmt.Sprint(st[peer]); got != want {
			t.Errorf("%s: %s, want %s", peer, got, want)
		}
	}
	time.Sleep(300 * time.Millisecond) // several backoff periods at fastLanes
	if n, m := len(bad.opened()), len(unproc.opened()); n != 1 || m != 1 {
		t.Fatalf("asked %d and %d times", n, m)
	}
	if n := redirected.Load(); n != 1 {
		t.Fatalf("redirector asked %d times", n)
	}
}

// A peer that ignores its types filter can't push other types down the
// lane; what it skipped still moves the lane's cursor.
func TestLaneAppliesPeerTypesItself(t *testing.T) {
	fastLanes(t)
	h := newHarness(t)
	thinkpad := newFeed() // serves every type, whatever ?types= says
	thinkpad.append("session.agent_state", 1)
	thinkpad.append("session.created", 2)
	thinkpad.append("session.delegate_changed", 1)
	lanePeer(t, h, "thinkpad", thinkpad)
	srv := laneServer(t, h, newFeed())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ch := stream(t, ctx, lanesURL(srv.URL, "thinkpad:0"), nil)
	frames := collect(t, ch, func(got []sseFrame) bool { s, _ := laneSeqs(t, got); return len(s["thinkpad"]) == 2 })
	if s, _ := laneSeqs(t, frames); fmt.Sprint(s["thinkpad"]) != "[1 4]" {
		t.Fatalf("forwarded %v", s)
	}
	thinkpad.append("session.created", 1)
	time.Sleep(200 * time.Millisecond) // seq 5 reaches the lane, and is skipped
	thinkpad.dropStreams()
	thinkpad.append("session.agent_state", 1)
	more := collect(t, ch, func(got []sseFrame) bool { s, _ := laneSeqs(t, got); return len(s["thinkpad"]) == 1 })
	if s, _ := laneSeqs(t, more); fmt.Sprint(s["thinkpad"]) != "[6]" {
		t.Fatalf("after the drop %v", s)
	}
	if q, _ := url.ParseQuery(thinkpad.opened()[1]); q.Get("since") != "5" {
		t.Fatalf("resumed from %v", q)
	}
}

// A key that isn't pinned, or a device answering with another key, stops
// the lane: retrying every 30 s can't fix it. Being offline is retried.
func TestLaneDialFailureStopsOnKeyProblems(t *testing.T) {
	p := contracts.Peer{Name: "thinkpad"}
	pin := &devicekey.PinError{}
	for name, tc := range map[string]struct {
		err  error
		stop bool
		code string
	}{
		"unpaired":     {errUnpaired, true, "peer_unpaired"},
		"pin mismatch": {fmt.Errorf("dial: %w", pin), true, "peer_pin_mismatch"},
		"raced, all another key": {&meshnet.RaceError{Err: errors.New("no candidate"), Attempts: []meshnet.Attempt{
			{Started: true, Err: pin}, {Started: false}}}, true, "peer_pin_mismatch"},
		"raced, one offline": {&meshnet.RaceError{Err: errors.New("no candidate"), Attempts: []meshnet.Attempt{
			{Started: true, Err: pin}, {Started: true, Err: errors.New("connection refused")}}}, false, ""},
		"offline": {errors.New("connection refused"), false, ""},
	} {
		got := laneDialFailure(p, tc.err)
		if got.stop != tc.stop || (tc.stop && (got.code != tc.code || got.state != laneUnavailable)) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A Reload that lands between an attempt taking its signal and looking up
// its peer is still seen: the attempt ends, rather than follow a peer
// that's gone.
func TestLaneSeesAReloadBeforeItsLookup(t *testing.T) {
	h := newHarness(t)
	thinkpad := newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	// The attempt's signal is taken, then the row changes (here: what this
	// attempt holds no longer matches it) and Reload lands, all before the
	// attempt starts watching.
	reload := h.mgr.reloads()
	p, ok := h.mgr.peer("thinkpad")
	if !ok {
		t.Fatal("no peer")
	}
	// Still dialable (the same address and key), so only the reload can
	// end it; but its row is gone.
	p.ID = "per_gone"
	if err := h.mgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := &laneStream{ResponseWriter: httptest.NewRecorder(), sse: true, wrote: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan laneOutcome, 1)
	go func() {
		done <- h.mgr.followLane(ctx, out, p, reload, "thinkpad", "session.agent_state", new(int64), func(string, string) bool { return true })
	}()
	select {
	case res := <-done:
		if !res.moved {
			t.Fatalf("%+v", res)
		}
	case <-ctx.Done():
		t.Fatal("the attempt never noticed the reload")
	}
}

// A panic in the local chain (http.ErrAbortHandler) still waits out every
// lane before the handler unwinds: none writes to a returned response.
func TestLanesEndWhenTheLocalChainPanics(t *testing.T) {
	h := newHarness(t)
	thinkpad := newFeed()
	lanePeer(t, h, "thinkpad", thinkpad)
	started := make(chan struct{})
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		waitFor(t, "the lane to open", func() bool { return thinkpad.openNow() == 1 })
		close(started)
		panic(http.ErrAbortHandler)
	})
	req := httptest.NewRequest(http.MethodGet, lanesURL("", "thinkpad:0"), nil)
	req.Header.Set("Accept", "text/event-stream")
	func() {
		defer func() { _ = recover() }()
		h.mgr.Handler(local).ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-started
	if n := activeLanes.Load(); n != 0 {
		t.Fatalf("%d lanes still running after the handler unwound", n)
	}
}
