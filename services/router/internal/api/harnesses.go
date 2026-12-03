package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/services/router/internal/harnessaction"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
)

// The device's harness inventory (docs/HARNESS-DETECTION-DESIGN.md D4):
// every installed copy of every catalog harness, the one mads drives, and
// the user's per-device pin. Nil Harnesses answers 503.
//
//	GET    /harnesses              the inventory, scanned now (probes cached)
//	POST   /harnesses/rescan       re-read the shell environment, then rescan
//	PUT    /harnesses/{id}/pin     {"path": "<a found copy>"}: drive that copy
//	DELETE /harnesses/{id}/pin     back to the default choice
//
// Pin and update run through the hostaction runner (harnessaction): a
// paired device may ask for them at admin level, and its request is
// recorded in its activity log.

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

// harnessStarter is who asks for a harness action, or false once it has
// answered: a relayed request must name its device and hold admin here
// (pin and update change what runs on this host; releases decision 25).
func (s *server) harnessStarter(w http.ResponseWriter, r *http.Request) (hostaction.Starter, bool) {
	if !s.harnessesReady(w) {
		return hostaction.Starter{}, false
	}
	st, ok := hostaction.Identify(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "no_device", "error": "a relayed harness action must name its device"})
		return hostaction.Starter{}, false
	}
	if !hostaction.HasLevel(r, harnessaction.Level) {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "needs_admin", "error": "changing this host's agents needs admin access here"})
		return hostaction.Starter{}, false
	}
	return st, true
}

func (s *server) handleSetHarnessPin(w http.ResponseWriter, r *http.Request) {
	st, ok := s.harnessStarter(w, r)
	if !ok {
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
	s.writePinResult(w, r, st, req.Path)
}

func (s *server) handleClearHarnessPin(w http.ResponseWriter, r *http.Request) {
	if st, ok := s.harnessStarter(w, r); ok {
		s.writePinResult(w, r, st, "")
	}
}

func (s *server) writePinResult(w http.ResponseWriter, r *http.Request, st hostaction.Starter, path string) {
	inv, err := s.harnessActions.SetPin(r.Context(), r.PathValue("id"), path, st)
	if err != nil {
		writeHarnessActionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// writeHarnessActionError maps harnessinv's and hostaction's errors.
func writeHarnessActionError(w http.ResponseWriter, err error) {
	if holder, busy := harnessaction.IsBusy(err); busy {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "busy", "error": "an action on this agent is in progress from " + holder.String()})
		return
	}
	switch {
	case errors.Is(err, harnessinv.ErrUnknownHarness), errors.Is(err, hostaction.ErrNotFound):
		writeErrMsg(w, http.StatusNotFound, "", err)
	case errors.Is(err, harnessinv.ErrNotPinnable), errors.Is(err, harnessinv.ErrNoUpdateCommand):
		writeErrMsg(w, http.StatusBadRequest, "", err)
	case errors.Is(err, harnessinv.ErrUpdateRunning):
		writeErrMsg(w, http.StatusConflict, "", err)
	case errors.Is(err, hostaction.ErrClosed):
		writeErrMsg(w, http.StatusServiceUnavailable, "", err)
	default:
		writeErrMsg(w, http.StatusInternalServerError, "", err)
	}
}

// Latest versions and explicit updates (docs/HARNESS-DETECTION-DESIGN.md,
// increments 3 and 4):
//
//	GET    /harnesses/updates[?refresh=1]                newest released version per harness (cached an hour)
//	POST   /harnesses/{id}/update                        run the chosen copy's update (202: the action)
//	GET    /harnesses/{id}/update?action=ID&after=V      the starter's long-poll on its action
//	DELETE /harnesses/{id}/update?action=ID              cancel the starter's own running update

func (s *server) handleHarnessLatest(w http.ResponseWriter, r *http.Request) {
	if s.harnessesReady(w) {
		writeJSON(w, http.StatusOK, s.harnesses.Latest(r.Context(), r.URL.Query().Get("refresh") == "1"))
	}
}

func (s *server) handleStartHarnessUpdate(w http.ResponseWriter, r *http.Request) {
	st, ok := s.harnessStarter(w, r)
	if !ok {
		return
	}
	v, err := s.harnessActions.StartUpdate(r.Context(), r.PathValue("id"), st)
	if err != nil {
		writeHarnessActionError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) handleGetHarnessUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.harnessesReady(w) {
		return
	}
	st, ok := hostaction.Identify(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "no_device", "error": "a relayed request must name its device"})
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	v, err := s.harnessActions.WaitUpdate(r.Context(), r.URL.Query().Get("action"), st, after)
	if err != nil {
		writeHarnessActionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) handleCancelHarnessUpdate(w http.ResponseWriter, r *http.Request) {
	st, ok := s.harnessStarter(w, r)
	if !ok {
		return
	}
	if err := s.harnessActions.CancelUpdate(r.URL.Query().Get("action"), st); err != nil {
		writeHarnessActionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
