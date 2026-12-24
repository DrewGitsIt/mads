package api

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestFootprintReceiptRoutes(t *testing.T) {
	srv, _ := newTestServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	body := contracts.FootprintReceipt{
		Repo: "/tmp/repo", BagKey: "feat", Name: "Sign in", Kind: contracts.ReceiptRemoved, Bytes: 10, CleanedAt: now,
		ArchiveRefs: []string{contracts.FootprintArchivePrefix + "2026-12-20/feat"}, UndoableUntil: now.Add(time.Hour),
	}

	var added contracts.FootprintReceipt
	if resp := doJSON(t, srv, "POST", "/footprint/receipts", body, &added); resp.StatusCode != http.StatusCreated || added.ID == 0 {
		t.Fatalf("add: %d %+v", resp.StatusCode, added)
	}
	var list []contracts.FootprintReceipt
	if resp := doJSON(t, srv, "GET", "/footprint/receipts", nil, &list); resp.StatusCode != http.StatusOK || len(list) != 1 || list[0].ID != added.ID {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}
	future := "/footprint/receipts?since=" + url.QueryEscape(now.Add(time.Minute).Format(time.RFC3339))
	if resp := doJSON(t, srv, "GET", future, nil, &list); resp.StatusCode != http.StatusOK || list == nil || len(list) != 0 {
		t.Fatalf("since the future: %d %#v, want a non-nil empty list", resp.StatusCode, list)
	}
	if resp := doJSON(t, srv, "GET", "/footprint/receipts?since=yesterday", nil, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad since = %d, want 422", resp.StatusCode)
	}

	path := "/footprint/receipts/" + strconv.FormatInt(added.ID, 10)
	var got contracts.FootprintReceipt
	if resp := doJSON(t, srv, "GET", path, nil, &got); resp.StatusCode != http.StatusOK || got.Name != "Sign in" {
		t.Fatalf("get: %d %+v", resp.StatusCode, got)
	}
	if resp := doJSON(t, srv, "POST", path+"/undone", nil, &got); resp.StatusCode != http.StatusOK || got.UndoneAt == nil {
		t.Fatalf("undone: %d %+v", resp.StatusCode, got)
	}
	if resp := doJSON(t, srv, "POST", path+"/undone", nil, nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("second undone = %d, want 409", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "GET", "/footprint/receipts/9999", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing = %d, want 404", resp.StatusCode)
	}
	bad := body
	bad.Kind = "poof"
	if resp := doJSON(t, srv, "POST", "/footprint/receipts", bad, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad kind = %d, want 422", resp.StatusCode)
	}
}
