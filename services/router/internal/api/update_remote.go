package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
	"github.com/drewkidwell/mads/services/router/internal/hostupdate"
)

// Updating this host from another device (docs/RELEASES-DESIGN.md decisions
// 25 and 26, R6). The Update Service's own routes stay this device's user's
// alone (the mesh denies /update/*); these are what a paired admin device
// calls, through /peers/{name}/update/remote. One request does "stage this
// version, then switch when idle", and it is bound to the device that made
// it (hostaction): anyone else gets 404. The progress read here is live
// detail for that device only; the milestones (update.*) are the host's
// events.

// NewRemoteUpdates is the Router's remote-update runner: the Update Service
// at updateURL is asked as the install token's holder, and a paired
// device's request goes in the device activity log as it.
func NewRemoteUpdates(data *dataclient.Client, updateURL string, tokens *localauth.Store) *hostupdate.Runner {
	o := hostupdate.Options{UpdateURL: updateURL, Milestones: hostaction.AppendTo(data)}
	if tokens != nil {
		o.Token = tokens.Token
	}
	return hostupdate.New(o)
}

// remoteUpdateRequest is the starter of a request to a remote-update route,
// or false once it has answered: a relayed request must name a device and
// hold admin here (the Mesh Service enforces the route's class; this is the
// second lock).
func (s *server) remoteUpdateRequest(w http.ResponseWriter, r *http.Request) (hostaction.Starter, bool) {
	if s.remoteUpdates == nil || s.updateURL == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "update_unavailable", "error": "this Router runs no remote updates"})
		return hostaction.Starter{}, false
	}
	st, ok := hostaction.Identify(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "no_device", "error": "a relayed update request must name its device"})
		return hostaction.Starter{}, false
	}
	if !hostaction.HasLevel(r, contracts.GrantAdmin) {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "not_admin", "error": "updating this device needs the admin level"})
		return hostaction.Starter{}, false
	}
	return st, true
}

// handleStartRemoteUpdate answers POST /update/remote {version}: stage that
// release and ask for the switch when idle. 201 with the request; 409 when
// the version is not what this host's own check offers (code not_offered),
// when this host is a dev build (dev_build), or when another device's request
// holds it (update_in_progress).
func (s *server) handleStartRemoteUpdate(w http.ResponseWriter, r *http.Request) {
	st, ok := s.remoteUpdateRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if !decode(w, r, &body) {
		return
	}
	v, err := s.remoteUpdates.Start(r.Context(), st, body.Version)
	if err != nil {
		writeRemoteUpdateError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// handleGetRemoteUpdate answers GET /update/remote/{id}?after=v: the request
// once its version is past v, waiting up to the long-poll for it.
func (s *server) handleGetRemoteUpdate(w http.ResponseWriter, r *http.Request) {
	st, ok := s.remoteUpdateRequest(w, r)
	if !ok {
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "after must be a version"})
			return
		}
		after = n
	}
	v, err := s.remoteUpdates.Get(r.Context(), st, r.PathValue("id"), after)
	if err != nil {
		writeRemoteUpdateError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleCancelRemoteUpdate answers DELETE /update/remote/{id}: stop the
// request if its switch hasn't been asked for yet (afterwards this host's
// user postpones it). 204 either way.
func (s *server) handleCancelRemoteUpdate(w http.ResponseWriter, r *http.Request) {
	st, ok := s.remoteUpdateRequest(w, r)
	if !ok {
		return
	}
	if err := s.remoteUpdates.Cancel(st, r.PathValue("id")); err != nil {
		writeRemoteUpdateError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeRemoteUpdateError(w http.ResponseWriter, err error) {
	var busy *hostupdate.BusyError
	var offered *hostupdate.NotOfferedError
	var down *hostupdate.UnavailableError
	switch {
	case errors.As(err, &busy):
		writeJSON(w, http.StatusConflict, map[string]any{
			"code": "update_in_progress", "error": busy.Error(),
			"holder": busy.Holder.Name, "holder_is_host": busy.Holder.Device == "",
		})
	case errors.As(err, &offered):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_offered", "error": offered.Error()})
	case errors.Is(err, hostupdate.ErrDevBuild):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "dev_build", "error": err.Error()})
	case errors.Is(err, hostupdate.ErrNotSupervised):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_supervised", "error": err.Error()})
	case errors.Is(err, hostupdate.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "update_not_found", "error": err.Error()})
	case errors.Is(err, hostupdate.ErrClosed):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "update_unavailable", "error": err.Error()})
	case errors.As(err, &down):
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "update_service", "error": down.Error()})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}
