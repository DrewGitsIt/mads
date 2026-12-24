package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/modelcatalog"
)

func (s *server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.data.Sessions(r.Context(), r.URL.Query().Get("activity"))
	if err != nil {
		writeError(w, err)
		return
	}
	// One persona read per distinct persona per list, and only for the
	// sessions whose effective trust depends on one (decorateSessionWith).
	personas := s.memoPersonaRestrictions(r.Context())
	for i := range sessions {
		s.decorateSessionWith(&sessions[i], personas)
	}
	ptrs := make([]*contracts.Session, len(sessions))
	for i := range sessions {
		ptrs[i] = &sessions[i]
	}
	s.decorateWaiting(r.Context(), ptrs...)
	writeJSON(w, http.StatusOK, sessions)
}

// decorateWaiting fills Session.WaitingUpdates: how many link pushes sit
// deferred for each session because it was asleep when they came
// (docs/LINKED-SESSIONS-DESIGN.md, "Delivery to sleeping sessions"). One
// Data Service call covers the whole list. Best-effort — a failed lookup
// leaves the field zero rather than failing the read.
func (s *server) decorateWaiting(ctx context.Context, sessions ...*contracts.Session) {
	counts, err := s.data.DeferredLinkCounts(ctx)
	if err != nil || len(counts) == 0 {
		return
	}
	for i := range sessions {
		sessions[i].WaitingUpdates = counts[sessions[i].ID]
	}
}

// decorateSession fills the record's derived fields before it leaves the
// Router. Today that is EffectiveTrust: the Router is the layer that holds
// both the session's requested trust and its provider's capability
// declaration (the same registry GET /providers serves), so it — not the
// Data Service, which knows no providers, nor the Session runner, which
// exists only while the agent runs — says when the two disagree: an
// auto_review session on a provider declaring BehaviorTrustAutoReview
// unsupported runs as limited, and so does one on a provider declaring
// that this persona's restrictions don't hold at auto_review (provider.EffectiveTrustFor, exactly what the runner starts
// it at). Left empty when they agree, when the session has no trust yet, or
// when its provider isn't registered here — "unknown" is not a downgrade to
// report.
func (s *server) decorateSession(ctx context.Context, sess *contracts.Session) {
	s.decorateSessionWith(sess, s.memoPersonaRestrictions(ctx))
}

// decorateSessionWith is decorateSession with the persona lookup supplied,
// so a list reads each persona once. The persona is read only when it can
// change the answer: an auto_review session with a persona, on a provider
// implementing provider.PersonaScopeAtAutoReview (which then judges the
// persona's restrictions).
func (s *server) decorateSessionWith(sess *contracts.Session, personaRestrictions func(agent string) ([]string, provider.ToolIntents)) {
	sess.EffectiveTrust = ""
	if sess.Trust == "" || sess.Provider == "" || s.providers == nil {
		return
	}
	p, err := s.providers.Get(sess.Provider)
	if err != nil {
		return
	}
	var paths []string
	var intents provider.ToolIntents
	if sess.Trust == contracts.TrustAutoReview && sess.Agent != "" {
		if _, ok := p.(provider.PersonaScopeAtAutoReview); ok {
			paths, intents = personaRestrictions(sess.Agent)
		}
	}
	if eff := contracts.SessionTrust(provider.EffectiveTrustFor(provider.Trust(sess.Trust), p, paths, intents)); eff != sess.Trust {
		sess.EffectiveTrust = eff
	}
}

// personaRestrictions is a persona's per-call restrictions as the runner
// hands them to the provider: StartOptions.PersonaAllowedPaths and
// ToolIntents.
type personaRestrictions struct {
	paths   []string
	intents provider.ToolIntents
}

// memoPersonaRestrictions returns a per-request lookup of a persona's
// path scope and tool intents — the same fold the runner gives the
// provider (StartOptions.PersonaAllowedPaths and ToolIntents from
// Permissions.AllowedPaths and EffectiveToolIntents). A persona that can't
// be read counts as none, as the runner's loadAgent failure starts the
// session with none.
func (s *server) memoPersonaRestrictions(ctx context.Context) func(agent string) ([]string, provider.ToolIntents) {
	seen := map[string]personaRestrictions{}
	return func(agent string) ([]string, provider.ToolIntents) {
		if v, ok := seen[agent]; ok {
			return v.paths, v.intents
		}
		var v personaRestrictions
		if s.data != nil {
			if a, err := s.data.Agent(ctx, agent); err == nil {
				allowed, denied := a.EffectiveToolIntents()
				v = personaRestrictions{
					paths: a.Permissions.AllowedPaths,
					intents: provider.ToolIntents{
						Allowed: providerToolIntents(allowed),
						Denied:  providerToolIntents(denied),
					},
				}
			}
		}
		seen[agent] = v
		return v.paths, v.intents
	}
}

// providerToolIntents casts the contracts vocabulary onto the provider's,
// string-for-string by construction (as the runner's toProviderIntents).
func providerToolIntents(in []contracts.ToolIntent) []provider.ToolIntent {
	out := make([]provider.ToolIntent, 0, len(in))
	for _, i := range in {
		out = append(out, provider.ToolIntent(i))
	}
	return out
}

func (s *server) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	workspaces, err := s.data.Workspaces(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, workspaces)
}

func (s *server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.data.Agents(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agents)
}

// providerInfo is one row of the Settings Providers panel's capability
// matrix table (MADS-UX §11): the provider's declared support per behavior,
// plus its declared enforcement level per portable permission intent
// (Intents is nil for a provider that doesn't implement IntentEnforcer —
// it has taken no stance on any intent). Installed says whether its binary
// is on this machine (Options.Installed); the model picker leaves out one
// that isn't, and Settings says why with NotInstalledDetail.
type providerInfo struct {
	Name               string                `json:"name"`
	Matrix             provider.Matrix       `json:"matrix"`
	Intents            provider.IntentMatrix `json:"intents,omitempty"`
	Installed          bool                  `json:"installed"`
	NotInstalledDetail string                `json:"not_installed_detail,omitempty"`
}

func (s *server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	names := s.providers.Names()
	out := make([]providerInfo, 0, len(names))
	for _, name := range names {
		p, err := s.providers.Get(name)
		if err != nil {
			continue
		}
		info := providerInfo{Name: name, Matrix: p.Matrix(), Installed: true}
		if s.installed != nil {
			info.Installed, info.NotInstalledDetail = s.installed(name)
		}
		if enforcer, ok := p.(provider.IntentEnforcer); ok {
			info.Intents = enforcer.IntentMatrix()
		}
		out = append(out, info)
	}
	writeJSON(w, http.StatusOK, out)
}

// behaviorInfo is one row of the matrix legend: the behavior and the
// platform's requirement level for it (spec §11).
type behaviorInfo struct {
	Behavior provider.Behavior `json:"behavior"`
	Level    provider.Level    `json:"level"`
}

func (s *server) handleListProviderBehaviors(w http.ResponseWriter, _ *http.Request) {
	behaviors := provider.Behaviors()
	out := make([]behaviorInfo, 0, len(behaviors))
	for _, b := range behaviors {
		out = append(out, behaviorInfo{Behavior: b, Level: provider.Requirement(b)})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleListProviderModels(w http.ResponseWriter, r *http.Request) {
	p, err := s.providers.Get(r.PathValue("name"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	discoverer, ok := p.(provider.ModelDiscoverer)
	if !ok {
		writeJSON(w, http.StatusOK, contracts.ModelsResponse{Models: []contracts.Model{}})
		return
	}
	if s.models != nil {
		writeCatalogEntry(w, s.models.Get(r.Context(), r.PathValue("name")))
		return
	}
	// No cache configured: the pre-cache path, discovery inline.
	models, err := discoverer.Models(r.Context())
	if err != nil {
		if errors.Is(err, provider.ErrDiscoveryUnavailable) {
			writeJSON(w, http.StatusOK, contracts.ModelsResponse{Models: []contracts.Model{}, Detail: err.Error()})
			return
		}
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, contracts.ModelsResponse{Models: toContractModels(models)})
}

// handleRefreshProviderModels forces a re-read of one provider's catalog.
// The affordance exists because catalogs change for reasons the Router
// cannot observe — a CLI upgraded, an account logged in, `goose configure`
// switching the backing provider and with it the whole model list — and
// guessing at those beats waiting for a TTL only by accident.
func (s *server) handleRefreshProviderModels(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, err := s.providers.Get(name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if _, ok := p.(provider.ModelDiscoverer); !ok {
		writeJSON(w, http.StatusOK, contracts.ModelsResponse{Models: []contracts.Model{}})
		return
	}
	if s.models == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "model catalog not configured"})
		return
	}
	writeCatalogEntry(w, s.models.Refresh(r.Context(), name))
}

// writeCatalogEntry renders a cache entry, preserving the pre-cache wire
// contract exactly: an expected discovery failure is 200 with an empty
// list plus Detail (never an error status), and only an UNEXPECTED failure
// 500s, so a real bug stays visible instead of degrading into an empty
// picker.
func writeCatalogEntry(w http.ResponseWriter, e modelcatalog.Entry) {
	if e.Err != nil {
		writeError(w, e.Err)
		return
	}
	resp := contracts.ModelsResponse{
		Models: toContractModels(e.Models),
		Detail: e.Detail,
		State:  string(e.State),
	}
	if !e.FetchedAt.IsZero() {
		resp.FetchedAt = e.FetchedAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

func toContractModels(models []provider.Model) []contracts.Model {
	out := make([]contracts.Model, len(models))
	for i, m := range models {
		out[i] = contracts.Model{ID: m.ID, Name: m.Name, Default: m.Default, DefaultEffort: m.DefaultEffort}
		for _, e := range m.Efforts {
			out[i].Efforts = append(out[i].Efforts, contracts.ModelEffort{ID: e.ID, Description: e.Description})
		}
	}
	return out
}
