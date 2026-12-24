package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/provider"
)

// handleSetSessionEffort changes a session's reasoning-effort level — the
// composer's "/effort" command. Same shape as handleSetSessionModel: the
// level is persisted on the record first (what the next cold start passes
// as StartOptions.Effort), then applied to the live child if there is one,
// which queues it behind an in-flight turn rather than interrupting
// (runner.SetEffort). An empty effort clears the choice back to the
// harness's own default.
//
// Refused (400) when the provider has no effort setting at all
// (BehaviorEffort not working — never emulated, see provider/matrix.go), or
// when the level isn't one the session's model lists. A model list the
// Router doesn't have yet (catalog cold, discovery unavailable) is not a
// reason to block: the level is accepted and the harness is the judge.
// Clearing is always accepted, so a stale level can be dropped even from a
// provider that no longer supports one.
func (s *server) handleSetSessionEffort(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body contracts.SetSessionEffortRequest
	if !decode(w, r, &body) {
		return
	}
	effort := strings.TrimSpace(body.Effort)
	sess, err := s.data.Session(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.checkEffort(r.Context(), sess.Provider, sess.Model, effort); err != nil {
		writeErrMsg(w, http.StatusBadRequest, "set session effort: ", err)
		return
	}
	sess.Effort = effort
	if err := s.data.UpdateSession(r.Context(), &sess); err != nil {
		writeError(w, err)
		return
	}
	s.decorateSession(r.Context(), &sess)
	addr, running := s.sup.SessionAddr(id)
	if !running {
		writeJSON(w, http.StatusOK, contracts.SetSessionEffortResponse{Session: sess})
		return
	}
	queued, err := s.postChildSetting(r.Context(), addr, "/effort", contracts.SetSessionEffortRequest{Effort: effort})
	if err != nil {
		writeErrMsg(w, http.StatusBadGateway, "set session effort: saved, but applying it to the running agent failed: ", err)
		return
	}
	writeJSON(w, http.StatusOK, contracts.SetSessionEffortResponse{Session: sess, Queued: queued})
}

// checkEffort is the one rule for whether a (trimmed) effort level may be
// set on a session with this provider and model: shared by the /effort
// endpoint and session create (and its dry run). Empty is always fine.
func (s *server) checkEffort(ctx context.Context, providerName, model, effort string) error {
	if effort == "" {
		return nil
	}
	if !s.providerSupportsEffort(providerName) {
		name := providerName
		if name == "" {
			name = "this session's provider"
		}
		return fmt.Errorf("%s doesn't support effort levels", name)
	}
	if levels, known := s.modelEfforts(ctx, providerName, model); known && !effortListed(levels, effort) {
		return fmt.Errorf("%s doesn't accept effort %q (levels: %s)", modelLabel(model), effort, effortIDs(levels))
	}
	return nil
}

// providerSupportsEffort reports whether the named provider declares
// BehaviorEffort working. Unknown provider = no.
func (s *server) providerSupportsEffort(name string) bool {
	if name == "" || s.providers == nil {
		return false
	}
	p, err := s.providers.Get(name)
	if err != nil {
		return false
	}
	return p.Matrix()[provider.BehaviorEffort].Works()
}

// modelEfforts returns the effort levels the provider's model catalog lists
// for model (the catalog's default model when model is empty), read without
// spawning (discoveredModels). known is false when there is nothing to
// judge against — the model isn't in the catalog, the catalog is cold, or
// the model's entry lists no levels — and callers then accept rather than
// block: a provider whose discovery doesn't report levels must not lose
// /effort to it.
func (s *server) modelEfforts(ctx context.Context, providerName, model string) (levels []provider.Effort, known bool) {
	if providerName == "" {
		return nil, false
	}
	for _, m := range s.discoveredModels(ctx, providerName) {
		if m.ID == model || (model == "" && m.Default) {
			return m.Efforts, len(m.Efforts) > 0
		}
	}
	return nil, false
}

func effortListed(levels []provider.Effort, effort string) bool {
	for _, l := range levels {
		if l.ID == effort {
			return true
		}
	}
	return false
}

func effortIDs(levels []provider.Effort) string {
	ids := make([]string, len(levels))
	for i, l := range levels {
		ids[i] = l.ID
	}
	return strings.Join(ids, ", ")
}

func modelLabel(model string) string {
	if model == "" {
		return "the default model"
	}
	return model
}
