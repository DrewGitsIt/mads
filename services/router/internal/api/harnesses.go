package api

import (
	"errors"
	"net/http"

	"github.com/drewkidwell/mads/pkg/harnessinv"
)

// The device's harness inventory (docs/HARNESS-DETECTION-DESIGN.md D4):
// every installed copy of every catalog harness, the one mads drives, and
// the user's per-device pin. Nil Harnesses answers 503.
//
//	GET    /harnesses              the inventory, scanned now (probes cached)
//	POST   /harnesses/rescan       re-read the shell environment, then rescan
//	PUT    /harnesses/{id}/pin     {"path": "<a found copy>"}: drive that copy
//	DELETE /harnesses/{id}/pin     back to the default choice

func (s *server) harnessesReady(w http.ResponseWriter) bool {
	if s.harnesses == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "harness inventory unavailable"})
		return false
	}
	return true
}

func (s *server) handleGetHarnesses(w http.ResponseWriter, r *http.Request) {
	if s.harnessesReady(w) {
		writeJSON(w, http.StatusOK, s.harnesses.Inventory(r.Context()))
	}
}

func (s *server) handleRescanHarnesses(w http.ResponseWriter, r *http.Request) {
	if s.harnessesReady(w) {
		writeJSON(w, http.StatusOK, s.harnesses.Rescan(r.Context()))
	}
}

type pinRequest struct {
	Path string `json:"path"`
}

func (s *server) handleSetHarnessPin(w http.ResponseWriter, r *http.Request) {
	if !s.harnessesReady(w) {
		return
	}
	var req pinRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path is required (DELETE the pin to clear it)"})
		return
	}
	s.writePinResult(w, r, req.Path)
}

func (s *server) handleClearHarnessPin(w http.ResponseWriter, r *http.Request) {
	if s.harnessesReady(w) {
		s.writePinResult(w, r, "")
	}
}

func (s *server) writePinResult(w http.ResponseWriter, r *http.Request, path string) {
	inv, err := s.harnesses.SetPin(r.Context(), r.PathValue("id"), path)
	switch {
	case errors.Is(err, harnessinv.ErrUnknownHarness):
		writeErrMsg(w, http.StatusNotFound, "", err)
	case errors.Is(err, harnessinv.ErrNotPinnable):
		writeErrMsg(w, http.StatusBadRequest, "", err)
	case err != nil:
		writeErrMsg(w, http.StatusInternalServerError, "pin: ", err)
	default:
		writeJSON(w, http.StatusOK, inv)
	}
}
