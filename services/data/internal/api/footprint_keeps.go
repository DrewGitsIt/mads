package api

import (
	"net/http"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

// footprintKeepRoutes serves the user's Keep decisions on Footprint
// passive cleanup (docs/FOOTPRINT-DESIGN.md). Keyed by repo and bag key;
// the caller compares tips (FootprintKeep.StaleFor) to know a Keep lapsed.
func footprintKeepRoutes(mux *http.ServeMux, log *store.Log) {
	keeps := store.NewFootprintKeeps(log)

	// ?repo= narrows to one repo; omitted lists every Keep.
	mux.HandleFunc("GET /footprint/keeps", func(w http.ResponseWriter, r *http.Request) {
		list, err := keeps.List(r.Context(), r.URL.Query().Get("repo"))
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	// Upsert: the body is a FootprintKeep (repo, bag_key, tips,
	// optionally decided_by); decided_at is stamped by the service.
	mux.HandleFunc("PUT /footprint/keeps", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.FootprintKeep
		if !decode(w, r, &body) {
			return
		}
		body.DecidedAt = time.Time{}
		k, err := keeps.Put(r.Context(), body)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, k)
	})

	mux.HandleFunc("DELETE /footprint/keeps", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if err := keeps.Delete(r.Context(), q.Get("repo"), q.Get("bag_key")); err != nil {
			writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
