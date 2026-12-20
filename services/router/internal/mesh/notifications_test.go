package mesh

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// noteFeed is a fake peer's GET /notifications/stream: a show for every
// outstanding notification on connect, then synced, then live frames.
type noteFeed struct {
	mu          sync.Mutex
	outstanding []string // ids, in show order
	subs        map[chan string]struct{}
	opens, open int
	refuse      int
	drop        chan struct{}
}

func newNoteFeed() *noteFeed {
	return &noteFeed{subs: map[chan string]struct{}{}, drop: make(chan struct{})}
}

func noteLine(typ, id string) string {
	return fmt.Sprintf(`{"type":%q,"id":%q,"session_id":"s_%s","host":"their-name"}`, typ, id, id)
}

func (f *noteFeed) show(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outstanding = append(f.outstanding, id)
	f.broadcastLocked(noteLine("show", id))
}

func (f *noteFeed) clear(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outstanding = slices.DeleteFunc(f.outstanding, func(o string) bool { return o == id })
	f.broadcastLocked(noteLine("clear", id))
}

func (f *noteFeed) broadcastLocked(line string) {
	for ch := range f.subs {
		ch <- line
	}
}

func (f *noteFeed) dropStreams() {
	f.mu.Lock()
	close(f.drop)
	f.drop = make(chan struct{})
	f.mu.Unlock()
}

func (f *noteFeed) counts() (opens, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opens, f.open
}

func (f *noteFeed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.opens++
	refuse := f.refuse
	f.mu.Unlock()
	if refuse != 0 {
		writeError(w, refuse, "refused", "refused")
		return
	}
	if r.Header.Get("Accept") != "text/event-stream" {
		http.Error(w, "accept", http.StatusNotAcceptable)
		return
	}
	ch := make(chan string, 64)
	f.mu.Lock()
	f.open++
	f.subs[ch] = struct{}{}
	drop := f.drop
	replay := slices.Clone(f.outstanding)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.open--
		delete(f.subs, ch)
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	write := func(line string) bool {
		_, err := fmt.Fprintf(w, "data: %s\n\n", line)
		w.(http.Flusher).Flush()
		return err == nil
	}
	for _, id := range replay {
		if !write(noteLine("show", id)) {
			return
		}
	}
	if !write(`{"type":"synced"}`) {
		return
	}
	for {
		select {
		case line := <-ch:
			if !write(line) {
				return
			}
		case <-drop:
			return
		case <-r.Context().Done():
			return
		}
	}
}

func notePeer(t *testing.T, h *harness, name string, f *noteFeed) *fakePeer {
	t.Helper()
	p := newFakePeer(t, name)
	// Before the peer's server closes (cleanups run last in, first out): it
	// waits for the open stream.
	t.Cleanup(h.mgr.stopNoteFollowers)
	p.mu.Lock()
	p.answer = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/notifications/stream":
			f.serve(w, r)
		case "/mesh/hello":
			p.mu.Lock()
			hello := p.hello
			p.mu.Unlock()
			writeJSON(w, http.StatusOK, hello)
		default:
			http.NotFound(w, r)
		}
	}
	p.mu.Unlock()
	return p
}

// recSink records what the followers hand it, in order.
type recSink struct {
	mu     sync.Mutex
	events []string
}

func (s *recSink) add(e string) { s.mu.Lock(); s.events = append(s.events, e); s.mu.Unlock() }

func (s *recSink) RemoteConnected(peer string) { s.add("connected:" + peer) }
func (s *recSink) PublishRemote(peer, host string, frame []byte) {
	s.add("frame:" + peer + ":" + host + ":" + string(frame))
}
func (s *recSink) ClearRemote(peer string) { s.add("clear:" + peer) }

func (s *recSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *recSink) has(part string) bool {
	for _, e := range s.got() {
		if strings.Contains(e, part) {
			return true
		}
	}
	return false
}

func (s *recSink) count(prefix string) int {
	n := 0
	for _, e := range s.got() {
		if strings.HasPrefix(e, prefix) {
			n++
		}
	}
	return n
}

// noteHarness is a harness whose Manager follows notifications into a sink;
// its followers are all gone when the test ends.
func noteHarness(t *testing.T, sink NotificationSink) *harness {
	t.Helper()
	fastLanes(t)
	h := newHarness(t)
	h.mgr.opts.Notifications = sink
	t.Cleanup(func() {
		h.mgr.stopNoteFollowers()
		waitNoteFollowersGone(t)
	})
	return h
}

func waitNoteFollowersGone(t *testing.T) {
	t.Helper()
	waitFor(t, "notification followers to stop", func() bool { return activeNoteFollowers.Load() == 0 })
}

func TestNotesFollowerRepublishesShowsAndClears(t *testing.T) {
	sink := &recSink{}
	h := noteHarness(t, sink)
	feed := newNoteFeed()
	feed.show("a")
	h.addPeer(t, notePeer(t, h, "thinkpad", feed))
	p, _ := h.mgr.peer("thinkpad")

	waitFor(t, "the replay", func() bool { return sink.has(`"type":"synced"`) })
	feed.show("b")
	feed.clear("a")
	waitFor(t, "the live frames", func() bool { return sink.has(noteLine("clear", "a")) })
	want := []string{
		"connected:" + p.ID,
		"frame:" + p.ID + ":thinkpad:" + noteLine("show", "a"),
		"frame:" + p.ID + ":thinkpad:" + `{"type":"synced"}`,
		"frame:" + p.ID + ":thinkpad:" + noteLine("show", "b"),
		"frame:" + p.ID + ":thinkpad:" + noteLine("clear", "a"),
	}
	if got := sink.got(); !slices.Equal(got, want) {
		t.Fatalf("sink got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n := activeNoteFollowers.Load(); n != 1 {
		t.Fatalf("followers = %d, want one per viewed peer", n)
	}
}

// A dropped stream is reopened and replays what is outstanding then: the
// sink is told it is a new connection, and sees the replay then synced.
func TestNotesFollowerReconnectsAndReplays(t *testing.T) {
	sink := &recSink{}
	h := noteHarness(t, sink)
	feed := newNoteFeed()
	feed.show("a")
	feed.show("b")
	h.addPeer(t, notePeer(t, h, "thinkpad", feed))
	waitFor(t, "the first sync", func() bool { return sink.count("frame:") == 3 })

	feed.dropStreams()
	feed.clear("b") // while away
	waitFor(t, "the second connection", func() bool { return sink.count("connected:") == 2 })
	waitFor(t, "the second sync", func() bool { return sink.count("frame:") == 5 })
	got := sink.got()
	second := got[4:] // after the first connection's connected, two shows and synced
	if len(second) != 3 || second[0][:10] != "connected:" || !strings.Contains(second[1], noteLine("show", "a")) || !strings.Contains(second[2], `synced`) {
		t.Fatalf("second connection = %v", second)
	}
	if strings.Contains(strings.Join(second, "\n"), noteLine("show", "b")) {
		t.Fatalf("the replay carried a cleared notification: %v", second)
	}
}

func TestNotesFollowerStopsAndClearsWhenPeerRemoved(t *testing.T) {
	sink := &recSink{}
	h := noteHarness(t, sink)
	feed := newNoteFeed()
	feed.show("a")
	h.addPeer(t, notePeer(t, h, "thinkpad", feed))
	p, _ := h.mgr.peer("thinkpad")
	waitFor(t, "the replay", func() bool { return sink.has("synced") })

	if code := send(t, http.MethodDelete, h.srv.URL+"/peers/thinkpad", ""); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", code)
	}
	waitFor(t, "the clear", func() bool { return sink.has("clear:" + p.ID) })
	waitNoteFollowersGone(t)
	waitFor(t, "the stream to end", func() bool { _, open := feed.counts(); return open == 0 })
	if len(h.mgr.noteFollowers) != 0 {
		t.Fatalf("followers kept: %v", h.mgr.noteFollowers)
	}
}

func TestNotesHeldOffPeerIsNotFollowed(t *testing.T) {
	sink := &recSink{}
	h := noteHarness(t, sink)
	feed := newNoteFeed()
	p := notePeer(t, h, "thinkpad", feed)
	h.mgr.mu.Lock()
	h.mgr.approvedAt[p.fp] = h.clk.Now()
	h.mgr.mu.Unlock()
	h.addPeer(t, p)

	time.Sleep(300 * time.Millisecond) // many backoffs at fastLanes' pace
	if opens, _ := feed.counts(); opens != 0 {
		t.Fatalf("a held-off peer was dialled %d times", opens)
	}
	h.clk.Add(pairGuard)
	waitFor(t, "the follow once it is let off", func() bool { return sink.has("synced") })
}

func TestNotesNilSinkFollowsNothing(t *testing.T) {
	h := newHarness(t)
	feed := newNoteFeed()
	h.addPeer(t, notePeer(t, h, "thinkpad", feed))
	time.Sleep(200 * time.Millisecond)
	if opens, _ := feed.counts(); opens != 0 || activeNoteFollowers.Load() != 0 {
		t.Fatalf("opens %d, followers %d", opens, activeNoteFollowers.Load())
	}
}

// A peer that refuses the stream is asked once, not on a loop.
func TestNotesRefusedPeerIsAskedOnce(t *testing.T) {
	sink := &recSink{}
	h := noteHarness(t, sink)
	feed := newNoteFeed()
	feed.refuse = http.StatusForbidden
	h.addPeer(t, notePeer(t, h, "thinkpad", feed))
	waitFor(t, "the first ask", func() bool { o, _ := feed.counts(); return o == 1 })
	time.Sleep(200 * time.Millisecond)
	if o, _ := feed.counts(); o != 1 {
		t.Fatalf("asked %d times", o)
	}
	// Seen coming back: asked again.
	p, _ := h.mgr.peer("thinkpad")
	timeout := Probe{State: "unreachable", Reason: "no address answered"}
	h.mgr.observe(context.Background(), p.ID, timeout)
	h.mgr.observe(context.Background(), p.ID, timeout)
	feed.mu.Lock()
	feed.refuse = 0
	feed.mu.Unlock()
	h.mgr.observe(context.Background(), p.ID, Probe{State: "connected"})
	waitFor(t, "the retry", func() bool { return sink.has("synced") })
}
