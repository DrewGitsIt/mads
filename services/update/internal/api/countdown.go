package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/drewkidwell/mads/pkg/upctl"
)

// The countdown before a switch (docs/RELEASES-DESIGN.md decision 30). With a
// shell attached, `mads up` does not stop the services the moment the device
// is idle: it writes phase "countdown" with a deadline, and the window counts
// down. The window answers here:
//
//	proceed  the countdown finished: go ahead now (without it `mads up` goes
//	         ahead at the deadline anyway, which is how a host with no one at
//	         the window, or a remote update, is not held up)
//	cancel   the user said no: withdraw the request, as "Later" does
//
// Both are for this device's own user (Deny over the mesh); the remote asker
// of an update has no say in the host's countdown, the host's user does.

type countdownBody struct {
	Action string `json:"action"`
}

func (s *Server) handleCountdown(w http.ResponseWriter, r *http.Request) {
	var body countdownBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body); err != nil {
		writeErrMsg(w, http.StatusBadRequest, "update countdown: ", fmt.Errorf(`want {"action":"proceed"|"cancel"}: %w`, err))
		return
	}
	if s.home == "" {
		writeErrMsg(w, http.StatusInternalServerError, "update countdown: ", errors.New("the Update Service has no mads home"))
		return
	}
	switch body.Action {
	case "proceed":
		req, err := upctl.ReadRequest(s.home)
		if err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "update countdown: ", err)
			return
		}
		if req == nil {
			writeErrMsg(w, http.StatusConflict, "update countdown: ", errors.New("no update is waiting"))
			return
		}
		if err := upctl.WriteProceed(s.home, req.RequestedAt); err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "update countdown: ", err)
			return
		}
	case "cancel":
		if err := upctl.ClearRequest(s.home); err != nil {
			writeErrMsg(w, http.StatusInternalServerError, "update countdown: ", err)
			return
		}
	default:
		writeErrMsg(w, http.StatusBadRequest, "update countdown: ", fmt.Errorf("action %q is not proceed or cancel", body.Action))
		return
	}
	s.writeUpdateStatus(w, r, http.StatusOK)
}

// handleFlushMilestone is `mads up`'s: write the switch outcome's milestone
// event now and say whether it is in the log (see FlushMilestone). 503 when
// it is not yet, so the caller asks again.
func (s *Server) handleFlushMilestone(w http.ResponseWriter, r *http.Request) {
	if s.home == "" || s.data == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]bool{"recorded": false})
		return
	}
	if !s.FlushMilestone(r.Context()) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]bool{"recorded": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"recorded": true})
}
