// Package api is the Router's HTTP surface (spec §15) — the UI's single
// entry point for session and pipeline lifecycle. Every mutation goes
// through the Supervisor (child process spawn/kill) and the Data Service
// (via dataclient); the Router holds no state of its own beyond the
// Supervisor's in-memory child registry.
package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/buildinfo"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/credstore"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/preflight"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/pkg/repostate"
	"github.com/drewkidwell/mads/pkg/vault"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/attachments"
	"github.com/drewkidwell/mads/services/router/internal/dircomplete"
	"github.com/drewkidwell/mads/services/router/internal/gitstate"
	"github.com/drewkidwell/mads/services/router/internal/harnessaction"
	"github.com/drewkidwell/mads/services/router/internal/hostupdate"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/modelcatalog"
	"github.com/drewkidwell/mads/services/router/internal/signin"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

type server struct {
	home                 string
	repoState            *repostate.Service
	gitState             *gitstate.Service
	data                 *dataclient.Client
	sup                  *supervisor.Supervisor
	jobs                 *job.Runner
	providers            *provider.Registry
	creds                *credstore.Store
	preflight            preflight.Checker
	harnesses            *harnessinv.Service
	harnessActions       *harnessaction.Actions
	installed            func(provider string) (bool, string)
	vaultRefs            *vault.RefStore
	vaultSources         []vault.Source
	registry             *registryclient.Client
	version              string
	runsDir              string
	attachments          *attachments.Store
	fastModelFlagBaseURL string
	models               *modelcatalog.Catalog
	routerURL            string
	deviceName           string
	root                 string
	uiDist               string
	startedAt            time.Time
	// wakeLocks holds one *sync.Mutex per session ID, serializing
	// ensureSession's check-then-spawn so concurrent wakers (a composer send
	// racing a job's WakeSession, or several signal jobs for one dormant
	// session) start at most one child.
	wakeLocks sync.Map
	// importMu serializes conversation imports (imports.go): the scan-then-
	// create is not atomic, so two at once would both import everything.
	importMu sync.Mutex
	// reportPreflight caches the preflight run GET /sessions/{id}/report
	// reads harness versions from (report.go).
	reportPreflight preflightMemo
	// changesets caches recent change sets for the working-diff gate
	// (changeset.go).
	changesets changeSetCache
	// footprint holds the Footprint snapshot and its refresh job
	// (footprint.go).
	footprint *Footprint
	// tokens, codes and scoped are the local front door's state
	// (frontdoor.go); nil disables /auth/* and scoped-token revocation.
	tokens *localauth.Store
	scoped *localauth.Registry
	// dirs answers GET /fs/dirs (fsdirs.go); it remembers which folders
	// timed out.
	dirs *dircomplete.Completer
	// signIns runs headless sign-ins (signin.go); nil answers their routes
	// with 503. forwards are this device's callback forwards for sign-ins
	// on other devices, reaching them through self.
	signIns *signin.Runner
	// remoteUpdates is the runner for updates paired devices ask for.
	remoteUpdates *hostupdate.Runner
	forwards      *signin.Forwards
	self          *selfHandler
	updateURL     string // the Update Service
}

// Options bundles server's dependencies so New takes a single argument —
// Wave 7 grew New's parameter list to 11 positional args one field at a
// time, which caused merge conflicts on every wave that added one. Add new
// dependencies as a field here, not a New parameter.
//
// Creds may be nil (credential endpoints degrade to 503); a nil Preflight
// defaults to preflight.StubChecker{} — W7.3's real implementation does not
// exist yet. VaultRefs may be nil (vault-ref endpoints degrade to 503);
// VaultSources may be nil or empty (GET /credentials/vault-sources reports
// no sources). StaticHandler serves the built UI at "/" (see
// internal/static); nil defaults to http.NotFoundHandler(), matching the
// prior behavior of having no "/" route at all. Registry may be nil
// (registry endpoints return a clear error).
type Options struct {
	Data      *dataclient.Client
	Sup       *supervisor.Supervisor
	Jobs      *job.Runner
	Providers *provider.Registry
	Creds     *credstore.Store
	Preflight preflight.Checker
	// Installed reports whether a provider's binary is on this machine
	// (preflight.ProviderInstalled); nil reports every provider installed.
	Installed func(provider string) (bool, string)
	// Harnesses is the device's harness inventory (GET /harnesses and
	// friends). Nil answers those routes with 503.
	Harnesses *harnessinv.Service
	// HarnessActions runs pins and updates through hostaction; nil with
	// Harnesses set builds one that records no milestones (tests).
	HarnessActions *harnessaction.Actions
	VaultRefs      *vault.RefStore
	VaultSources   []vault.Source
	StaticHandler  http.Handler
	Version        string
	Registry       *registryclient.Client
	RunsDir        string
	// Attachments stores files pasted, dropped or picked into a composer.
	// Nil answers the attachment routes with 503.
	Attachments *attachments.Store
	// FastModelFlagBaseURL mirrors main.go's -fastmodel-base-url flag value —
	// GET /fast-model/status needs it for the same unset-mode fallback
	// fastModelDynamicConfig applies, so a pre-mode-selector flag-only
	// endpoint reports as "endpoint", not "provider".
	FastModelFlagBaseURL string
	// Models is the discovered-model cache. Nil is tolerated: the models
	// endpoint falls back to calling the provider's discovery inline, the
	// pre-cache behavior.
	Models *modelcatalog.Catalog
	// DeviceName is how messages name this device ("pop-os's keyring is
	// locked"): its mesh name. Empty says "this device".
	DeviceName string
	// RouterURL is this Router's own base URL, printed into the shell
	// commands a new leader is given while its orchestrate tools are
	// pending. Empty leaves -router off those commands (the CLI's default).
	RouterURL string
	// Root, UIDist and StartedAt are reported on GET /health so a launcher
	// (scripts/app.sh) can tell a Router started from this checkout from
	// one left running by another — which would serve that checkout's UI
	// and backend without saying so. Root is the absolute cwd the Router
	// was launched from, UIDist the absolute path it serves the UI from.
	// Zero values are omitted from the response. Root is also every Config
	// response's fallback_dir: Session Service children inherit this cwd,
	// so it's where a session with no Dir starts.
	Root      string
	UIDist    string
	StartedAt time.Time

	// Footprint is the Footprint service (footprint.go): main builds it so
	// it can run the archive retention sweep and close it at shutdown. Nil
	// builds one over Data and Sup with no persistence.
	Footprint *Footprint
	// RepoState keeps branch facts per repo current (pkg/repostate,
	// docs/COMMIT-LAND-PUSH-DESIGN.md D10). Nil computes them on every
	// request and watches nothing.
	RepoState *repostate.Service
	// GitState keeps each session's git-derived state for GET /changeset
	// and GET /repos (docs/GIT-STATE-DESIGN.md); NewMux binds the Router's
	// computes to it. Nil: one of its own, following no events (reads,
	// refreshes and repo changes still recompute), announcing through Data.
	GitState *gitstate.Service
	// Home is $MADS_HOME, for mergiraf's state when landing a worktree mads
	// didn't make. Empty lands without mergiraf there.
	Home string
	// Tokens is the install token, Scoped the session-scoped tokens
	// (docs/LOCAL-FRONT-DOOR-DESIGN.md). Nil Scoped means there are none to
	// revoke.
	Tokens *localauth.Store
	Scoped *localauth.Registry

	// UpdateURL is the Update Service's base URL: /update/* is proxied
	// there (docs/RELEASES-DESIGN.md). Empty: those routes answer 503.
	UpdateURL string

	// Devices serves /devices/... (mesh.Manager.Devices); nil answers 503.
	Devices http.Handler

	// Notifications serves GET /notifications/stream (notify.Hub); nil
	// answers 503.
	Notifications http.Handler

	// Dirs answers GET /fs/dirs, the folder pill's completions. Nil: one
	// over this host's home folder and platform rules.
	Dirs *dircomplete.Completer

	// SignIns runs sign-ins headless (NewSignIns,
	// docs/SIGNIN-ANYWHERE-DESIGN.md). Nil answers their routes with 503.
	SignIns *signin.Runner
	// RemoteUpdates runs updates a paired admin device asks of this host
	// (NewRemoteUpdates); nil serves none.
	RemoteUpdates *hostupdate.Runner

	// OriginAllowed says which browser pages CORS lets call the Router —
	// the same list localguard enforces in front of it (main.go). Nil
	// grants none.
	OriginAllowed func(origin string) bool

	// self is the whole stack below the front door, as NewHandler builds
	// it (mesh routing included), for requests the Router makes to its own
	// routes. Unset (New), the route table alone.
	self *selfHandler
}

// New returns the Router's HTTP handler. See Options's doc for the
// nil-tolerant behavior of individual fields.
func New(opts Options) http.Handler {
	allowed := opts.OriginAllowed
	if allowed == nil {
		allowed = func(string) bool { return false }
	}
	mux := NewMux(opts)
	return withCORS(allowed, withNoStore(Classify(mux, nil), mux))
}

// NewMux builds the Router's route table without the CORS wrapper. Exported
// so tests (route_manifest_test.go) can introspect registered routes via
// (*http.ServeMux).Handler without going over HTTP — New's CORS wrapper
// hides the underlying *http.ServeMux from callers.
func NewMux(opts Options) *http.ServeMux {
	if opts.Harnesses != nil && opts.HarnessActions == nil {
		opts.HarnessActions = harnessaction.New(opts.Harnesses, nil)
	}
	if opts.Preflight == nil {
		opts.Preflight = preflight.StubChecker{}
	}
	if opts.StaticHandler == nil {
		opts.StaticHandler = http.NotFoundHandler()
	}
	s := &server{data: opts.Data, sup: opts.Sup, jobs: opts.Jobs, providers: opts.Providers, creds: opts.Creds, preflight: opts.Preflight, harnesses: opts.Harnesses, harnessActions: opts.HarnessActions, installed: opts.Installed, vaultRefs: opts.VaultRefs, vaultSources: opts.VaultSources, version: opts.Version, registry: opts.Registry, runsDir: opts.RunsDir, attachments: opts.Attachments, fastModelFlagBaseURL: opts.FastModelFlagBaseURL, models: opts.Models, routerURL: opts.RouterURL, deviceName: opts.DeviceName, root: opts.Root, uiDist: opts.UIDist, startedAt: opts.StartedAt, repoState: opts.RepoState, gitState: opts.GitState, home: opts.Home, tokens: opts.Tokens, scoped: opts.Scoped, dirs: opts.Dirs, signIns: opts.SignIns, remoteUpdates: opts.RemoteUpdates, self: opts.self, updateURL: opts.UpdateURL}
	if s.dirs == nil {
		s.dirs = &dircomplete.Completer{}
	}
	if s.self == nil {
		s.self = &selfHandler{}
	}
	s.forwards = signin.NewForwards(s.relay, 0)
	if s.gitState == nil {
		s.gitState = gitstate.New(gitstate.Options{Emit: s.emitGitState})
	}
	s.gitState.Bind(s.gitStateComputers())
	s.footprint = opts.Footprint
	if s.footprint == nil {
		s.footprint = NewFootprint(FootprintOptions{Data: opts.Data, Sup: opts.Sup, Providers: opts.Providers})
	}
	// Ask the session wakes sessions the way a composer send does.
	s.footprint.BindAskSender(askSender{s})
	if opts.Jobs != nil && opts.Sup != nil {
		// Job bodies that must reach a dormant session (job.Deps.Waker) wake
		// it through the same path a composer send uses.
		opts.Jobs.SetWaker(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /version", s.handleVersion)
	mux.HandleFunc("GET /children", s.handleListChildren)
	mux.HandleFunc("POST /update/check", s.handleUpdateProxy)
	mux.HandleFunc("GET /update/status", s.handleUpdateProxy)
	mux.HandleFunc("GET /update/behind", s.handleUpdateProxy)
	mux.HandleFunc("POST /update/stage", s.handleUpdateProxy)
	mux.HandleFunc("POST /update/apply", s.handleUpdateProxy)
	mux.HandleFunc("DELETE /update/apply", s.handleUpdateProxy)
	mux.HandleFunc("POST /update/app/install", s.handleUpdateProxy)
	mux.HandleFunc("POST /update/countdown", s.handleUpdateProxy)
	mux.HandleFunc("POST /update/remote", s.handleStartRemoteUpdate)
	mux.HandleFunc("GET /update/remote/{id}", s.handleGetRemoteUpdate)
	mux.HandleFunc("DELETE /update/remote/{id}", s.handleCancelRemoteUpdate)
	mux.HandleFunc("GET /update/internal/busy", s.handleUpdateBusy)
	mux.HandleFunc("POST /sessions", s.handleCreateSession)
	mux.HandleFunc("GET /sessions/defaults", s.handleSessionDefaults)
	mux.HandleFunc("POST /sessions/validate", s.handleValidateSession)
	mux.HandleFunc("GET /fs/dirs", s.handleFSDirs)
	mux.HandleFunc("POST /sessions/{id}/terminate", s.handleTerminateSession)
	mux.HandleFunc("POST /sessions/{id}/resume", s.handleResumeSession)
	mux.HandleFunc("POST /sessions/{id}/bounce", s.handleBounceSession)
	mux.HandleFunc("POST /sessions/{id}/rename", s.handleRenameSession)
	mux.HandleFunc("POST /sessions/{id}/aside", s.handleSetSessionAside)
	mux.HandleFunc("POST /sessions/{id}/rail-rank", s.handleSetSessionRailRank)
	mux.HandleFunc("POST /sessions/{id}/trust", s.handleSetSessionTrust)
	mux.HandleFunc("POST /sessions/{id}/model", s.handleSetSessionModel)
	mux.HandleFunc("POST /sessions/{id}/effort", s.handleSetSessionEffort)
	mux.HandleFunc("DELETE /sessions/{id}", s.handleDeleteSession)
	mux.HandleFunc("POST /sessions/{id}/messages", s.handleSessionMessages)
	mux.HandleFunc("GET /sessions/{id}/held-updates", s.handleHeldUpdates)
	mux.HandleFunc("POST /sessions/{id}/held-updates/deliver", s.handleDeliverHeld)
	mux.HandleFunc("POST /link-digests/discard", s.handleDiscardHeld)
	mux.HandleFunc("POST /link-digests/restore", s.handleRestoreHeld)
	mux.HandleFunc("POST /sessions/{id}/attachments", s.handleUploadAttachment(s.sessionAttachmentOwner))
	mux.HandleFunc("GET /sessions/{id}/attachments/{aid}", s.handleGetAttachment(s.sessionAttachmentOwner))
	mux.HandleFunc("GET /sessions/{id}/attachments/{aid}/thumbnail", s.handleGetAttachmentThumbnail(s.sessionAttachmentOwner))
	mux.HandleFunc("DELETE /sessions/{id}/attachments/{aid}", s.handleDeleteAttachment(s.sessionAttachmentOwner))
	mux.HandleFunc("POST /attachment-drafts/{id}/attachments", s.handleUploadAttachment(s.draftAttachmentOwner))
	mux.HandleFunc("GET /attachment-drafts/{id}/attachments/{aid}", s.handleGetAttachment(s.draftAttachmentOwner))
	mux.HandleFunc("GET /attachment-drafts/{id}/attachments/{aid}/thumbnail", s.handleGetAttachmentThumbnail(s.draftAttachmentOwner))
	mux.HandleFunc("DELETE /attachment-drafts/{id}/attachments/{aid}", s.handleDeleteAttachment(s.draftAttachmentOwner))
	mux.HandleFunc("GET /sessions/{id}/queue", s.handleSessionQueue)
	mux.HandleFunc("DELETE /sessions/{id}/queue/{qid}", s.handleSessionCancelQueued)
	mux.HandleFunc("POST /sessions/{id}/interrupt", s.handleSessionInterrupt)
	mux.HandleFunc("POST /sessions/{id}/compact", s.handleSessionCompact)
	mux.HandleFunc("POST /sessions/{id}/transport", s.handleSessionTransport)
	mux.HandleFunc("GET /sessions/{id}/transport", s.handleGetSessionTransport)
	mux.HandleFunc("POST /sessions/{id}/input", s.handleSessionInput)
	mux.HandleFunc("POST /sessions/{id}/resize", s.handleSessionResize)
	mux.HandleFunc("GET /permission-requests", s.handleAllPermissionRequests)
	mux.HandleFunc("GET /sessions/{id}/permission-requests", s.handleSessionPermissionRequests)
	mux.HandleFunc("POST /sessions/{id}/permission-requests/{reqId}/resolve", s.handleSessionResolvePermission)
	mux.HandleFunc("POST /pipelines", s.handleStartPipeline)
	mux.HandleFunc("POST /pipelines/{id}/cancel", s.handleCancelPipeline)
	mux.HandleFunc("GET /events", s.handleEvents)
	mux.HandleFunc("GET /events/head", s.handleEventsHead)
	mux.HandleFunc("GET /sessions/{id}/output", s.handleSessionOutput)
	mux.HandleFunc("GET /pipelines/{id}/output", s.handlePipelineOutput)
	mux.HandleFunc("GET /sessions/{id}/pipeline/tasks/{taskId}/output", s.handlePipelineTaskOutput)
	mux.HandleFunc("GET /sessions/{id}/pipeline/tasks/{taskId}/turns", s.handlePipelineTaskTurns)
	mux.HandleFunc("GET /sessions/{id}/pipeline/pickup", s.handlePipelinePickup)
	mux.HandleFunc("POST /agents/generate", s.handleGenerateAgent)
	mux.HandleFunc("GET /agents/{id}", s.handleGetAgent)
	mux.HandleFunc("POST /agents", s.handleCreateAgent)
	mux.HandleFunc("PUT /agents/{id}", s.handleUpdateAgent)
	mux.HandleFunc("DELETE /agents/{id}", s.handleDeleteAgent)
	mux.HandleFunc("POST /agents/describe", s.handleDescribeAgent)
	mux.HandleFunc("POST /agents/suggest-capabilities", s.handleSuggestCapabilities)
	mux.HandleFunc("POST /agents/refine", s.handleRefineAgent)
	mux.HandleFunc("GET /capabilities", s.handleListCapabilities)
	mux.HandleFunc("GET /capabilities/{id}", s.handleGetCapability)
	mux.HandleFunc("POST /capabilities", s.handleCreateCapability)
	mux.HandleFunc("PUT /capabilities/{id}", s.handleUpdateCapability)
	mux.HandleFunc("DELETE /capabilities/{id}", s.handleDeleteCapability)
	mux.HandleFunc("POST /capabilities/{id}/diagnose", s.handleDiagnoseCapability)
	mux.HandleFunc("GET /workspaces/{id}", s.handleGetWorkspace)
	mux.HandleFunc("POST /workspaces", s.handleCreateWorkspace)
	mux.HandleFunc("PUT /workspaces/{id}", s.handleUpdateWorkspace)
	mux.HandleFunc("DELETE /workspaces/{id}", s.handleDeleteWorkspace)
	mux.HandleFunc("GET /templates", s.handleListTemplates)
	mux.HandleFunc("GET /templates/{id}", s.handleGetTemplate)
	mux.HandleFunc("POST /templates", s.handleCreateTemplate)
	mux.HandleFunc("PUT /templates/{id}", s.handleUpdateTemplate)
	mux.HandleFunc("DELETE /templates/{id}", s.handleDeleteTemplate)
	mux.HandleFunc("POST /templates/validate", s.handleValidateTemplate)
	mux.HandleFunc("POST /templates/validate-all", s.handleValidateAllTemplates)
	mux.HandleFunc("POST /retros", s.handleStartRetro)
	mux.HandleFunc("POST /jobs/{id}/cancel", s.handleCancelJob)
	mux.HandleFunc("POST /retros/{id}/follow-up-session", s.handleRetroFollowUpSession)
	mux.HandleFunc("GET /retros", s.handleListRetros)
	mux.HandleFunc("GET /retros/{id}", s.handleGetRetro)
	mux.HandleFunc("POST /retros/{id}/dpas/{dpaId}/accept", s.handleAcceptDPA)
	mux.HandleFunc("POST /retros/{id}/dpas/{dpaId}/reject", s.handleRejectDPA)
	mux.HandleFunc("POST /tasks", s.handleCreateTask)
	mux.HandleFunc("POST /tasks/import", s.handleImportTasks)
	mux.HandleFunc("POST /tasks/suggest-capabilities", s.handleSuggestTaskCapabilities)
	mux.HandleFunc("GET /tasks", s.handleListTasks)
	mux.HandleFunc("GET /tasks/cycles", s.handleTaskCycles)
	mux.HandleFunc("GET /tasks/{id}", s.handleGetTask)
	mux.HandleFunc("PUT /tasks/{id}", s.handleUpdateTask)
	mux.HandleFunc("POST /tasks/{id}/confirm", s.handleConfirmTask)
	mux.HandleFunc("POST /tasks/{id}/discard", s.handleDiscardTask)
	mux.HandleFunc("POST /tasks/{id}/notes", s.handleAddNote)
	mux.HandleFunc("POST /tasks/{id}/notes/{noteId}/confirm", s.handleConfirmNote)
	mux.HandleFunc("POST /tasks/{id}/notes/{noteId}/discard", s.handleDiscardNote)
	mux.HandleFunc("GET /proposals", s.handleListProposals)
	mux.HandleFunc("POST /proposals/{id}/approve", s.handleApproveProposal)
	mux.HandleFunc("POST /proposals/{id}/dismiss", s.handleDismissProposal)
	mux.HandleFunc("POST /links", s.requireLinkedSessions(s.handleCreateLink))
	mux.HandleFunc("GET /links", s.requireLinkedSessions(s.handleListLinks))
	mux.HandleFunc("GET /links/{id}", s.requireLinkedSessions(s.handleGetLink))
	mux.HandleFunc("PUT /links/{id}", s.requireLinkedSessions(s.handleUpdateLink))
	mux.HandleFunc("DELETE /links/{id}", s.requireLinkedSessions(s.handleDeleteLink))
	mux.HandleFunc("GET /sessions/{id}/links", s.requireLinkedSessions(s.handleListSessionLinks))
	mux.HandleFunc("GET /footprint", s.footprint.handleGet)
	mux.HandleFunc("POST /footprint/refresh", s.footprint.handleRefresh)
	mux.HandleFunc("GET /footprint/plan", s.footprint.handlePlan)
	mux.HandleFunc("GET /footprint/compare", s.footprint.handleCompare)
	mux.HandleFunc("POST /footprint/cleanup/plan", s.footprint.handleCleanupPlan)
	mux.HandleFunc("POST /footprint/cleanup", s.footprint.handleCleanup)
	mux.HandleFunc("GET /footprint/archive", s.footprint.handleArchive)
	mux.HandleFunc("POST /footprint/archive/restore", s.footprint.handleRestore)
	mux.HandleFunc("PUT /footprint/keeps", s.footprint.handlePutKeep)
	mux.HandleFunc("DELETE /footprint/keeps", s.footprint.handleDeleteKeep)
	mux.HandleFunc("POST /footprint/ask", s.footprint.handleAsk)
	mux.HandleFunc("POST /sessions/{id}/footprint/reply", s.ownSession(s.footprint.handleFootprintReply))
	mux.HandleFunc("GET /footprint/receipts", s.footprint.handleReceipts)
	mux.HandleFunc("POST /footprint/receipts/undo", s.footprint.handleUndo)
	mux.HandleFunc("GET /delegates", s.handleListDelegates)
	mux.HandleFunc("GET /sessions/{id}/delegates", s.handleListSessionDelegates)
	mux.HandleFunc("GET /sessions/{id}/delegates/{harnessId}/transcript", s.handleDelegateTranscript)
	mux.HandleFunc("GET /sessions/{id}/tools/{toolUseId}/output", s.handleBackgroundOutput)
	mux.HandleFunc("GET /sessions/{id}/export", s.handleExportSession)
	mux.HandleFunc("POST /links/{id}/inject", s.requireLinkedSessions(s.handleLinkInject))
	mux.HandleFunc("GET /sessions/{id}/orchestrate/subjects", s.ownSession(s.requireLinkedSessions(s.handleOrchestrateSubjects)))
	mux.HandleFunc("GET /sessions/{id}/orchestrate/summary", s.ownSession(s.requireLinkedSessions(s.handleOrchestrateSummary)))
	mux.HandleFunc("GET /sessions/{id}/orchestrate/turns", s.ownSession(s.requireLinkedSessions(s.handleOrchestrateGetTurns)))
	mux.HandleFunc("POST /sessions/{id}/orchestrate/attention", s.ownSession(s.requireLinkedSessions(s.handleOrchestrateSetAttention)))
	mux.HandleFunc("POST /sessions/{id}/orchestrate/mailbox", s.ownSession(s.requireLinkedSessions(s.handleOrchestrateDrainMailbox)))
	mux.HandleFunc("POST /links/{id}/orchestrate/message", s.ownLink(s.requireLinkedSessions(s.handleOrchestrateMessage)))
	mux.HandleFunc("GET /sessions/{id}/files", s.handleSessionFiles)
	mux.HandleFunc("GET /sessions/{id}/commits", s.handleSessionCommits)
	mux.HandleFunc("GET /sessions/{id}/commits/{hash}/diff", s.handleSessionCommitDiff)
	mux.HandleFunc("GET /sessions/{id}/changes", s.handleSessionWorkingDiff)
	mux.HandleFunc("GET /sessions/{id}/changeset", s.handleSessionChangeSet)
	mux.HandleFunc("POST /sessions/{id}/changeset/delete-scratch", s.handleSessionDeleteScratch)
	mux.HandleFunc("GET /sessions/{id}/worktree", s.handleSessionWorktree)
	mux.HandleFunc("GET /sessions/{id}/commit-plan", s.handleSessionCommitPlan)
	mux.HandleFunc("POST /sessions/{id}/move", s.handleSessionMove)
	mux.HandleFunc("GET /sessions/{id}/push", s.handleSessionPushPreview)
	mux.HandleFunc("GET /sessions/{id}/repos", s.handleSessionRepos)
	mux.HandleFunc("GET /sessions/{id}/land", s.handleSessionLandPreview)
	mux.HandleFunc("POST /sessions/{id}/land/draft", s.handleSessionLandDraft)
	mux.HandleFunc("GET /repos/state", s.handleRepoState)
	mux.HandleFunc("POST /sessions/{id}/push", s.handleSessionPush)
	mux.HandleFunc("GET /sessions/{id}/move/folders", s.handleSessionMoveFolders)
	mux.HandleFunc("POST /sessions/{id}/worktree/refresh", s.handleSessionWorktreeRefresh)
	mux.HandleFunc("POST /sessions/{id}/commit", s.handleSessionCommit)
	mux.HandleFunc("POST /sessions/{id}/commit/undo", s.handleSessionUndoCommit)
	mux.HandleFunc("POST /sessions/{id}/commit/draft", s.handleSessionCommitDraft)
	mux.HandleFunc("POST /sessions/{id}/land", s.handleSessionLand)
	mux.HandleFunc("GET /sessions/{id}/tool-diff", s.handleSessionToolDiff)
	mux.HandleFunc("GET /sessions/{id}/transcript", s.handleSessionTranscript)
	mux.HandleFunc("GET /sessions/{id}/report", s.handleSessionReport)
	mux.HandleFunc("GET /sessions/{id}/auth", s.handleSessionAuth)
	mux.HandleFunc("POST /accounts/signed-in", s.handleAccountSignedIn)
	mux.HandleFunc("POST /sessions/{id}/auth/sign-in", s.handleStartSignIn)
	mux.HandleFunc("GET /sessions/{id}/auth/sign-in/{sid}", s.handleGetSignIn)
	mux.HandleFunc("POST /sessions/{id}/auth/sign-in/{sid}/code", s.handleSignInCode)
	mux.HandleFunc("POST /sessions/{id}/auth/sign-in/{sid}/callback", s.handleSignInCallback)
	mux.HandleFunc("DELETE /sessions/{id}/auth/sign-in/{sid}", s.handleCancelSignIn)
	mux.HandleFunc("POST /sign-in-forwards", s.handleSignInForward)
	mux.HandleFunc("GET /sessions/{id}", s.handleGetSession)
	mux.HandleFunc("GET /sessions", s.handleListSessions)
	mux.HandleFunc("GET /workspaces", s.handleListWorkspaces)
	mux.HandleFunc("GET /agents", s.handleListAgents)
	mux.HandleFunc("POST /tasks/{id}/retry", s.handleRetryTask)
	mux.HandleFunc("GET /providers", s.handleListProviders)
	mux.HandleFunc("GET /providers/behaviors", s.handleListProviderBehaviors)
	mux.HandleFunc("GET /providers/{name}/models", s.handleListProviderModels)
	mux.HandleFunc("POST /providers/{name}/models/refresh", s.handleRefreshProviderModels)
	mux.HandleFunc("GET /config", s.handleGetConfig)
	mux.HandleFunc("PUT /config", s.handleUpdateConfig)
	mux.HandleFunc("GET /fast-model/status", s.handleFastModelStatus)
	mux.HandleFunc("GET /profiles", s.handleListProfiles)
	mux.HandleFunc("POST /profiles", s.handleCreateProfile)
	mux.HandleFunc("PUT /profiles/{id}", s.handleUpdateProfile)
	mux.HandleFunc("DELETE /profiles/{id}", s.handleDeleteProfile)
	mux.HandleFunc("POST /profiles/{id}/activate", s.handleActivateProfile)
	mux.HandleFunc("GET /preflight", s.handlePreflight)
	mux.HandleFunc("GET /harnesses", s.handleGetHarnesses)
	mux.HandleFunc("POST /harnesses/rescan", s.handleRescanHarnesses)
	mux.HandleFunc("PUT /harnesses/{id}/pin", s.handleSetHarnessPin)
	mux.HandleFunc("DELETE /harnesses/{id}/pin", s.handleClearHarnessPin)
	mux.HandleFunc("GET /harnesses/updates", s.handleHarnessLatest)
	mux.HandleFunc("POST /harnesses/{id}/update", s.handleStartHarnessUpdate)
	mux.HandleFunc("GET /harnesses/{id}/update", s.handleGetHarnessUpdate)
	mux.HandleFunc("DELETE /harnesses/{id}/update", s.handleCancelHarnessUpdate)
	mux.HandleFunc("GET /credentials", s.handleListCredentials)
	mux.HandleFunc("POST /credentials", s.handleSetCredential)
	mux.HandleFunc("DELETE /credentials/{name}", s.handleDeleteCredential)
	mux.HandleFunc("GET /credentials/env-candidates", s.handleCredentialEnvCandidates)
	mux.HandleFunc("POST /credentials/import", s.handleImportCredentials)
	mux.HandleFunc("GET /imports/conversations", s.handleScanConversationImports)
	mux.HandleFunc("POST /imports/conversations", s.handleImportConversations)
	mux.HandleFunc("GET /credentials/vault-sources", s.handleListVaultSources)
	mux.HandleFunc("GET /credentials/vault-refs", s.handleListVaultRefs)
	mux.HandleFunc("POST /credentials/vault-refs", s.handleSetVaultRef)
	mux.HandleFunc("DELETE /credentials/vault-refs/{name}", s.handleDeleteVaultRef)
	mux.HandleFunc("GET /metrics/cost", s.handleMetricsCost)
	mux.HandleFunc("GET /metrics/agents", s.handleMetricsAgentLeaderboard)
	mux.HandleFunc("GET /metrics/tasks", s.handleMetricsTaskOutcomes)
	mux.HandleFunc("GET /metrics/capabilities", s.handleMetricsCapabilityUsage)
	mux.HandleFunc("GET /metrics/pipelines", s.handleMetricsPipelineRuns)
	mux.HandleFunc("GET /registry/index", s.handleRegistryIndex)
	mux.HandleFunc("POST /registry/install", s.handleRegistryInstall)
	mux.HandleFunc("POST /registry/update", s.handleRegistryUpdate)
	mux.HandleFunc("POST /registry/publish", s.handleRegistryPublish)
	// Settings → Paired devices (docs/MESH-AUTH-DESIGN.md D5, D6, D8, D9),
	// served by the mesh layer (opts.Devices). Registered here so the
	// front door and the mesh route table (authz) classify each one; the
	// four an admin device may use over the mesh are Admin there, the rest
	// Deny.
	devices := opts.Devices
	if devices == nil {
		devices = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "mesh_unavailable", "error": "this Router runs without mesh mode"})
		})
	}
	notifications := opts.Notifications
	if notifications == nil {
		notifications = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "notifications_unavailable", "error": "this Router runs without notifications"})
		})
	}
	mux.Handle("GET /notifications/stream", notifications)
	mux.Handle("GET /devices", devices)
	mux.Handle("POST /devices/check", devices)
	mux.Handle("GET /devices/self", devices)
	mux.Handle("PUT /devices/settings", devices)
	mux.Handle("POST /devices/discoverable", devices)
	mux.Handle("GET /devices/discovered", devices)
	mux.Handle("POST /devices/discovered/{fp}/request", devices)
	mux.Handle("POST /devices/pair/{id}/confirm", devices)
	mux.Handle("POST /devices/tailscale/login", devices)
	mux.Handle("POST /devices/{fp}/addresses", devices)
	mux.Handle("DELETE /devices/{fp}/addresses/{addr}", devices)
	mux.Handle("POST /devices/{fp}/redial", devices)
	mux.Handle("GET /devices/activity", devices)
	mux.Handle("POST /devices/pairing-code", devices)
	mux.Handle("DELETE /devices/pairing-code/{id}", devices)
	mux.Handle("POST /devices/pair", devices)
	mux.Handle("GET /devices/pair/{id}", devices)
	mux.Handle("GET /devices/pair-requests", devices)
	mux.Handle("POST /devices/pair-requests/{id}/approve", devices)
	mux.Handle("POST /devices/pair-requests/{id}/decline", devices)
	mux.Handle("POST /devices/introduce", devices)
	mux.Handle("POST /devices/{fp}/introduce", devices)
	mux.Handle("PUT /devices/{fp}/grant", devices)
	mux.Handle("DELETE /devices/{fp}", devices)
	mux.Handle("POST /devices/{fp}/remove-everywhere", devices)
	mux.Handle("/", opts.StaticHandler)
	if s.self.h == nil {
		s.self.h = mux
	}
	return mux
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	body := map[string]string{"service": "router", "status": "ok"}
	// Open to all (an exempt route), but where this Router runs from is
	// only for the install token's holder (docs/LOCAL-FRONT-DOOR-DESIGN.md
	// D3; scripts/app.sh sends it).
	if localauth.FromContext(r.Context()).Kind != localauth.Install {
		writeJSON(w, http.StatusOK, body)
		return
	}
	body["version"] = buildinfo.Version() // each service reports its own (docs/RELEASES-DESIGN.md decision 8)
	if s.root != "" {
		body["root"] = s.root
	}
	if s.uiDist != "" {
		body["ui_dist"] = s.uiDist
	}
	if !s.startedAt.IsZero() {
		body["started_at"] = s.startedAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, body)
}

// handleListChildren lists the live session and pipeline children this
// Router supervises — id, kind, pid, socket, start time — for `mads ps`.
func (s *server) handleListChildren(w http.ResponseWriter, _ *http.Request) {
	if s.sup == nil {
		writeJSON(w, http.StatusOK, []supervisor.ChildInfo{})
		return
	}
	writeJSON(w, http.StatusOK, s.sup.Children())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("api: encode response: %v", err)
	}
}

func writeErrMsg(w http.ResponseWriter, code int, format string, err error) {
	writeJSON(w, code, map[string]string{"error": format + err.Error()})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return false
	}
	return true
}

// writeError maps dataclient's typed errors onto the Router's API contract.
// Deliberately not the Data Service's own convention (422 for validation
// failures, per apierror.go) — the Router treats a rejected request the same
// whether the rejection came from its own decoding or from a proxied
// dataclient call, so validation failures are a flat 400 here.
func writeError(w http.ResponseWriter, err error) {
	var verr *contracts.ValidationError
	switch {
	case errors.As(err, &verr):
		writeJSON(w, http.StatusBadRequest, verr)
	case errors.Is(err, dataclient.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, dataclient.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}
