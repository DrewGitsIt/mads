package api

import (
	"net/http"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// The overview's actions (docs/FOOTPRINT-DESIGN.md, UI): Keep, Ask the
// session and the Cleaned up receipts. Thin on purpose: Keep proxies to the
// Data Service's table, Ask is footprint_ask.go, receipts are filled in by a later increment.

type footprintBagRef struct {
	Repo   string `json:"repo"`
	BagKey string `json:"bag_key"`
}

func (b footprintBagRef) validate() *contracts.ValidationError {
	var v contracts.ValidationError
	if b.Repo == "" {
		v.Add("repo", "required")
	}
	if b.BagKey == "" {
		v.Add("bag_key", "required")
	}
	if v.Empty() {
		return nil
	}
	return &v
}

// findBag looks a bag up in the current plan.
func (f *Footprint) findBag(r *http.Request, ref footprintBagRef) (contracts.FootprintBag, bool) {
	plan, _ := f.plan(r.Context(), f.Snapshot(true))
	for _, b := range plan.Bags {
		if b.Repo == ref.Repo && b.Key == ref.BagKey {
			return b, true
		}
	}
	return contracts.FootprintBag{}, false
}

// handlePutKeep serves PUT /footprint/keeps {repo, bag_key}: records a Keep
// for the work as the plan sees it now (its member tips), via the Data
// Service. The Router, not the caller, supplies the tips: a Keep is about
// what the user was looking at.
func (f *Footprint) handlePutKeep(w http.ResponseWriter, r *http.Request) {
	var ref footprintBagRef
	if !decode(w, r, &ref) {
		return
	}
	if verr := ref.validate(); verr != nil {
		writeError(w, verr)
		return
	}
	if f.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the Data Service isn't available"})
		return
	}
	bag, ok := f.findBag(r, ref)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such work in the plan"})
		return
	}
	keep, err := f.data.PutFootprintKeep(r.Context(), contracts.FootprintKeep{
		Repo: bag.Repo, BagKey: bag.Key, Tips: bag.Tips, DecidedBy: "user",
	})
	if err != nil {
		writeError(w, err)
		return
	}
	f.emitUpdated(f.Snapshot(false).ScannedAt)
	writeJSON(w, http.StatusOK, keep)
}

// handleDeleteKeep serves DELETE /footprint/keeps?repo=&bag_key=: the work
// is asked about again.
func (f *Footprint) handleDeleteKeep(w http.ResponseWriter, r *http.Request) {
	ref := footprintBagRef{Repo: r.URL.Query().Get("repo"), BagKey: r.URL.Query().Get("bag_key")}
	if verr := ref.validate(); verr != nil {
		writeError(w, verr)
		return
	}
	if f.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the Data Service isn't available"})
		return
	}
	if err := f.data.DeleteFootprintKeep(r.Context(), ref.Repo, ref.BagKey); err != nil {
		writeError(w, err)
		return
	}
	f.emitUpdated(f.Snapshot(false).ScannedAt)
	w.WriteHeader(http.StatusNoContent)
}
