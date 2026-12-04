package api

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestReactorCursorRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	sess := mkSessionAPI(t, srv, "s")
	path := "/reactor-cursors/synthesis/" + sess.ID

	var cur contracts.ReactorCursor
	if resp := doJSON(t, srv, "GET", path, nil, &cur); resp.StatusCode != http.StatusOK || cur.ThroughSeq == 0 || cur.Key != sess.ID {
		t.Fatalf("get: %d %+v", resp.StatusCode, cur)
	}
	at := cur.ThroughSeq

	var moved contracts.ReactorCursor
	if resp := doJSON(t, srv, "POST", path+"/advance", contracts.ReactorCursorAdvance{Expect: at, To: at + 2}, &moved); resp.StatusCode != http.StatusOK || moved.ThroughSeq != at+2 {
		t.Fatalf("advance: %d %+v", resp.StatusCode, moved)
	}

	var conflict struct {
		Code       string `json:"code"`
		ThroughSeq int64  `json:"through_seq"`
	}
	if resp := doJSON(t, srv, "POST", path+"/advance", contracts.ReactorCursorAdvance{Expect: at, To: at + 3}, &conflict); resp.StatusCode != http.StatusConflict ||
		conflict.Code != "cursor_moved" || conflict.ThroughSeq != at+2 {
		t.Fatalf("stale advance: %d %+v", resp.StatusCode, conflict)
	}

	if resp := doJSON(t, srv, "POST", path+"/advance", contracts.ReactorCursorAdvance{Expect: at + 2, To: at}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("backwards advance: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "GET", "/reactor-cursors/bogus/"+sess.ID, nil, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unknown reactor: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "GET", "/reactor-cursors/digest/lnk_missing", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown link: %d", resp.StatusCode)
	}
}

// POST /links/{id}/digests with expect_through/through writes the row and
// moves the marker together; a stale marker is a 409 and writes nothing.
func TestLinkDigestAppendWithMarker(t *testing.T) {
	srv, _ := newTestServer(t)
	leader := mkSessionAPI(t, srv, "leader")
	subject := mkSessionAPI(t, srv, "subject")
	var link contracts.Link
	if resp := doJSON(t, srv, "POST", "/links", contracts.LinkRequest{
		GrantingSessionID: leader.ID, SubjectSessionID: subject.ID, Preset: contracts.PresetMonitor,
	}, &link); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create link: %d", resp.StatusCode)
	}
	var cur contracts.ReactorCursor
	doJSON(t, srv, "GET", "/reactor-cursors/digest/"+link.ID, nil, &cur)
	at := cur.ThroughSeq
	ptr := func(v int64) *int64 { return &v }

	var row contracts.LinkDigest
	if resp := doJSON(t, srv, "POST", "/links/"+link.ID+"/digests", contracts.LinkDigest{
		Text: "d", FromSeq: at + 1, ToSeq: at + 4, ExpectThrough: ptr(at), Through: ptr(at + 4),
	}, &row); resp.StatusCode != http.StatusCreated || row.ID == 0 {
		t.Fatalf("append: %d %+v", resp.StatusCode, row)
	}
	if resp := doJSON(t, srv, "POST", "/links/"+link.ID+"/digests", contracts.LinkDigest{
		Text: "dup", ExpectThrough: ptr(at), Through: ptr(at + 4),
	}, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale append: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "POST", "/links/"+link.ID+"/digests", contracts.LinkDigest{
		Text: "half", Through: ptr(at + 9),
	}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("half a marker move: %d", resp.StatusCode)
	}
	var drained []contracts.LinkDigest
	doJSON(t, srv, "POST", "/links/"+link.ID+"/digests/drain", nil, &drained)
	if len(drained) != 1 || drained[0].Text != "d" || drained[0].ToSeq != at+4 {
		t.Fatalf("drained %+v", drained)
	}
	doJSON(t, srv, "GET", "/reactor-cursors/digest/"+link.ID, nil, &cur)
	if cur.ThroughSeq != at+4 {
		t.Fatalf("marker %d, want %d", cur.ThroughSeq, at+4)
	}
}

// GET /reactor-cursors/{reactor} lists one reactor's markers (the Router's
// sweep keys and version probe); DELETE /link-digests/{id} removes one row.
func TestReactorCursorListAndDigestDelete(t *testing.T) {
	srv, _ := newTestServer(t)
	leader := mkSessionAPI(t, srv, "leader")
	subject := mkSessionAPI(t, srv, "subject")
	var link contracts.Link
	if resp := doJSON(t, srv, "POST", "/links", contracts.LinkRequest{
		GrantingSessionID: leader.ID, SubjectSessionID: subject.ID, Preset: contracts.PresetMonitor,
	}, &link); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create link: %d", resp.StatusCode)
	}

	var list []contracts.ReactorCursor
	if resp := doJSON(t, srv, "GET", "/reactor-cursors/digest", nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 || list[0].Key != link.ID {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}
	if resp := doJSON(t, srv, "GET", "/reactor-cursors/bogus", nil, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unknown reactor list: %d", resp.StatusCode)
	}

	var row contracts.LinkDigest
	if resp := doJSON(t, srv, "POST", "/links/"+link.ID+"/digests", contracts.LinkDigest{Text: "d", Deferred: true}, &row); resp.StatusCode != http.StatusCreated {
		t.Fatalf("append: %d", resp.StatusCode)
	}
	path := "/link-digests/" + strconv.FormatInt(row.ID, 10)
	var changed contracts.LinkDigestsChanged
	if resp := doJSON(t, srv, "DELETE", path, nil, &changed); resp.StatusCode != http.StatusOK || changed.Changed != 1 {
		t.Fatalf("delete: %d %+v", resp.StatusCode, changed)
	}
	changed = contracts.LinkDigestsChanged{}
	if resp := doJSON(t, srv, "DELETE", path, nil, &changed); resp.StatusCode != http.StatusOK || changed.Changed != 0 {
		t.Fatalf("delete again: %d %+v", resp.StatusCode, changed)
	}
	if resp := doJSON(t, srv, "DELETE", "/link-digests/nope", nil, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad id: %d", resp.StatusCode)
	}
}
