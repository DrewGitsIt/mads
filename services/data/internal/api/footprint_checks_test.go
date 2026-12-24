package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestFootprintCheckRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	body := contracts.FootprintBagCheck{
		Repo: "/tmp/repo", BagKey: "feat", TipsHash: "h", CentralSHA: "c",
		Name: "Sign in from any device", Answer: contracts.AnswerMostly, Evidence: "main has it", Model: "fm",
	}
	var put contracts.FootprintBagCheck
	if resp := doJSON(t, srv, "PUT", "/footprint/checks", body, &put); resp.StatusCode != http.StatusOK || put.CheckedAt.IsZero() {
		t.Fatalf("put: %d %+v", resp.StatusCode, put)
	}
	body.Answer = contracts.AnswerNo
	if resp := doJSON(t, srv, "PUT", "/footprint/checks", body, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("re-put: %d", resp.StatusCode)
	}
	var list []contracts.FootprintBagCheck
	if resp := doJSON(t, srv, "GET", "/footprint/checks?repo="+url.QueryEscape("/tmp/repo"), nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 || list[0].Answer != contracts.AnswerNo {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}
	list = nil
	if resp := doJSON(t, srv, "GET", "/footprint/checks?repo=/elsewhere", nil, &list); resp.StatusCode != http.StatusOK || list == nil || len(list) != 0 {
		t.Fatalf("empty: %d %#v", resp.StatusCode, list)
	}
	bad := body
	bad.Answer = "perhaps"
	if resp := doJSON(t, srv, "PUT", "/footprint/checks", bad, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad answer: %d, want 422", resp.StatusCode)
	}
}
