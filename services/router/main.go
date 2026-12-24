// Command mads-router is the Router service: the always-running, user-facing
// coordinator (spec §15). It serves the UI's HTTP API, spawns and supervises
// Session Service and Pipeline Engine child processes, and treats process
// exit as the primary liveness signal for lease cleanup and failure
// reporting — lease TTL expiry (owned by the Data Service) is only the
// backstop.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/capability"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/credstore"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/pkg/fastmodelevent"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/localguard"
	"github.com/drewkidwell/mads/pkg/meshnet"
	"github.com/drewkidwell/mads/pkg/meshnet/tailscale"
	"github.com/drewkidwell/mads/pkg/preflight"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/pkg/repostate"
	"github.com/drewkidwell/mads/pkg/shellenv"
	"github.com/drewkidwell/mads/pkg/vault"
	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/codexcli"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/goosecli"
	"github.com/drewkidwell/mads/providers/hermescli"
	"github.com/drewkidwell/mads/providers/kirocli"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/attachments"
	"github.com/drewkidwell/mads/services/router/internal/digestwatch"
	"github.com/drewkidwell/mads/services/router/internal/gitstate"
	"github.com/drewkidwell/mads/services/router/internal/harnessaction"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
	"github.com/drewkidwell/mads/services/router/internal/hostupdate"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/mesh"
	"github.com/drewkidwell/mads/services/router/internal/modelcatalog"
	"github.com/drewkidwell/mads/services/router/internal/notify"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
	"github.com/drewkidwell/mads/services/router/internal/runlogs"
	"github.com/drewkidwell/mads/services/router/internal/signin"
	"github.com/drewkidwell/mads/services/router/internal/static"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// shutdownGrace bounds how long the HTTP server and tracked children get to
// stop cleanly after a SIGINT/SIGTERM before the process exits anyway.
const shutdownGrace = 10 * time.Second

// defaultMadsHome mirrors services/session/main.go's — same env var family,
// same default (credentials are local state, not shared with the Data
// Service's own data dir).
func defaultMadsHome() string {
	if dir := os.Getenv("MADS_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".mads"
	}
	return filepath.Join(home, ".mads")
}

// defaultChildCmd returns the path to a same-directory sibling binary named
// name if one exists next to the currently running router executable — the
// layout `make build` produces (all service binaries land in the same
// bin/ directory) — else goRunFallback. Resolved via os.Executable, not
// cwd, so the result doesn't depend on how the router was invoked ("go run
// ." from services/router vs. "go run ./services/router" from repo root
// give different cwds but the same executable resolution here).
func defaultChildCmd(name, goRunFallback string) string {
	exe, err := os.Executable()
	if err != nil {
		return goRunFallback
	}
	sibling := filepath.Join(filepath.Dir(exe), name)
	if info, err := os.Stat(sibling); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
		return sibling
	}
	return goRunFallback
}

// fastModelDynamicConfig is the Router's Fast Model resolution
// (fastmodel.Resolve, shared with the Session Service so in-session
// synthesis resolves exactly as the Router's jobs do).
func fastModelDynamicConfig(cfg contracts.Config, flagBaseURL, flagAPIKeyEnv, flagModel string, providers *provider.Registry) fastmodel.DynamicConfig {
	return fastmodel.Resolve(cfg, fastmodel.FlagFallback{BaseURL: flagBaseURL, APIKeyEnv: flagAPIKeyEnv, Model: flagModel}, providers)
}

// fastModelSessionArgs passes the Router's -fastmodel-* flags on to a
// Session Service child; unset flags pass nothing.
func fastModelSessionArgs(baseURL, apiKeyEnv, model string) []string {
	var args []string
	for _, f := range [][2]string{{"-fastmodel-base-url", baseURL}, {"-fastmodel-api-key-env", apiKeyEnv}, {"-fastmodel-model", model}} {
		if f[1] != "" {
			args = append(args, f[0], f[1])
		}
	}
	return args
}

// envTestProviders, set to "1", registers the test-only providers (fake):
// the e2e, smoke and perf harnesses set it. Without it fake is in neither
// the model picker nor Settings — it's a scripted stand-in, not a harness
// anyone would start a session in.
const envTestProviders = "MADS_TEST_PROVIDERS"

// sweepCompletions runs, once and in the background, every registered
// provider's crash recovery for Fast Model completions
// (provider.CompletionSweeper): records an earlier Complete created but
// never cleaned up, because the Router died between the call and its
// cleanup, are removed from that provider's own ledger. Bounded so a
// wedged harness can't hold a goroutine forever; a no-op when nothing is
// owed.
func sweepCompletions(providers *provider.Registry) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, name := range providers.Names() {
			p, err := providers.Get(name)
			if err != nil {
				continue
			}
			if s, ok := p.(provider.CompletionSweeper); ok {
				s.SweepCompletions(ctx)
			}
		}
	}()
}

// buildProviderRegistry registers every provider the Router serves (API
// listing + model-discovery spawns, inherit-mode env), and with
// testProviders the fake one too. Last hand-registration site of its kind:
// W7.9's providers/load collapses these blocks into descriptor loading —
// new providers go there, not here.
//
// fakeSignInCLI, when set, gives the fake provider a headless sign-in run
// by that stand-in (providers/fake/signincli): the e2e harness's.
func buildProviderRegistry(madsHome string, testProviders bool, fakeSignInCLI string) (*provider.Registry, error) {
	providers := provider.NewRegistry()
	if err := providers.Register(claudecode.New(claudecode.Config{})); err != nil {
		return nil, fmt.Errorf("register claudecode provider: %w", err)
	}
	if err := providers.Register(kirocli.New(kirocli.Config{})); err != nil {
		return nil, fmt.Errorf("register kiro-cli provider: %w", err)
	}
	if err := providers.Register(goosecli.New(goosecli.Config{})); err != nil {
		return nil, fmt.Errorf("register goose provider: %w", err)
	}
	if err := providers.Register(hermescli.New(hermescli.Config{})); err != nil {
		return nil, fmt.Errorf("register hermes provider: %w", err)
	}
	if err := providers.Register(codexcli.New(codexcli.Config{})); err != nil {
		return nil, fmt.Errorf("register codex provider: %w", err)
	}
	if err := providers.Register(agycli.New(agycli.Config{})); err != nil {
		return nil, fmt.Errorf("register antigravity provider: %w", err)
	}
	if !testProviders {
		return providers, nil
	}
	// WithTranscriptDir points this Router-local fake instance at the same
	// $MADS_HOME/fake-transcripts a `mads run` child (cmd/mads/run.go) with
	// -provider fake writes to — the two are always separate Fake
	// instances (different processes), so an announced OneShot ref's
	// history is otherwise invisible here (pipeline_turns.go's turnsFor).
	fakeOpts := []fake.Option{
		fake.WithTranscriptDir(filepath.Join(madsHome, "fake-transcripts")),
		fake.WithBackgroundDir(filepath.Join(madsHome, "fake-background")),
	}
	if fakeSignInCLI != "" {
		fakeOpts = append(fakeOpts, fake.WithSignInCLI(fakeSignInCLI))
	}
	if err := providers.Register(fake.New(fakeOpts...)); err != nil {
		return nil, fmt.Errorf("register fake provider: %w", err)
	}
	return providers, nil
}

// frontDoor is the Router's local front door state
// (docs/LOCAL-FRONT-DOOR-DESIGN.md): the install token and the
// session-scoped tokens — the only two credential kinds (H7). A zero frontDoor
// (tokens nil) is -insecure-no-auth, which localauth refuses outside go
// test builds.
type frontDoor struct {
	tokens *localauth.Store
	scoped *localauth.Registry
}

func (f frontDoor) door(classify func(r *http.Request) string) *localauth.Door {
	if f.tokens == nil {
		return localauth.Insecure()
	}
	return api.NewDoor(classify, f.tokens, f.scoped)
}

func newMux(data *dataclient.Client, sup *supervisor.Supervisor, jobs *job.Runner, providers *provider.Registry, creds *credstore.Store, pf preflight.Checker, vaultRefs *vault.RefStore, vaultSources []vault.Source, staticHandler http.Handler, registry *registryclient.Client, runsDir string, attachmentStore *attachments.Store, fastModelFlagBaseURL string, models *modelcatalog.Catalog, routerURL string, ident identity, guard *localguard.Guard, repoState *repostate.Service, gitState *gitstate.Service, auth frontDoor, meshMgr *mesh.Manager, signIns *signin.Runner, remoteUpdates *hostupdate.Runner, harnesses *harnessinv.Service, harnessActions *harnessaction.Actions, notifications http.Handler, fp *api.Footprint) http.Handler {
	var devices http.Handler
	deviceName := ""
	if meshMgr != nil {
		devices = meshMgr.Devices()
		deviceName = meshMgr.SelfName()
	}
	return guard.Wrap(api.NewHandler(api.Options{
		Devices:              devices,
		Notifications:        notifications,
		Data:                 data,
		Sup:                  sup,
		Jobs:                 jobs,
		Providers:            providers,
		Creds:                creds,
		Preflight:            pf,
		Installed:            preflight.ProviderInstalled,
		Harnesses:            harnesses,
		HarnessActions:       harnessActions,
		VaultRefs:            vaultRefs,
		VaultSources:         vaultSources,
		StaticHandler:        staticHandler,
		Version:              version,
		Registry:             registry,
		RunsDir:              runsDir,
		Attachments:          attachmentStore,
		FastModelFlagBaseURL: fastModelFlagBaseURL,
		Models:               models,
		RouterURL:            routerURL,
		DeviceName:           deviceName,
		Root:                 ident.root,
		UIDist:               ident.uiDist,
		StartedAt:            ident.startedAt,
		OriginAllowed:        guard.OriginAllowed,
		RepoState:            repoState,
		GitState:             gitState,
		Home:                 filepath.Dir(runsDir),
		Tokens:               auth.tokens,
		Scoped:               auth.scoped,
		SignIns:              signIns,
		RemoteUpdates:        remoteUpdates,
		UpdateURL:            ident.updateURL,
		Footprint:            fp,
	}, auth.door, meshLayer(meshMgr)))
}

// meshLayer is mesh routing as a layer inside the front door
// (docs/MESH-MODE-DESIGN.md D4). The stack, outermost first: localguard
// (is this a page we trust?), the front door (does it hold the install
// token?), CORS, mesh, the API. So the UI's requests are authenticated
// before anything reaches a peer, the door has stripped the token by the
// time mesh sees them, and /peers can't pass for the exempt static UI.
// Nil (no mesh) is no layer.
func meshLayer(m *mesh.Manager) *api.Layer {
	if m == nil {
		return nil
	}
	return &api.Layer{Wrap: m.Handler, Claims: mesh.Claims}
}

// onRepoChange is what a settled change to a repo's branches sets off:
// recompute the repo facts and header counts of the kept sessions working
// in that repo (gitstate, docs/GIT-STATE-DESIGN.md) — anyone may have just
// committed their files or moved their branch — then announce the change.
// A recount only writes a record, and so only sends session.updated, for
// a session whose counts actually moved.
func onRepoChange(data *dataclient.Client, git *gitstate.Service) func(gitDir string) {
	announce := announceRepoChange(data)
	return func(gitDir string) {
		git.RepoChanged(gitDir)
		announce(gitDir)
	}
}

// activeSessionIDs lists the active sessions, for gitstate's warm set.
func activeSessionIDs(data *dataclient.Client) func(ctx context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		sessions, err := data.Sessions(ctx, string(contracts.SessionActive))
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(sessions))
		for _, sess := range sessions {
			ids = append(ids, sess.ID)
		}
		return ids, nil
	}
}

// announceRepoChange appends repo.changed for a repo whose branches moved,
// so every view of it reads its state again.
func announceRepoChange(data *dataclient.Client) func(gitDir string) {
	return func(gitDir string) {
		payload, _ := json.Marshal(contracts.RepoChangedPayload{Repo: repostate.RepoOf(gitDir), GitDir: gitDir})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := data.Append(ctx, &contracts.Envelope{Type: contracts.RepoChanged, Payload: payload}); err != nil {
			log.Printf("router: announce repo change in %s: %v", gitDir, err)
		}
	}
}

// identity is what GET /health reports about this process's origin (see
// api.Options.Root): the checkout it was launched from and the UI it
// serves, both absolute, so scripts/app.sh can refuse to silently reuse a
// Router left running by a different checkout.
type identity struct {
	root, uiDist string
	updateURL    string // the Update Service, /update/* is proxied there
	startedAt    time.Time
}

func newIdentity(uiDist string) identity {
	id := identity{startedAt: time.Now()}
	if root, err := os.Getwd(); err == nil {
		id.root = root
	}
	if abs, err := filepath.Abs(uiDist); err == nil {
		id.uiDist = abs
	}
	return id
}

func withUpdate(id identity, addr string) identity {
	if addr != "" {
		id.updateURL = "http://" + addr
	}
	return id
}

func main() {
	routerStart := time.Now()
	// The Router reads the token from its file; a token in its own env
	// would only leak into the harnesses it spawns (model discovery, jobs).
	localauth.TakeChildEnv()
	addr := flag.String("addr", "localhost:17373", "listen address")
	meshName := flag.String("mesh-name", defaultMeshName(), "how this node labels its own sessions in mesh mode's All devices list")
	allowedOrigins := flag.String("allowed-origins", "", "comma-separated browser origins, besides the Router's own, allowed to call it — e.g. the Vite dev server: "+strings.Join(localguard.DevServerOrigins, ","))
	dataURL := flag.String("data-url", "http://localhost:17374", "Data Service base URL")
	sessionCmd := flag.String("session-cmd", defaultChildCmd("session", "go run ./services/session"), "command to spawn a Session Service child")
	pipelineCmd := flag.String("pipeline-cmd", defaultChildCmd("pipeline", "go run ./services/pipeline"), "command to spawn a Pipeline Engine child")
	fastmodelBaseURL := flag.String("fastmodel-base-url", "", "OpenAI-compatible Fast Model endpoint, used when Settings' Config doesn't set one (empty and unset in Config: Fast Model jobs skip silently)")
	fastmodelAPIKeyEnv := flag.String("fastmodel-api-key-env", "", "env var holding the Fast Model API key")
	fastmodelModel := flag.String("fastmodel-model", "", "Fast Model model name")
	madsHome := flag.String("mads-home", defaultMadsHome(), "local state root for credentials (env MADS_HOME)")
	registryURL := flag.String("registry-url", "", "remote registry base URL (empty: unset — install/update/publish return a clear error)")
	insecureNoAuth := flag.Bool("insecure-no-auth", false, "serve without the install token; refused unless this is a go test build")
	fakeSignInCLI := flag.String("fake-sign-in-cli", "", "give the fake provider a headless sign-in run by this stand-in CLI (providers/fake/signincli): the e2e harness's; never a real login")
	meshAllowLoopback := flag.Bool("mesh-allow-loopback", false, "let mesh peers at 127.0.0.1 be dialled: the e2e harness's stand-in devices; refused unless this is a go test build or one built with -tags mesh_loopback")
	fakeNetworks := flag.String("fake-networks", "", "with -mesh-allow-loopback: a JSON file of the networks (meshnet.Network, loopback addresses only) this device is on, read every time, instead of its interfaces")
	localAPISocket := flag.String("localapi-socket", "", "tailscaled LocalAPI socket, for finding devices on the tailnet, Tailscale vouching and the sign-in prompt; default: found as tailscale's own CLI finds it (on macOS, the Tailscale app's port and token)")
	uiDist := flag.String("ui-dist", "ui/dist", "path to the built UI (ui/dist) served at /; missing or unbuilt serves a placeholder page. Relative to the cwd the router is launched from, not the executable — scripts/app.sh and `make run` both launch from the repo root.")
	updateAddr := flag.String("update-addr", "", "Update Service address (host:port): /update/* is proxied there; empty answers 503")
	flag.Parse()

	// sessionArgv/pipelineArgv are built before net.Listen resolves ln.Addr()
	// (below), so -router-url must be sourced from *addr, the configured
	// flag value, not the post-bind address.
	// Both kinds of child get this Router's Data Service, not their own
	// localhost:17374 default: a Router on another -data-url (a scratch
	// stack) must never have its sessions writing to the default one.
	sessionArgv := append(strings.Fields(*sessionCmd), "-router-url", "http://"+*addr, "-data-url", *dataURL)
	// Sessions resolve their Fast Model (in-session synthesis) exactly as
	// this Router does, flag fallback included (fastmodel.Resolve).
	sessionArgv = append(sessionArgv, fastModelSessionArgs(*fastmodelBaseURL, *fastmodelAPIKeyEnv, *fastmodelModel)...)
	pipelineArgv := append(strings.Fields(*pipelineCmd), "-data-url", *dataURL)

	if *meshAllowLoopback && !meshnet.LoopbackAllowed() {
		log.Fatal("router: -mesh-allow-loopback is refused: only go test builds, or builds with -tags mesh_loopback (the e2e harness), may dial loopback mesh peers")
	}
	if *fakeNetworks != "" && !*meshAllowLoopback {
		log.Fatal("router: -fake-networks needs -mesh-allow-loopback (a test build)")
	}
	var localNetworks func() []meshnet.Network
	if *fakeNetworks != "" {
		localNetworks = func() []meshnet.Network {
			ns, err := meshnet.ReadNetworks(*fakeNetworks)
			if err != nil {
				log.Printf("router: -fake-networks: %v", err)
			}
			return ns
		}
	}
	if *insecureNoAuth && !localauth.InsecureAllowed() {
		log.Fatal("router: -insecure-no-auth is refused: only go test builds may serve without the install token")
	}
	// The install token (docs/LOCAL-FRONT-DOOR-DESIGN.md D1): created here
	// if the Data Service hasn't yet, followed across rotations. A rotation
	// also revokes every scoped token (H6).
	tokens, err := localauth.LoadOrCreate(*madsHome)
	if err != nil {
		log.Fatalf("router: install token: %v", err)
	}
	auth := frontDoor{tokens: tokens, scoped: localauth.NewRegistry()}
	tokens.OnRotate(auth.scoped.RevokeAll)
	tokens.OnRotate(func() { log.Printf("router: install token rotated; scoped tokens revoked") })
	if *insecureNoAuth {
		auth = frontDoor{}
	}
	data := dataclient.New(*dataURL, "router", dataclient.WithTokenSource(tokens.Token),
		dataclient.WithUnreachableLog(func(format string, args ...any) { log.Printf("router: "+format, args...) }))
	// This device's identity (docs/MESH-AUTH-DESIGN.md D1), created on
	// first start: the key mesh mode presents to every peer it views (TLS
	// client certificate). A refused key file is logged, not fatal: the
	// Router serves this device as always, and peers show unreachable.
	deviceID, err := devicekey.LoadOrCreate(*madsHome)
	if err != nil {
		log.Printf("router: device key: %v (mesh peers can't be reached)", err)
		deviceID = nil
	} else {
		log.Printf("router: this device is %s", deviceID.Fingerprint().Short())
	}

	// The user's login-shell PATH and harness config homes, applied to this
	// process before anything resolves a harness binary: the registry's
	// adapters fix their binary paths at construction, and the session and
	// pipeline children inherit this environment
	// (docs/HARNESS-DETECTION-DESIGN.md D1). Skipped under
	// $MADS_AGENT_BIN_DIR, so hermetic runs never execute a real shell.
	// Children (session, pipeline) and every in-process lookup read
	// $MADS_HOME: binlocate's harness pins (pkg/harnesspin) among them.
	// Export the root this router runs with so they agree with it, even
	// when it came from -mads-home rather than the environment.
	if err := os.Setenv("MADS_HOME", *madsHome); err != nil {
		log.Printf("router: export MADS_HOME: %v", err)
	}
	shellEnv := newShellEnvState(shellenv.Apply(context.Background(), shellenv.Options{MadsHome: *madsHome}))
	log.Printf("router: %s", shellEnv.get().Summary())

	providers, err := buildProviderRegistry(*madsHome, os.Getenv(envTestProviders) == "1", *fakeSignInCLI)
	if err != nil {
		log.Fatalf("router: %v", err)
	}
	sweepCompletions(providers)

	// resolveFastModel runs on every Fast Model call (job.go's Deps.FastModel
	// is one long-lived Runner, shared across all job spawns). Reading
	// Config live means a Settings change takes effect on the very next job
	// spawn, no router restart required. The actual resolution-order logic
	// lives in fastModelDynamicConfig, kept pure and separately testable.
	resolveFastModel := func(ctx context.Context) (fastmodel.DynamicConfig, error) {
		cfg, err := data.Config(ctx)
		if err != nil {
			return fastmodel.DynamicConfig{}, err
		}
		return fastModelDynamicConfig(cfg, *fastmodelBaseURL, *fastmodelAPIKeyEnv, *fastmodelModel, providers), nil
	}
	fm := fastmodel.NewDynamic(resolveFastModel)
	fm.SetObserver(fastmodelevent.Observer(data, "router", ""))
	reg := registryclient.New(*registryURL)
	jobs := job.New(data, fm, reg)
	sup := supervisor.New(data, sessionArgv, pipelineArgv, jobs)
	// Children read the install token from its file themselves (H4).
	sup.SetTokenFile(localauth.Path(*madsHome))
	// Children listen on Unix sockets under $MADS_HOME/run (D9).
	sup.SetMadsHome(*madsHome)
	sup.SetScopedTokens(auth.scoped)
	jobs.SetResolver(sup)
	// Pushes deferred while a session slept replay as one forced turn the
	// moment its child starts, whatever started it (job.FlushDeferred).
	sup.SetOnSessionStart(func(sessionID string) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := jobs.Run(ctx, func(ctx context.Context, deps job.Deps) error {
			return job.FlushDeferred(ctx, deps, sessionID)
		}); err != nil {
			log.Printf("router: flush deferred link pushes for %s: %v", sessionID, err)
		}
	})

	// A credstore failure degrades to credential endpoints returning 503, not
	// a fatal error — same best-effort philosophy as services/session/main.go.
	creds, err := credstore.Open(filepath.Join(*madsHome, "credentials.json"))
	if err != nil {
		log.Printf("router: open credential store: %v (credential endpoints disabled)", err)
		creds = nil
	}
	sup.SetCreds(creds)

	// Same best-effort philosophy as the credstore open above — a vault-refs
	// failure disables ref CRUD, not the whole Router.
	vaultRefs, err := vault.OpenRefStore(filepath.Join(*madsHome, "vault-refs.json"))
	if err != nil {
		log.Printf("router: open vault ref store: %v (vault ref endpoints disabled)", err)
		vaultRefs = nil
	}
	vaultSources := []vault.Source{
		vault.NewOnePassword(vault.OnePasswordConfig{}),
		vault.NewAWSSecretsManager(vault.AWSSecretsManagerConfig{}),
	}

	// The harness inventory (docs/HARNESS-DETECTION-DESIGN.md D3): every
	// installed copy, the one mads drives, pins. An explicit rescan re-reads
	// the shell first, so a harness installed into a new PATH directory is
	// found without restarting. Warmed in the background so the first
	// Settings or preflight view doesn't wait for version probes.
	// The model catalog turns every harness's discovery call into a
	// background read at boot. Warming here rather than on the request
	// path is what keeps GET /sessions/defaults — the Launchpad's own
	// open — from blocking on an agent spawn. The snapshot lets a
	// restarted Router answer from what the last one knew while the warm
	// re-reads behind it. Built before the harness inventory, whose
	// changes invalidate it.
	models := modelcatalog.New(providers, modelcatalog.Options{SnapshotPath: filepath.Join(*madsHome, modelcatalog.SnapshotFile)})

	harnesses := harnessinv.NewService(*madsHome, harnessinv.Options{})
	harnesses.BeforeRescan = func(ctx context.Context) {
		r := shellenv.Apply(ctx, shellenv.Options{MadsHome: *madsHome, Force: true})
		shellEnv.set(r)
		log.Printf("router: rescan: %s", r.Summary())
	}
	// Version tracking: each scan's changes to the copy mads runs
	// (installed, removed, updated, switched) go on the event log, and a
	// local check every few minutes catches self-updaters (codex's daemon
	// hourly; claude, goose and others on their own schedules) while
	// nobody has Settings open. Local stats only: no network, so not an
	// update check (spec §14.3).
	// A changed harness also invalidates its provider's model catalog
	// and effort defaults: they describe the binary that was there.
	harnesses.OnChange = onHarnessChanges(appendHarnessChanges(data), invalidateModels(models))
	go func() {
		harnesses.Inventory(context.Background())
		for range time.Tick(harnessCheckInterval) {
			harnesses.Inventory(context.Background())
		}
	}()
	pf := preflight.New(preflight.Deps{Data: data, Providers: providers, MadsHome: *madsHome, ShellEnv: shellEnv.get, Harnesses: harnesses.Inventory})

	extraOrigins, err := localguard.ParseOrigins(*allowedOrigins)
	if err != nil {
		log.Fatalf("router: -allowed-origins: %v", err)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("router: listen %s: %v", *addr, err)
	}
	guard := localguard.New("router", localguard.PortOf(ln.Addr()), extraOrigins)

	// Best-effort, never fatal if it fails: `mads update apply`'s Stop hook
	// reads this to find and gracefully drain a locally-running Router
	// (W7.5). A crash leaves a stale PID file behind, which that Stop hook
	// already handles correctly (checks the process is actually alive, not
	// just that the file exists, before signaling).
	pidPath := filepath.Join(*madsHome, "router.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		log.Printf("router: write pid file: %v", err)
	}
	defer func() { _ = os.Remove(pidPath) }()

	attachmentStore := attachments.New(filepath.Join(*madsHome, "attachments"))
	// A launchpad draft that was attached to but never started leaves files
	// no session will ever delete; a week is long enough to come back to it.
	go attachmentStore.SweepDrafts(7 * 24 * time.Hour)
	go sweepLocalState(data, *madsHome)
	// Branch facts per repo, kept current by watching git's ref files
	// (docs/COMMIT-LAND-PUSH-DESIGN.md D10); stopped at shutdown.
	repoCtx, repoCancel := context.WithCancel(context.Background())
	defer repoCancel()
	// Each session's git-derived state, recomputed in the background and
	// served from memory (docs/GIT-STATE-DESIGN.md). Its kept sessions'
	// checkouts are what repo state watches. Run below, once the API has
	// bound its computes and orphaned sessions are reconciled.
	var repoState *repostate.Service
	gitState := gitstate.New(gitstate.Options{
		Emit:   api.GitStateEmitter(data),
		Events: data,
		Active: activeSessionIDs(data),
		TargetsChanged: func() {
			if repoState != nil {
				repoState.Reconcile()
			}
		},
	})
	repoState = repostate.NewService(repoCtx, gitState.Checkouts, onRepoChange(data, gitState))
	// Mesh mode's viewer side: the devices this node views, their
	// reachability, and routing to them; also the paired devices' routes
	// (/devices) and what each paired device lets this node do. Routing
	// is a pass-through until a device this node views is added.
	// The notification hub is also where the streams from those devices
	// land, to be shown on this one (docs/NOTIFICATIONS-DESIGN.md).
	notifyHub := notify.NewHub(*meshName)
	meshMgr := mesh.NewManager(data, mesh.Options{SelfName: *meshName, Notifications: notifyHub, Identity: deviceID, AllowLoopback: *meshAllowLoopback, LocalNetworks: localNetworks,
		Tailscale: tailscale.New(tailscale.Locator{Socket: *localAPISocket})})
	// Every request's context derives from reqCtx, cancelled at shutdown:
	// srv.Shutdown alone never ends a long-lived stream (/events, a proxied
	// child /output), so the drain would otherwise always run its full grace.
	// Sign-ins run their provider's CLI headless (docs/SIGNIN-ANYWHERE-
	// DESIGN.md); each one's browser helper lives under run/signin.
	signIns := api.NewSignIns(data, filepath.Join(*madsHome, "run", "signin"))
	// A paired admin device's update of this host (R6): its progress is read
	// from here, its milestones come from here and the Update Service.
	ident := withUpdate(newIdentity(*uiDist), *updateAddr)
	remoteUpdates := api.NewRemoteUpdates(data, ident.updateURL, tokens)
	// Harness pins and updates run on hostaction like sign-in: a paired
	// admin device may ask for them, and its request lands in its activity
	// log (docs/HARNESS-DETECTION-DESIGN.md increment 4).
	harnessActions := harnessaction.New(harnesses, hostaction.AppendTo(data))
	// The notifier (docs/NOTIFICATIONS-DESIGN.md): its hub (above) serves
	// GET /notifications/stream; it runs below, with the Router's lifetime.
	notifier := notify.New(notify.Options{Data: data, Presence: meshMgr, Hub: notifyHub, StartedAt: routerStart})
	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	// The Footprint snapshot (docs/FOOTPRINT-DESIGN.md) loads from
	// $MADS_HOME/footprint.json here, so GET /footprint answers instantly
	// after a restart; refreshes start on demand.
	fp := api.NewFootprint(api.FootprintOptions{Data: data, Sup: sup, MadsHome: *madsHome, Providers: providers, Checker: job.NewFootprintChecker(fm, data), AskClassifier: job.NewFootprintAskClassifier(fm)})
	defer fp.Close()
	srv := &http.Server{BaseContext: func(net.Listener) context.Context { return reqCtx }, Handler: newMux(data, sup, jobs, providers, creds, pf, vaultRefs, vaultSources, static.New(*uiDist), reg, filepath.Join(*madsHome, "runs"), attachmentStore, *fastmodelBaseURL, models, "http://"+*addr, ident, guard, repoState, gitState, auth, meshMgr, signIns, remoteUpdates, harnesses, harnessActions, notifyHub, fp)}

	// The first SIGINT/SIGTERM starts shutdown; later ones are logged, never
	// fatal. Restoring the default action instead (what NotifyContext's stop
	// does) let a second signal — Ctrl-C, then app.sh's exit trap — kill
	// the Router before it stopped its children, orphaning every session.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		cancel()
		for sig := range sigs {
			log.Printf("router: %v while shutting down; still stopping children", sig)
		}
	}()

	// Non-blocking: Serve starts on schedule whether or not a harness
	// binary is slow, broken or absent. The warm overlaps the orphan sweep
	// below, so it is typically done before the UI's first paint.
	models.Start(ctx)

	// Supervisor state is in-memory only, so a prior Router process's
	// active sessions are orphaned by this restart: reconcile them to
	// inactive before serving, unless a live task lease proves an external
	// engine (e.g. a CLI `mads run`) is still genuinely driving one.
	sweepCtx, sweepCancel := context.WithTimeout(ctx, 30*time.Second)
	sup.ReconcileOrphanedSessions(sweepCtx)
	// Runs lost to a reboot or an unwatched death get their end event
	// (docs/PIPELINE-LEASES-DESIGN.md B1).
	sup.ReconcileLostRuns(sweepCtx, supervisor.LostRunOptions{RouterStart: routerStart})
	sweepCancel()

	// After the orphan sweep, so its boot warm-up sees the sessions that
	// are really active; follows the log from its head.
	go gitState.Run(ctx)

	// Session titles from live turn ends, from the log's head.
	watcher := digestwatch.NewWatcher(data, jobs)
	go watcher.Run(ctx)

	// Notifications for this device's sessions, live from the log's head.
	go notifier.Run(ctx)

	// Owed-once reactions (docs/REACTIONS-DESIGN.md) — digests, signals,
	// folder-change notices, task synthesis: follows the log from
	// its head, sweeps every reader's marker at boot and on reconnect, and
	// stays off (loudly) against a Data Service without markers.
	// Waited for at shutdown (within reactionsWait): a running reconcile
	// finishes its marker move, so the next boot doesn't wake a leader again
	// for a signal it was already given.
	reactions := reaction.New(data, job.Reactors(jobs, resolveFastModel)...)
	reactionsDone := make(chan struct{})
	go func() {
		defer close(reactionsDone)
		reactions.Run(ctx)
	}()

	// A device whose grant drops below chat, or that is unpaired, loses its
	// sign-ins.
	go hostaction.FollowGrants(ctx, data, append([]*hostaction.Runner{signIns.Host(), remoteUpdates.Host()}, harnessActions.Runners()...)...)

	// Waited for at shutdown: its Run flushes what it holds back (within
	// meshFlushWait).
	meshDone := make(chan struct{})
	go func() {
		defer close(meshDone)
		meshMgr.Run(ctx)
	}()

	// Conversations imported before their subagents were recorded at import
	// get them now; already-recorded ones are skipped.
	go api.BackfillImportedDelegates(ctx, data, providers)

	// Archived branch tips past retention are swept a little after boot,
	// then daily; never in the way of boot or shutdown.
	go fp.RunRetention(ctx)

	// Footprint's automation (docs/FOOTPRINT-DESIGN.md, P11): follows the
	// events that end work and sweeps every few hours. Behind
	// feature_flags.footprint_auto_cleanup (on by default): while it is off,
	// each run only logs what it would clean.
	go fp.RunAuto(ctx)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	log.Printf("router: listening on %s (data %s)", ln.Addr(), *dataURL)

	select {
	case err := <-serveErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("router: serve: %v", err)
		}
	case <-ctx.Done():
		log.Printf("router: shutting down")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer shutdownCancel()
		// Stop taking requests first (Shutdown closes the listener before it
		// waits), then the children, each with its full grace while the Data
		// Service is still up, then end whatever streams are left.
		httpDone := make(chan error, 1)
		go func() { httpDone <- srv.Shutdown(shutdownCtx) }()
		// No sign-in outlives the Router: their CLIs are killed.
		signIns.Close(shutdownCtx)
		remoteUpdates.Close(shutdownCtx)
		harnessActions.Close(shutdownCtx)
		sup.Shutdown(shutdownCtx)
		reqCancel()
		if err := <-httpDone; err != nil {
			log.Printf("router: HTTP shutdown: %v", err)
		}
		// The mesh manager's shutdown flush (what paired devices let this
		// one do, held back by its write debounce) is bounded at 3 s.
		select {
		case <-meshDone:
		case <-time.After(meshFlushWait):
			log.Printf("router: mesh shutdown didn't finish within %s", meshFlushWait)
		}
		select {
		case <-reactionsDone:
		case <-time.After(reactionsWait):
			log.Printf("router: reactions didn't finish within %s; a reconcile cut off here may deliver again at the next boot", reactionsWait)
		}
		// A model discovery cut off mid-spawn leaves its harness running
		// after this process: wait for each to stop its child.
		modelsCtx, modelsCancel := context.WithTimeout(context.Background(), modelsWait)
		defer modelsCancel()
		models.Wait(modelsCtx)
	}
}

// reactionsWait bounds how long shutdown waits for running reconciles. By
// then every child is stopped, so what's left is mostly the marker move
// after an effect (advanceAfterEffect: a few seconds at worst).
const reactionsWait = 5 * time.Second

// modelsWait bounds how long shutdown waits for model discoveries to stop
// the harness they spawned.
const modelsWait = 5 * time.Second

// meshFlushWait bounds how long shutdown waits for the mesh manager.
const meshFlushWait = 4 * time.Second

// sweepLocalState bounds two things under $MADS_HOME that otherwise only
// grow: pipeline stage output logs (runs/, kept for Config.LogRetentionDays)
// and pid files left by MCP capability processes that have exited (mcp/).
// Once at boot, then hourly, like the Data Service's shadow-store sweep;
// day-granularity retention needs nothing tighter. Shadow stores themselves
// are the Data Service's job (store.Sessions.SweepExpiredShadows).
func sweepLocalState(data *dataclient.Client, madsHome string) {
	mcp := capability.NewRegistry(filepath.Join(madsHome, "mcp"))
	runsDir := filepath.Join(madsHome, "runs")
	sweep := func() {
		// A minute is far longer than EnsureStarted's create-then-write-PID
		// window, the only time a live claim looks dead.
		if n, err := mcp.SweepStale(time.Minute); err != nil {
			log.Printf("router: mcp pid sweep: %v", err)
		} else if n > 0 {
			log.Printf("router: mcp pid sweep removed %d stale pid file(s)", n)
		}

		// No config, no runs sweep: guessing the default while the Data
		// Service is unreachable could delete logs a longer setting keeps.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cfg, err := data.Config(ctx)
		cancel()
		if err != nil {
			log.Printf("router: run log sweep skipped: load config: %v", err)
			return
		}
		if cfg.LogRetentionDays < 1 {
			return
		}
		retention := time.Duration(cfg.LogRetentionDays) * 24 * time.Hour
		if n, err := runlogs.Sweep(runsDir, retention, time.Now()); err != nil {
			log.Printf("router: run log sweep: %v", err)
		} else if n > 0 {
			log.Printf("router: run log sweep removed %d run(s) older than %d day(s)", n, cfg.LogRetentionDays)
		}
	}
	sweep()
	for range time.Tick(time.Hour) {
		sweep()
	}
}

// defaultMeshName is this machine's short hostname ("pop-os", not
// "pop-os.local"), the label mesh mode gives its own sessions.
func defaultMeshName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "this device"
	}
	h, _, _ = strings.Cut(h, ".")
	return h
}

// harnessCheckInterval is how often the router re-checks installed
// harnesses for changes: a stat per copy, a probe only for a changed one.
const harnessCheckInterval = 5 * time.Minute

// shellEnvState is the latest shellenv result: set at start and by each
// harness rescan, read by preflight's shell_env row.
type shellEnvState struct {
	mu sync.Mutex
	r  shellenv.Result
}

func newShellEnvState(r shellenv.Result) *shellEnvState { return &shellEnvState{r: r} }

func (s *shellEnvState) set(r shellenv.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r = r
}

func (s *shellEnvState) get() *shellenv.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.r
	return &r
}

// harnessChangeFunc is the inventory's OnChange shape.
type harnessChangeFunc = func(context.Context, []contracts.HarnessChangedPayload)

// onHarnessChanges runs each OnChange consumer in turn.
func onHarnessChanges(fns ...harnessChangeFunc) harnessChangeFunc {
	return func(ctx context.Context, changes []contracts.HarnessChangedPayload) {
		for _, fn := range fns {
			fn(ctx, changes)
		}
	}
}

// modelInvalidator is the slice of *modelcatalog.Catalog a harness change
// needs.
type modelInvalidator interface{ Invalidate(name string) }

// invalidateModels returns the OnChange consumer that re-reads, in the
// background, the model catalog of each changed harness's provider. A
// change's Adapter is the provider.Registry name (pkg/harnesscatalog);
// Invalidate never blocks, so the scan is not held by a spawn.
func invalidateModels(models modelInvalidator) harnessChangeFunc {
	return func(_ context.Context, changes []contracts.HarnessChangedPayload) {
		seen := map[string]bool{}
		for _, c := range changes {
			if c.Adapter == "" || seen[c.Adapter] {
				continue
			}
			seen[c.Adapter] = true
			models.Invalidate(c.Adapter)
		}
	}
}

// appendHarnessChanges returns the inventory's OnChange: each change to the
// copy of a harness mads runs goes on the event log as a system-level
// harness.changed, for the UI (a session whose harness changed under it)
// and for history. Best effort: a failed append is logged, not retried.
func appendHarnessChanges(data *dataclient.Client) func(context.Context, []contracts.HarnessChangedPayload) {
	return func(ctx context.Context, changes []contracts.HarnessChangedPayload) {
		for _, c := range changes {
			log.Printf("router: harness %s %s: %s %s -> %s %s", c.Harness, c.Change, c.PrevPath, c.PrevVersion, c.Path, c.Version)
			raw, err := json.Marshal(c)
			if err != nil {
				continue
			}
			if err := data.Append(ctx, &contracts.Envelope{Type: contracts.HarnessChanged, Actor: "router", Payload: raw}); err != nil {
				log.Printf("router: append harness.changed: %v", err)
			}
		}
	}
}
