package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestFootprintKeepRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	sha := strings.Repeat("a", 40)
	body := contracts.FootprintKeep{Repo: "/tmp/repo", BagKey: "feat", Tips: map[string]string{"feat": sha}, DecidedBy: "drew"}

	var put contracts.FootprintKeep
	if resp := doJSON(t, srv, "PUT", "/footprint/keeps", body, &put); resp.StatusCode != http.StatusOK || put.DecidedAt.IsZero() || put.BagKey != "feat" {
		t.Fatalf("put: %d %+v", resp.StatusCode, put)
	}
	body.Tips = map[string]string{"feat": strings.Repeat("b", 40), "feat-2": sha}
	if resp := doJSON(t, srv, "PUT", "/footprint/keeps", body, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("re-put: %d", resp.StatusCode)
	}

	var list []contracts.FootprintKeep
	if resp := doJSON(t, srv, "GET", "/footprint/keeps?repo="+url.QueryEscape("/tmp/repo"), nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 || len(list[0].Tips) != 2 {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}
	list = nil
	if resp := doJSON(t, srv, "GET", "/footprint/keeps?repo=/elsewhere", nil, &list); resp.StatusCode != http.StatusOK || list == nil || len(list) != 0 {
		t.Fatalf("empty list: %d %#v", resp.StatusCode, list)
	}
	list = nil
	if resp := doJSON(t, srv, "GET", "/footprint/keeps", nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 {
		t.Fatalf("list all: %d %+v", resp.StatusCode, list)
	}

	del := "/footprint/keeps?repo=" + url.QueryEscape("/tmp/repo") + "&bag_key=feat"
	if resp := doJSON(t, srv, "DELETE", del, nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "DELETE", del, nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete again: %d", resp.StatusCode)
	}
}

func TestFootprintKeepValidation(t *testing.T) {
	srv, _ := newTestServer(t)
	sha := strings.Repeat("a", 40)
	for name, body := range map[string]contracts.FootprintKeep{
		"relative repo": {Repo: "repo", BagKey: "k", Tips: map[string]string{"k": sha}},
		"empty key":     {Repo: "/r", Tips: map[string]string{"k": sha}},
		"no tips":       {Repo: "/r", BagKey: "k"},
		"bad sha":       {Repo: "/r", BagKey: "k", Tips: map[string]string{"k": "HEAD"}},
	} {
		if resp := doJSON(t, srv, "PUT", "/footprint/keeps", body, nil); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", name, resp.StatusCode)
		}
	}
}
