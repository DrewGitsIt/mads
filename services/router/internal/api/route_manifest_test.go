package api_test

import (
	"net/http/httptest"
	"testing"

	"github.com/drewkidwell/mads/services/router/internal/api"
)

// routeManifest enumerates every (method, path) pair
// ui/src/router/client.ts's FetchRouterClient calls that has a real,
// registered Router route today, deduped (several RouterClient methods
// share a route — e.g. listTasks and listAllTasks both hit GET /tasks).
// Cross-checked against client.ts by hand, not generated — keep it in sync
// whenever client.ts gains or renames a call site. This table would have
// caught the missing GET /sessions/{id} route before the session-detail
// task landed; that's what TestRouteManifestMatchesRouterClient guards
// against regressing.
var routeManifest = []struct {
	method, path, pattern string
}{
	{"GET", "/sessions/abc", "GET /sessions/{id}"},
	{"GET", "/sessions/abc/transcript", "GET /sessions/{id}/transcript"},
	{"GET", "/sessions/abc/report", "GET /sessions/{id}/report"},
	{"GET", "/sessions/abc/auth", "GET /sessions/{id}/auth"},
	{"POST", "/accounts/signed-in", "POST /accounts/signed-in"},
	{"POST", "/sessions/abc/auth/sign-in", "POST /sessions/{id}/auth/sign-in"},
	{"GET", "/sessions/abc/auth/sign-in/s1?after=2", "GET /sessions/{id}/auth/sign-in/{sid}"},
	{"POST", "/sessions/abc/auth/sign-in/s1/code", "POST /sessions/{id}/auth/sign-in/{sid}/code"},
	{"DELETE", "/sessions/abc/auth/sign-in/s1", "DELETE /sessions/{id}/auth/sign-in/{sid}"},
	// Not client.ts's: a viewer Router's own sign-in forward calls it.
	{"POST", "/sessions/abc/auth/sign-in/s1/callback", "POST /sessions/{id}/auth/sign-in/{sid}/callback"},
	{"POST", "/sign-in-forwards", "POST /sign-in-forwards"},
	{"POST", "/sessions/abc/bounce", "POST /sessions/{id}/bounce"},
	{"POST", "/sessions/abc/trust", "POST /sessions/{id}/trust"},
	{"POST", "/sessions/abc/model", "POST /sessions/{id}/model"},
	{"POST", "/sessions/abc/effort", "POST /sessions/{id}/effort"},
	{"GET", "/capabilities", "GET /capabilities"},
	{"GET", "/footprint", "GET /footprint"},
	{"POST", "/footprint/refresh", "POST /footprint/refresh"},
	{"GET", "/footprint/plan", "GET /footprint/plan"},
	{"GET", "/footprint/compare", "GET /footprint/compare"},
	{"POST", "/footprint/cleanup/plan", "POST /footprint/cleanup/plan"},
	{"POST", "/footprint/cleanup", "POST /footprint/cleanup"},
	{"GET", "/footprint/archive", "GET /footprint/archive"},
	{"POST", "/footprint/archive/restore", "POST /footprint/archive/restore"},
	{"GET", "/delegates", "GET /delegates"},
	{"GET", "/sessions/abc/delegates", "GET /sessions/{id}/delegates"},
	{"GET", "/sessions/abc/delegates/a1/transcript", "GET /sessions/{id}/delegates/{harnessId}/transcript"},
	{"GET", "/sessions/abc/tools/toolu_1/output", "GET /sessions/{id}/tools/{toolUseId}/output"},
	{"GET", "/sessions/abc/export", "GET /sessions/{id}/export"},
	{"GET", "/sessions/abc/export", "GET /sessions/{id}/export"},
	{"GET", "/tasks", "GET /tasks"},
	{"GET", "/tasks/abc", "GET /tasks/{id}"},
	{"POST", "/tasks", "POST /tasks"},
	{"PUT", "/tasks/abc", "PUT /tasks/{id}"},
	{"POST", "/tasks/abc/confirm", "POST /tasks/{id}/confirm"},
	{"POST", "/tasks/abc/discard", "POST /tasks/{id}/discard"},
	{"POST", "/tasks/import", "POST /tasks/import"},
	{"GET", "/tasks/cycles", "GET /tasks/cycles"},
	{"POST", "/tasks/abc/notes", "POST /tasks/{id}/notes"},
	{"POST", "/tasks/abc/notes/1/confirm", "POST /tasks/{id}/notes/{noteId}/confirm"},
	{"POST", "/tasks/abc/notes/1/discard", "POST /tasks/{id}/notes/{noteId}/discard"},
	{"GET", "/sessions/abc/files", "GET /sessions/{id}/files"},
	{"GET", "/sessions/abc/commits", "GET /sessions/{id}/commits"},
	{"GET", "/sessions/abc/commits/def/diff", "GET /sessions/{id}/commits/{hash}/diff"},
	{"GET", "/sessions/abc/changes", "GET /sessions/{id}/changes"},
	{"GET", "/sessions/abc/changeset", "GET /sessions/{id}/changeset"},
	{"POST", "/sessions/abc/changeset/delete-scratch", "POST /sessions/{id}/changeset/delete-scratch"},
	{"GET", "/sessions/abc/tool-diff", "GET /sessions/{id}/tool-diff"},
	{"GET", "/sessions/abc/worktree", "GET /sessions/{id}/worktree"},
	{"POST", "/sessions/abc/worktree/refresh", "POST /sessions/{id}/worktree/refresh"},
	{"POST", "/sessions/abc/commit", "POST /sessions/{id}/commit"},
	{"POST", "/sessions/abc/commit/undo", "POST /sessions/{id}/commit/undo"},
	{"POST", "/sessions/abc/commit/draft", "POST /sessions/{id}/commit/draft"},
	{"POST", "/sessions/abc/land", "POST /sessions/{id}/land"},
	{"GET", "/events", "GET /events"},
	{"GET", "/events/head", "GET /events/head"},
	{"GET", "/sessions", "GET /sessions"},
	{"POST", "/sessions", "POST /sessions"},
	{"POST", "/sessions/validate", "POST /sessions/validate"},
	{"GET", "/fs/dirs", "GET /fs/dirs"},
	{"GET", "/config", "GET /config"},
	{"PUT", "/config", "PUT /config"},
	{"GET", "/fast-model/status", "GET /fast-model/status"},
	{"GET", "/profiles", "GET /profiles"},
	{"POST", "/profiles", "POST /profiles"},
	{"PUT", "/profiles/abc", "PUT /profiles/{id}"},
	{"DELETE", "/profiles/abc", "DELETE /profiles/{id}"},
	{"POST", "/profiles/abc/activate", "POST /profiles/{id}/activate"},
	{"GET", "/credentials", "GET /credentials"},
	{"POST", "/credentials", "POST /credentials"},
	{"DELETE", "/credentials/abc", "DELETE /credentials/{name}"},
	{"GET", "/credentials/env-candidates", "GET /credentials/env-candidates"},
	{"POST", "/credentials/import", "POST /credentials/import"},
	{"GET", "/imports/conversations", "GET /imports/conversations"},
	{"POST", "/imports/conversations", "POST /imports/conversations"},
	{"GET", "/preflight", "GET /preflight"},
	{"GET", "/harnesses", "GET /harnesses"},
	{"POST", "/harnesses/rescan", "POST /harnesses/rescan"},
	{"PUT", "/harnesses/goose/pin", "PUT /harnesses/{id}/pin"},
	{"DELETE", "/harnesses/goose/pin", "DELETE /harnesses/{id}/pin"},
	{"GET", "/harnesses/updates", "GET /harnesses/updates"},
	{"POST", "/harnesses/goose/update", "POST /harnesses/{id}/update"},
	{"GET", "/harnesses/goose/update", "GET /harnesses/{id}/update"},
	{"DELETE", "/harnesses/goose/update", "DELETE /harnesses/{id}/update"},
	{"GET", "/version", "GET /version"},
	{"POST", "/update/check", "POST /update/check"},
	{"GET", "/update/internal/busy", "GET /update/internal/busy"},
	// A viewer's own router calls these on a peer (ui/src/router/updateRemote.ts).
	{"POST", "/update/remote", "POST /update/remote"},
	{"GET", "/update/remote/u1?after=2", "GET /update/remote/{id}"},
	{"DELETE", "/update/remote/u1", "DELETE /update/remote/{id}"},
	{"GET", "/providers", "GET /providers"},
	{"GET", "/providers/behaviors", "GET /providers/behaviors"},
	{"GET", "/providers/openai/models", "GET /providers/{name}/models"},
	{"GET", "/metrics/cost", "GET /metrics/cost"},
	{"GET", "/metrics/agents", "GET /metrics/agents"},
	{"GET", "/metrics/tasks", "GET /metrics/tasks"},
	{"GET", "/metrics/capabilities", "GET /metrics/capabilities"},
	{"GET", "/metrics/pipelines", "GET /metrics/pipelines"},
	{"GET", "/templates", "GET /templates"},
	{"POST", "/templates", "POST /templates"},
	{"PUT", "/templates/abc", "PUT /templates/{id}"},
	{"DELETE", "/templates/abc", "DELETE /templates/{id}"},
	{"POST", "/templates/validate", "POST /templates/validate"},
	{"POST", "/templates/validate-all", "POST /templates/validate-all"},
	{"GET", "/workspaces", "GET /workspaces"},
	{"POST", "/workspaces", "POST /workspaces"},
	{"PUT", "/workspaces/abc", "PUT /workspaces/{id}"},
	{"DELETE", "/workspaces/abc", "DELETE /workspaces/{id}"},
	{"GET", "/agents", "GET /agents"},
	{"POST", "/agents", "POST /agents"},
	{"PUT", "/agents/abc", "PUT /agents/{id}"},
	{"DELETE", "/agents/abc", "DELETE /agents/{id}"},
	{"POST", "/agents/generate", "POST /agents/generate"},
	{"POST", "/agents/describe", "POST /agents/describe"},
	{"POST", "/agents/suggest-capabilities", "POST /agents/suggest-capabilities"},
	{"POST", "/agents/refine", "POST /agents/refine"},
	{"GET", "/capabilities/abc", "GET /capabilities/{id}"},
	{"POST", "/capabilities", "POST /capabilities"},
	{"PUT", "/capabilities/abc", "PUT /capabilities/{id}"},
	{"DELETE", "/capabilities/abc", "DELETE /capabilities/{id}"},
	{"POST", "/capabilities/abc/diagnose", "POST /capabilities/{id}/diagnose"},
	{"GET", "/retros", "GET /retros"},
	{"GET", "/retros/abc", "GET /retros/{id}"},
	{"POST", "/retros", "POST /retros"},
	{"POST", "/retros/abc/dpas/def/accept", "POST /retros/{id}/dpas/{dpaId}/accept"},
	{"POST", "/retros/abc/dpas/def/reject", "POST /retros/{id}/dpas/{dpaId}/reject"},
	{"POST", "/retros/abc/follow-up-session", "POST /retros/{id}/follow-up-session"},
	{"POST", "/jobs/abc/cancel", "POST /jobs/{id}/cancel"},
	{"POST", "/pipelines", "POST /pipelines"},
	{"POST", "/pipelines/abc/cancel", "POST /pipelines/{id}/cancel"},
	{"GET", "/sessions/abc/pipeline/pickup", "GET /sessions/{id}/pipeline/pickup"},
	{"POST", "/tasks/abc/retry", "POST /tasks/{id}/retry"},
	{"GET", "/registry/index", "GET /registry/index"},
	{"POST", "/registry/install", "POST /registry/install"},
	{"POST", "/registry/update", "POST /registry/update"},
	{"POST", "/registry/publish", "POST /registry/publish"},
	{"POST", "/sessions/abc/messages", "POST /sessions/{id}/messages"},
	{"GET", "/sessions/abc/held-updates", "GET /sessions/{id}/held-updates"},
	{"POST", "/sessions/abc/held-updates/deliver", "POST /sessions/{id}/held-updates/deliver"},
	{"POST", "/link-digests/discard", "POST /link-digests/discard"},
	{"POST", "/link-digests/restore", "POST /link-digests/restore"},
	{"POST", "/sessions/abc/interrupt", "POST /sessions/{id}/interrupt"},
	{"POST", "/sessions/abc/compact", "POST /sessions/{id}/compact"},
	{"GET", "/sessions/abc/queue", "GET /sessions/{id}/queue"},
	{"DELETE", "/sessions/abc/queue/q_1", "DELETE /sessions/{id}/queue/{qid}"},
	{"GET", "/sessions/abc/output", "GET /sessions/{id}/output"},
	{"POST", "/sessions/abc/transport", "POST /sessions/{id}/transport"},
	{"GET", "/sessions/abc/transport", "GET /sessions/{id}/transport"},
	{"POST", "/sessions/abc/input", "POST /sessions/{id}/input"},
	{"POST", "/sessions/abc/resize", "POST /sessions/{id}/resize"},
	{"POST", "/sessions/abc/terminate", "POST /sessions/{id}/terminate"},
	{"POST", "/sessions/abc/resume", "POST /sessions/{id}/resume"},
	{"DELETE", "/sessions/abc", "DELETE /sessions/{id}"},
	{"GET", "/permission-requests", "GET /permission-requests"},
	{"GET", "/sessions/abc/permission-requests", "GET /sessions/{id}/permission-requests"},
	{"POST", "/sessions/abc/permission-requests/def/resolve", "POST /sessions/{id}/permission-requests/{reqId}/resolve"},
	{"GET", "/proposals", "GET /proposals"},
	{"POST", "/proposals/abc/approve", "POST /proposals/{id}/approve"},
	{"POST", "/proposals/abc/dismiss", "POST /proposals/{id}/dismiss"},
}

// knownGapRoutes are RouterClient (ui/src/router/client.ts) call sites that
// don't have a registered Router route yet — documented forward-built
// contracts the frontend is built ahead of, not bugs. If one of these ever
// gets a real route registered, TestKnownGapRoutesStillUnregistered fails
// and the row should move to routeManifest instead.
var knownGapRoutes = []struct {
	method, path, pattern, reason string
}{
	{"GET", "/mentionables", "GET /mentionables", "getMentionables, not built"},
}

// TestRouteManifestMatchesRouterClient introspects the mux directly via
// (*http.ServeMux).Handler rather than issuing real HTTP requests — a real
// request to GET /events would hang on the SSE handler.
func TestRouteManifestMatchesRouterClient(t *testing.T) {
	mux := api.NewMux(api.Options{})
	for _, tc := range routeManifest {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		_, gotPattern := mux.Handler(req)
		if gotPattern != tc.pattern {
			t.Errorf("%s %s: mux resolved pattern %q, want %q (ui/src/router/client.ts calls this route — see route_manifest_test.go)", tc.method, tc.path, gotPattern, tc.pattern)
		}
	}
}

func TestKnownGapRoutesStillUnregistered(t *testing.T) {
	mux := api.NewMux(api.Options{})
	for _, tc := range knownGapRoutes {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		_, gotPattern := mux.Handler(req)
		if gotPattern == tc.pattern {
			t.Errorf("%s %s is now a registered API route — move this row from knownGapRoutes to routeManifest in route_manifest_test.go (%s)", tc.method, tc.path, tc.reason)
		}
	}
}
