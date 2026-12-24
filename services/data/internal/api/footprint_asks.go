package api

import (
	"net/http"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

// footprintAskRoutes serves "Ask the session" state (docs/FOOTPRINT-DESIGN.md,
// P10). The Router owns the lifecycle (wake, reply, timeout); this is the
// table, with Resolve as its one compare-and-set.
func footprintAskRoutes(mux *http.ServeMux, log *store.Log) {
	asks := store.NewFootprintAsks(log)

	// ?repo=, ?session_id=, ?status= narrow the list.
	mux.HandleFunc("GET /footprint/asks", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := asks.List(r.Context(), store.AskFilter{Repo: q.Get("repo"), SessionID: q.Get("session_id"), Status: q.Get("status")})
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	// Upsert by (repo, bag_key): a new ask replaces the old one. asked_at is
	// stamped by the service when the body leaves it zero.
	mux.HandleFunc("PUT /footprint/asks", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.FootprintAskRecord
		if !decode(w, r, &body) {
			return
		}
		if body.AskedAt.IsZero() {
			body.AskedAt = time.Now().UTC()
		}
		a, err := asks.Put(r.Context(), body)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	})

	// 409 (stale) when the ask isn't waiting any more.
	mux.HandleFunc("POST /footprint/asks/resolve", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.FootprintAskResolve
		if !decode(w, r, &body) {
			return
		}
		a, err := asks.Resolve(r.Context(), body)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	})

	mux.HandleFunc("DELETE /footprint/asks", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if err := asks.Delete(r.Context(), q.Get("repo"), q.Get("bag_key")); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
