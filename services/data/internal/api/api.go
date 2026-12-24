// Package api is the Data Service's HTTP surface. Every route that mutates
// state goes through the store's outbox (store.Log.WithTx) so the change and
// the events describing it commit together (spec §15).
package api

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/services/data/internal/store"
)

type server struct {
	db      *sql.DB
	log     *store.Log
	tasks   *store.Tasks
	leases  *store.Leases
	caps    *store.Registry[contracts.Capability]
	metrics *store.Metrics
	ident   Identity
}

// Identity is what GET /health reports about where this process came from,
// so a launcher (scripts/app.sh) can tell a Data Service started from this
// checkout from one left running by another — reusing the wrong one
// silently serves old code. Zero fields are omitted from the response.
type Identity struct {
	// Root is the absolute working directory the service was launched
	// from (the checkout, for app.sh and `make run`).
	Root      string
	StartedAt time.Time
}

// New returns the Data Service handler backed by db, with no Identity.
func New(db *sql.DB) *http.ServeMux { return NewWithIdentity(db, Identity{}) }

// NewWithIdentity is New plus the Identity GET /health reports.
// It returns the bare ServeMux so main can put the local front door
// (pkg/localauth) in front, classifying requests by the same patterns.
func NewWithIdentity(db *sql.DB, ident Identity) *http.ServeMux {
	l := store.NewLog(db)
	caps := store.NewCapabilities(l)
	tasks := store.NewTasks(l)
	s := &server{
		db: db, log: l, tasks: tasks, leases: store.NewLeases(l), caps: caps,
		metrics: store.NewMetrics(l, tasks, caps), ident: ident,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /events", s.handlePostEvent)
	mux.HandleFunc("GET /events", s.handleGetEvents)
	mux.HandleFunc("GET /events/head", s.handleEventsHead)
	mux.HandleFunc("POST /tasks", s.handleCreateTask)
	mux.HandleFunc("POST /tasks/import", s.handleImportTasks)
	mux.HandleFunc("GET /tasks", s.handleListTasks)
	mux.HandleFunc("GET /tasks/cycles", s.handleTaskCycles)
	mux.HandleFunc("GET /tasks/{id}", s.handleGetTask)
	mux.HandleFunc("PUT /tasks/{id}", s.handleUpdateTask)
	mux.HandleFunc("POST /tasks/{id}/confirm", s.handleConfirmTask)
	mux.HandleFunc("POST /tasks/{id}/discard", s.handleDiscardTask)
	mux.HandleFunc("POST /tasks/{id}/handoffs", s.handleAddHandoff)
	mux.HandleFunc("POST /tasks/{id}/notes", s.handleAddNote)
	mux.HandleFunc("POST /tasks/{id}/notes/{noteId}/confirm", s.handleConfirmNote)
	mux.HandleFunc("POST /tasks/{id}/notes/{noteId}/discard", s.handleDiscardNote)
	mux.HandleFunc("POST /tasks/{id}/claim", s.handleClaimLease)
	mux.HandleFunc("POST /tasks/{id}/lease/renew", s.handleRenewLease)
	mux.HandleFunc("POST /tasks/{id}/release", s.handleReleaseLease)
	mux.HandleFunc("POST /tasks/{id}/reclaim", s.handleReclaimLease)
	mux.HandleFunc("POST /leases/release-all", s.handleReleaseAllLeases)
	mux.HandleFunc("GET /leases", s.handleListLeases)
	registryRoutes(mux, "agents", store.NewAgents(l))
	registryRoutes(mux, "capabilities", caps)
	mux.HandleFunc("POST /capabilities/{id}/health", s.handleSetCapabilityHealth)
	mux.HandleFunc("POST /capabilities/{id}/diagnose", s.handleDiagnoseCapability)
	registryRoutes(mux, "workspaces", store.NewWorkspaces(l))
	peers := store.NewPeers(l)
	registryRoutes(mux, "peers", peers)
	pairingRoutes(mux, l, peers, nil)
	deviceActivityRoutes(mux, l)
	templateRoutes(mux, l)
	sessionRoutes(mux, l)
	linkRoutes(mux, l)
	reactorCursorRoutes(mux, l)
	footprintKeepRoutes(mux, l)
	footprintCheckRoutes(mux, l)
	footprintAskRoutes(mux, l)
	footprintReceiptRoutes(mux, l)
	delegateRoutes(mux, l)
	accountAuthRoutes(mux, l)
	retroRoutes(mux, l)
	proposalRoutes(mux, l, tasks)
	configRoutes(mux, l)
	profileRoutes(mux, l)
	mux.HandleFunc("GET /metrics/cost", s.handleMetricsCost)
	mux.HandleFunc("GET /metrics/agents", s.handleMetricsAgentLeaderboard)
	mux.HandleFunc("GET /metrics/tasks", s.handleMetricsTaskOutcomes)
	mux.HandleFunc("GET /metrics/capabilities", s.handleMetricsCapabilityUsage)
	mux.HandleFunc("GET /metrics/pipelines", s.handleMetricsPipelineRuns)
	return mux
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status, code := "ok", http.StatusOK
	if err := s.db.PingContext(r.Context()); err != nil {
		status, code = "database unreachable", http.StatusServiceUnavailable
	}
	body := map[string]string{"service": "data", "status": status}
	// GET /health is open (the front door exempts it), but only `service`
	// and `status` are for anyone: where this process runs from is for the
	// token's holder (scripts/app.sh sends it).
	if localauth.FromContext(r.Context()).Kind == localauth.None {
		writeJSON(w, code, body)
		return
	}
	body["version"] = buildinfo.Version() // each service reports its own (docs/RELEASES-DESIGN.md decision 8)
	if s.ident.Root != "" {
		body["root"] = s.ident.Root
	}
	if !s.ident.StartedAt.IsZero() {
		body["started_at"] = s.ident.StartedAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("api: encode response: %v", err)
	}
}
