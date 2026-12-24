package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

// footprintReceiptRoutes serves Footprint's receipts (docs/FOOTPRINT-DESIGN.md,
// "Cleaned up is a receipt"): the Router adds one after the automation
// cleaned a piece of work, lists them for the overview, and marks one undone
// after restoring its archived tips.
func footprintReceiptRoutes(mux *http.ServeMux, log *store.Log) {
	receipts := store.NewFootprintReceipts(log)

	// ?since=<RFC 3339> keeps the receipts cleaned at or after it.
	mux.HandleFunc("GET /footprint/receipts", func(w http.ResponseWriter, r *http.Request) {
		var since time.Time
		if s := r.URL.Query().Get("since"); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				var v contracts.ValidationError
				v.Add("since", "must be an RFC 3339 time")
				writeStoreError(w, &v)
				return
			}
			since = t
		}
		list, err := receipts.List(r.Context(), since)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})

	mux.HandleFunc("POST /footprint/receipts", func(w http.ResponseWriter, r *http.Request) {
		var body contracts.FootprintReceipt
		if !decode(w, r, &body) {
			return
		}
		body.ID = 0
		rec, err := receipts.Add(r.Context(), body)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, rec)
	})

	mux.HandleFunc("GET /footprint/receipts/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such receipt"})
			return
		}
		rec, err := receipts.Get(r.Context(), id)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rec)
	})

	// Marks the receipt undone now; 409 when it already was.
	mux.HandleFunc("POST /footprint/receipts/{id}/undone", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such receipt"})
			return
		}
		rec, err := receipts.MarkUndone(r.Context(), id, time.Now().UTC())
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rec)
	})
}
