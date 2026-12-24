package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestFootprintAskRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	body := contracts.FootprintAskRecord{Repo: "/tmp/repo", BagKey: "feat", Work: "Sign in", TurnSeq: 3,
		FootprintAskState: contracts.FootprintAskState{Status: contracts.AskWaiting, SessionID: "s1"}}
	var put contracts.FootprintAskRecord
	if resp := doJSON(t, srv, "PUT", "/footprint/asks", body, &put); resp.StatusCode != http.StatusOK || put.AskedAt.IsZero() {
		t.Fatalf("put: %d %+v", resp.StatusCode, put)
	}
	var list []contracts.FootprintAskRecord
	if resp := doJSON(t, srv, "GET", "/footprint/asks?session_id=s1&status=waiting", nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 || list[0].Work != "Sign in" {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}
	res := contracts.FootprintAskResolve{Repo: "/tmp/repo", BagKey: "feat", AskedAt: put.AskedAt, Status: contracts.AskReplied, ReplyAnswer: contracts.ReplyDrop, ReplyText: "abandoned"}
	if resp := doJSON(t, srv, "POST", "/footprint/asks/resolve", res, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "POST", "/footprint/asks/resolve", res, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second resolve: %d, want 409", resp.StatusCode)
	}
	bad := res
	bad.AskedAt = time.Now()
	bad.ReplyAnswer = "maybe"
	if resp := doJSON(t, srv, "POST", "/footprint/asks/resolve", bad, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad answer: %d, want 422", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "DELETE", "/footprint/asks?repo=/tmp/repo&bag_key=feat", nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "DELETE", "/footprint/asks?repo=/tmp/repo&bag_key=feat", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete again: %d", resp.StatusCode)
	}
}
