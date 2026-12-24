package api

import (
	"net/http"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

// footprintCheckRoutes serves the T3 job's cached content checks
// (docs/FOOTPRINT-DESIGN.md, P8). The caller decides freshness by comparing
// tips_hash and central_sha.
func footprintCheckRoutes(mux *http.ServeMux, log *store.Log) {
	checks := store.NewFootprintChecks(log)

	// ?repo= narrows to one repo; omitted lists every check.
	mux.HandleFunc("GET /footprint/checks", func(w http.ResponseWriter, r *http.Request) {
		list, err := checks.List(r.Context(), r.URL.Query().Get("repo"))
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	// Upsert by (repo, bag_key); checked_at is stamped by the service.
	mux.HandleFunc("PUT /footprint/checks", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.FootprintBagCheck
		if !decode(w, r, &body) {
			return
		}
		body.CheckedAt = time.Time{}
		c, err := checks.Put(r.Context(), body)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, c)
	})
}
