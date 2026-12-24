// Command mads-session is the per-session process that hosts one
// interactive agent (spec §15): started by the Router with a session ID,
// it starts (or resumes) the session's provider session, relays user turns
// onto it, and streams agent events back out over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/agentenv"
	"github.com/drewkidwell/mads/pkg/capability"
	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/credstore"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/fastmodelevent"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/localguard"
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
	"github.com/drewkidwell/mads/services/session/internal/api"
	"github.com/drewkidwell/mads/services/session/internal/runner"
	"github.com/drewkidwell/mads/services/session/shadow"
)

// shutdownGrace bounds Runner.Shutdown, leaving headroom inside the
// Router's 5s SIGTERM grace period before it escalates to SIGKILL.
const shutdownGrace = 4 * time.Second

// diedDrain bounds how long the provider-died exit waits for connected
// /output viewers to be sent their last frames (Runner.DrainStreams).
const diedDrain = 250 * time.Millisecond

// defaultMadsHome is the mads home ($MADS_HOME, else ~/.mads) — the same
// root the Data Service keeps mads.db in, holding this process's local
// state: credentials and the MCP registry.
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

// resolveAgentEnv turns this process's env_mode config into what the
// claudecode/kirocli/goosecli/hermescli/codexcli/agycli provider Configs need to hand agentenv.Build at every
// agent spawn: the mode itself, the passthrough name list, and — isolated
// mode only — this process's own bound-credential values. Those values are
// extracted from parentEnv (this process's already-populated os.Environ(),
// populated there by the Router's spec §13 credential injection at spawn
// time) rather than re-resolved from a vault at this layer, so credential
// values still never cross a service boundary on their own. In inherit
// mode credEnv is left nil: parentEnv already carries the bound
// credentials, and adding them again would diverge from today's
// byte-identical inherit behavior.
func resolveAgentEnv(cfg contracts.Config, parentEnv []string) (mode agentenv.Mode, passthrough, credEnv []string) {
	mode = agentenv.Mode(cfg.EnvMode)
	if mode != agentenv.ModeIsolated {
		return mode, nil, nil
	}
	return mode, cfg.EnvPassthrough, agentenv.Select(parentEnv, cfg.CredentialBindings)
}

// buildProviderRegistry registers every provider an interactive session can
// host; mode/passthrough/credEnv come from resolveAgentEnv. Last
// hand-registration site of its kind: W7.9's providers/load collapses
// these blocks into descriptor loading — new providers go there, not here.
//
// fakeScenario, when set, scripts the fake provider (the YAML `mads run
// -fake-scenario` and the pipeline service take), so a test driving a real
// session child through the Router can script its turns too.
func buildProviderRegistry(madsHome string, mode agentenv.Mode, passthrough, credEnv []string, fakeScenario string) (*provider.Registry, error) {
	registry := provider.NewRegistry()
	if err := registry.Register(claudecode.New(claudecode.Config{
		EnvMode:        mode,
		EnvPassthrough: passthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register claudecode provider: %w", err)
	}
	if err := registry.Register(kirocli.New(kirocli.Config{
		EnvMode:        mode,
		EnvPassthrough: passthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register kiro-cli provider: %w", err)
	}
	// goose reads $XDG_CONFIG_HOME/goose/config.yaml (fallback
	// ~/.config/goose): HOME is on agentenv's base allowlist but
	// XDG_CONFIG_HOME is not, so isolated mode must pass it through. Fresh
	// slice — append(passthrough, ...) could alias the caller's backing
	// array.
	goosePassthrough := append([]string{"HOME", "XDG_CONFIG_HOME"}, passthrough...)
	if err := registry.Register(goosecli.New(goosecli.Config{
		EnvMode:        mode,
		EnvPassthrough: goosePassthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register goose provider: %w", err)
	}
	// hermes-acp reads its home from HERMES_HOME (default ~/.hermes, which
	// HOME on the isolated base allowlist already reaches); HERMES_HOME is
	// not on the allowlist, so a non-default home must pass through. Fresh
	// slice, as above.
	hermesPassthrough := append([]string{"HERMES_HOME", "HERMES_DATA_DIR_SUFFIX"}, passthrough...)
	if err := registry.Register(hermescli.New(hermescli.Config{
		EnvMode:        mode,
		EnvPassthrough: hermesPassthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register hermes provider: %w", err)
	}
	// codex reads $CODEX_HOME (default ~/.codex) for its ChatGPT login,
	// config and sessions: HOME is on agentenv's base allowlist, CODEX_HOME
	// is not, so isolated mode passes it through. No trust ExtraArgs: the
	// adapter sets each thread's sandbox and approval policy per trust.
	codexPassthrough := append([]string{"CODEX_HOME"}, passthrough...)
	if err := registry.Register(codexcli.New(codexcli.Config{
		EnvMode:        mode,
		EnvPassthrough: codexPassthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register codex provider: %w", err)
	}
	// agy has no home variable to pass through: it finds its login under
	// the real HOME (an empty one is signed out — mac-auth-required.jsonl
	// line 4), and on macOS in the user's Keychain, which HOME reaches.
	// HOME is on agentenv's base allowlist, so isolated mode needs nothing
	// extra; the profile's passthrough applies as given. Nothing points agy
	// at another home (no --app-data-dir/--gemini-dir: Antigravity terms
	// §6), and its own update and auto-compact settings are left alone.
	if err := registry.Register(agycli.New(agycli.Config{
		EnvMode:        mode,
		EnvPassthrough: passthrough,
		Env:            credEnv,
	})); err != nil {
		return nil, fmt.Errorf("register antigravity provider: %w", err)
	}
	// The Router's own fake serves background output and transcripts from
	// the same dirs; the transcripts are also what a restarted or woken
	// child resumes from.
	fakeOpts := []fake.Option{
		fake.WithBackgroundDir(filepath.Join(madsHome, "fake-background")),
		fake.WithTranscriptDir(filepath.Join(madsHome, "fake-transcripts")),
	}
	fakeProv := fake.New(fakeOpts...)
	if fakeScenario != "" {
		sc, err := fake.LoadScenario(fakeScenario)
		if err != nil {
			return nil, fmt.Errorf("fake scenario: %w", err)
		}
		if fakeProv, err = fake.NewWithScenario(sc, fakeOpts...); err != nil {
			return nil, fmt.Errorf("fake scenario: %w", err)
		}
	}
	if err := registry.Register(fakeProv); err != nil {
		return nil, fmt.Errorf("register fake provider: %w", err)
	}
	return registry, nil
}

// fastModelData is the slice of pkg/dataclient the session's Fast Model
// needs: live Config for resolution, the event log for fastmodel.call.
type fastModelData interface {
	Config(ctx context.Context) (contracts.Config, error)
	fastmodelevent.Appender
}

// newFastModel builds the session's Fast Model (in-session synthesis) on
// the same resolution as the Router's jobs (fastmodel.Resolve): Config is
// read on every call, so a Settings change applies to the next synthesis
// pass; "use my provider" goes through the provider's hermetic Completer,
// never its session-shaped OneShot; a provider without one, or mode off,
// is unconfigured, which synthesis skips. Each call is recorded as a
// fastmodel.call event on this session.
func newFastModel(data fastModelData, flags fastmodel.FlagFallback, providers *provider.Registry, sessionID string) *fastmodel.Runner {
	fm := fastmodel.NewDynamic(func(ctx context.Context) (fastmodel.DynamicConfig, error) {
		cfg, err := data.Config(ctx)
		if err != nil {
			return fastmodel.DynamicConfig{}, err
		}
		return fastmodel.Resolve(cfg, flags, providers), nil
	})
	fm.SetObserver(fastmodelevent.Observer(data, "session", sessionID))
	return fm
}

// resolveWorktreeRoot turns -worktree-root into Runner.WorktreeRoot. Empty
// derives $MADS_HOME/session-worktrees from -mads-home, the way the pipeline
// derives its own task-worktree root, so isolation needs no Router plumbing
// and e2e (a temporary MADS_HOME) isolates exactly like production. It is a
// sibling of the pipeline's $MADS_HOME/worktrees/<session>/<task>, never
// inside it: both are keyed by session ID. "off" disables isolation.
func resolveWorktreeRoot(flagValue, madsHome string) string {
	switch flagValue {
	case "off":
		return ""
	case "":
		return filepath.Join(madsHome, "session-worktrees")
	}
	return flagValue
}

func main() {
	// First thing: take the scoped token (and any stray install token) out
	// of this process's environment, so nothing it starts — the agent above
	// all — can inherit either (docs/LOCAL-FRONT-DOOR-DESIGN.md D4). The
	// install token itself is never handed over: this process reads it from
	// its file (H4).
	_, routerToken := localauth.TakeChildEnv()
	addr := flag.String("addr", "localhost:0", "TCP listen address, only for running this by hand (ignored with -socket; logs a warning)")
	socket := flag.String("socket", "", "Unix socket to listen on — what the Router passes (docs/LOCAL-FRONT-DOOR-DESIGN.md D9)")
	sessionID := flag.String("session-id", "", "session ID this process serves (required)")
	dataURL := flag.String("data-url", "http://localhost:17374", "Data Service base URL")
	routerURL := flag.String("router-url", "http://localhost:17373", "Router base URL (used by session-scoped capabilities, e.g. the orchestrate MCP server)")
	cwd := flag.String("cwd", ".", "provider session working directory")
	worktreeRoot := flag.String("worktree-root", "", `root dir for session worktrees (git repos only; empty: <mads-home>/session-worktrees; "off" disables isolation)`)
	shadowRoot := flag.String("shadow-root", shadow.DefaultRoot(), "base dir for per-session shadow git stores (docs/SHADOW-GIT-DIFFS-ADR.md; empty disables shadowing)")
	// The Router passes its own -fastmodel-* flags on, so in-session
	// synthesis resolves its Fast Model exactly as the Router's jobs do.
	fastmodelBaseURL := flag.String("fastmodel-base-url", "", "OpenAI-compatible Fast Model endpoint, used when Settings' Config doesn't set one (the Router passes its own)")
	fastmodelAPIKeyEnv := flag.String("fastmodel-api-key-env", "", "env var holding the Fast Model API key")
	fastmodelModel := flag.String("fastmodel-model", "", "Fast Model model name")
	madsHome := flag.String("mads-home", defaultMadsHome(), "local state root for credentials + MCP server registry (env MADS_HOME)")
	fakeScenario := flag.String("fake-scenario", "", "scenario YAML for the fake provider (tests; same format as `mads run -fake-scenario`)")
	tokenFile := flag.String("token-file", "", "the install token's file, read (and re-read on change) for Data Service calls (default <mads-home>/local.token); the Router passes it")
	madsCmd := flag.String("mads-cmd", "", "mads CLI binary for the orchestrate capability (default: $MADS_BIN, else the mads beside this binary, else $PATH)")
	flag.Parse()

	if *sessionID == "" {
		log.Fatal("session: -session-id is required")
	}

	if *tokenFile == "" {
		*tokenFile = localauth.Path(*madsHome)
	}
	data := dataclient.New(*dataURL, *sessionID, dataclient.WithTokenSource(localauth.FileSource(*tokenFile)))

	// Best-effort like the credstore/vault-refs opens below: an unreachable
	// Data Service here degrades to env_mode's zero value (inherit), not a
	// fatal error, since that's the same behavior spawned agents had before
	// env_mode existed.
	cfg, err := data.Config(context.Background())
	if err != nil {
		log.Printf("session: load config: %v (env_mode defaults to inherit)", err)
	}
	mode, passthrough, credEnv := resolveAgentEnv(cfg, os.Environ())

	registry, err := buildProviderRegistry(*madsHome, mode, passthrough, credEnv, *fakeScenario)
	if err != nil {
		log.Fatalf("session: %v", err)
	}

	r := runner.New(*sessionID, data, registry)
	r.Cwd = *cwd
	r.WorktreeRoot = resolveWorktreeRoot(*worktreeRoot, *madsHome)
	r.ShadowRoot = *shadowRoot
	r.RouterURL = *routerURL
	r.RouterToken = routerToken
	r.TokenFile = *tokenFile
	// Empty means "resolve it yourself": setupOrchestrate falls back to
	// pkg/madsbin ($MADS_BIN, then this binary's own directory, then $PATH).
	r.MadsCmd = *madsCmd
	// No Fast Model for the runner: its only consumer is the legacy
	// in-session synthesis engine, which never produced output in
	// production (its Fast Model used to be the fake provider). Task
	// synthesis is the Router's SynthesisReactor, endpoint-only by decision
	// (78cd4e59); giving this engine a working Fast Model would double it.
	// newFastModel (the same resolution as the Router's) stays for when a
	// session-side Fast Model consumer is wanted.
	// The -fastmodel-* flags stay accepted: the Router passes them to every
	// session child.
	_, _, _, _ = newFastModel, fastmodelBaseURL, fastmodelAPIKeyEnv, fastmodelModel

	// A credstore failure degrades to "no capabilities wired", not a fatal
	// error — same best-effort philosophy as every other optional step here.
	if cs, err := credstore.Open(filepath.Join(*madsHome, "credentials.json")); err != nil {
		log.Printf("session: open credential store: %v (capability wiring disabled)", err)
	} else {
		r.CredStore = cs
	}
	r.MCPRegistry = capability.NewRegistry(filepath.Join(*madsHome, "mcp"))

	// A vault-refs failure degrades to "no vault-backed credentials", not a
	// fatal error — same best-effort philosophy as credstore above.
	if refs, err := vault.OpenRefStore(filepath.Join(*madsHome, "vault-refs.json")); err != nil {
		log.Printf("session: open vault ref store: %v (vault credential resolution disabled)", err)
	} else {
		r.VaultResolver = &vault.Resolver{
			Refs: refs,
			Sources: map[string]vault.Source{
				"1password":           vault.NewOnePassword(vault.OnePasswordConfig{}),
				"aws-secrets-manager": vault.NewAWSSecretsManager(vault.AWSSecretsManagerConfig{}),
			},
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// Bound before r.Start so a taken port fails fast, before any provider
	// process is spawned.
	ln, err := childsock.ListenChild("session", *socket, *addr)
	if err != nil {
		log.Fatalf("session: listen: %v", err)
	}

	if err := r.Start(ctx); err != nil {
		log.Printf("session: start: %v", err)
		os.Exit(startFailureStatus(err))
	}

	// "listening on <addr>" is the Supervisor's readiness signal (see
	// services/router/internal/child). Emit it only after r.Start succeeds:
	// a child whose runner failed to start (e.g. an unresolvable provider)
	// must read as never-ready rather than announce a port it will abandon
	// a moment later.
	log.Printf("session: listening on %s", ln.Addr())

	// Only the Router calls a session. On its Unix socket the directory's
	// 0700 and the same-user check keep everyone else out and no browser can
	// reach it; a hand-run TCP port still gets localguard against pages.
	handler := api.New(r)
	if *socket == "" {
		handler = localguard.New("session", "", nil).Wrap(handler)
	}
	srv := &http.Server{Handler: handler}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case <-r.Died:
		// The provider process ended mid-turn: this is the Router's
		// crash-supervision signal (spec §15), not a clean shutdown. Exit
		// immediately without releasing leases or flipping Activity —
		// that bookkeeping belongs to the Router reacting to this OS
		// process exiting unexpectedly, not to us.
		log.Print("session: provider died mid-turn, exiting")
		// Let connected viewers' last frames (unsaved, the error) reach
		// them first, bounded so a stalled one can't hold the exit.
		r.DrainStreams(diedDrain)
		os.Exit(1)
	case err := <-serveErr:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("session: serve: %v", err)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if err := r.Shutdown(shutdownCtx); err != nil {
			log.Printf("session: runner shutdown: %v", err)
		}
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("session: http shutdown: %v", err)
		}
	}
}

// startFailureStatus is the exit status for a runner that failed to start:
// childsock.ExitSignInRequired when the harness refused its signed-out login
// (the runner has signed it out), which the Router reads as that refusal;
// 1, as log.Fatal, for anything else.
func startFailureStatus(err error) int {
	if errors.Is(err, provider.ErrSignInRequired) {
		return childsock.ExitSignInRequired
	}
	return 1
}
