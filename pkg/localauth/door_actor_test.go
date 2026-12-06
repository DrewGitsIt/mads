package localauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A session-scoped token's request reaches the handler carrying the
// token's own actor, whatever X-Mads-Actor the caller sent: services
// downstream (services/data's task attribution) trust that header.
func TestDoorStampsTheScopedTokensActorOverTheCallers(t *testing.T) {
	f := newDoorFixture(t)
	tok, err := f.reg.Mint("ses_a")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	door := NewDoor(DoorOptions{
		Name: "test", Store: f.store, Scoped: f.reg,
		Classify:     func(*http.Request) string { return "GET /sessions/{id}/orchestrate/subjects" },
		ScopedRoutes: []string{"GET /sessions/{id}/orchestrate/subjects"},
	})
	h := door.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("X-Mads-Actor")
	}))
	r := httptest.NewRequest("GET", "/sessions/ses_a/orchestrate/subjects", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("X-Mads-Actor", "session-ses_b")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if len(got) != 1 || got[0] != "session-ses_a" {
		t.Fatalf("X-Mads-Actor downstream = %q, want [session-ses_a]", got)
	}
}

// Rotation ends an open stream at once, through Store.OnRotate, not at the
// next periodic re-check: WatchEvery here is longer than the test.
func TestDoorEndsStreamsAtOnceOnRotation(t *testing.T) {
	home := t.TempDir()
	store, err := LoadOrCreate(home)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{}, 1)
	door := NewDoor(DoorOptions{
		Name: "test", Store: store, Scoped: NewRegistry(),
		Classify:   func(*http.Request) string { return "GET /events" },
		WatchEvery: time.Hour,
	})
	srv := httptest.NewServer(door.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		ended <- struct{}{}
	})))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/events", nil)
	bearer(store.Token())(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open: %v %v", resp, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := Rotate(home); err != nil {
		t.Fatal(err)
	}
	store.Token() // the store notices the rotation and fires OnRotate
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream outlived the rotated install token")
	}
}
