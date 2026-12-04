package api

import (
	"net/http"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

// reactorCursorRoutes serves the Router reactions' markers
// (docs/REACTIONS-DESIGN.md, "Markers"). Router-internal plumbing, like the
// link mailbox: never called by the UI. A digest's row and its marker move
// go through POST /links/{id}/digests instead, in one transaction.
func reactorCursorRoutes(mux *http.ServeMux, log *store.Log) {
	cursors := store.NewReactorCursors(log)

	mux.HandleFunc("GET /reactor-cursors/{reactor}/{key}", func(w http.ResponseWriter, r *http.Request) {
		cur, err := cursors.Get(r.Context(), contracts.Reactor(r.PathValue("reactor")), r.PathValue("key"))
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cur)
	})

	// The marker-only move: owed events consumed with nothing to write.
	// 409 code "cursor_moved" when the marker isn't at expect.
	mux.HandleFunc("POST /reactor-cursors/{reactor}/{key}/advance", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.ReactorCursorAdvance
		if !decode(w, r, &body) {
			return
		}
		cur, err := cursors.Advance(r.Context(), contracts.Reactor(r.PathValue("reactor")), r.PathValue("key"), body.Expect, body.To)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cur)
	})
}
