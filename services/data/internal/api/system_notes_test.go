package api

import (
	"net/http"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// POST /sessions/{id}/system-notes queues a held update from a system
// sender; it lists with the session's held updates and drains on its own
// route.
func TestSystemNotesRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	sess := mkSessionAPI(t, srv, "target")
	path := "/sessions/" + sess.ID + "/system-notes"

	var note contracts.SystemNote
	if resp := doJSON(t, srv, "POST", path, contracts.SystemNote{Source: "mads-system-footprint", Text: "tidied"}, &note); resp.StatusCode != http.StatusCreated || note.ID == 0 {
		t.Fatalf("queue: %d %+v", resp.StatusCode, note)
	}
	if resp := doJSON(t, srv, "POST", path, contracts.SystemNote{Source: "someone", Text: "x"}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad source: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "POST", "/sessions/ses_missing/system-notes", contracts.SystemNote{Source: "mads-system-footprint", Text: "x"}, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session: %d", resp.StatusCode)
	}
	var held contracts.HeldUpdates
	doJSON(t, srv, "GET", "/sessions/"+sess.ID+"/held-updates", nil, &held)
	if len(held.Held) != 1 || !held.Held[0].System || held.Held[0].SourceName != "mads-system-footprint" {
		t.Fatalf("held = %+v", held)
	}
	var counts map[string]int
	doJSON(t, srv, "GET", "/links/deferred-counts", nil, &counts)
	if counts[sess.ID] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	var drained []contracts.LinkDigest
	doJSON(t, srv, "POST", path+"/drain", nil, &drained)
	if len(drained) != 1 || drained[0].Text != "tidied" || drained[0].Attribution == nil || drained[0].Attribution.SourceName != "mads-system-footprint" {
		t.Fatalf("drained = %+v", drained)
	}
}
