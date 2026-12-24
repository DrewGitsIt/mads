package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/credstore"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/localguard"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/pkg/repostate"
	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/kirocli"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/gitstate"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

func TestHealth(t *testing.T) {
	data := dataclient.New("http://localhost:0", "router")
	sup := supervisor.New(data, nil, nil, nil)
	reg := registryclient.New("")
	jobs := job.New(data, fastmodel.New(fake.New(), fastmodel.Config{}), reg)
	providers := provider.NewRegistry()
	if err := providers.Register(fake.New()); err != nil {
		t.Fatal(err)
	}
	creds, err := credstore.Open(t.TempDir() + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newMux(data, sup, jobs, providers, creds, nil, nil, nil, nil, reg, t.TempDir(), nil, "", nil, "", identity{}, localguard.New("router", "", nil), nil, nil, frontDoor{}, nil, nil, nil, nil, nil, nil, nil))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /health = %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["service"] != "router" || body["status"] != "ok" {
		t.Errorf("unexpected health body: %v", body)
	}
}

// TestGuardRefusesForgedRequests: the Router as main() wires it refuses a
// DNS-rebinding request and a blind cross-site POST before any handler runs
// (POST /sessions would start an agent with the page's prompt), while the
// same request from a local program reaches the handler.
func TestGuardRefusesForgedRequests(t *testing.T) {
	data := dataclient.New("http://localhost:0", "router")
	sup := supervisor.New(data, nil, nil, nil)
	reg := registryclient.New("")
	jobs := job.New(data, fastmodel.New(fake.New(), fastmodel.Config{}), reg)
	providers := provider.NewRegistry()
	creds, err := credstore.Open(t.TempDir() + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newMux(data, sup, jobs, providers, creds, nil, nil, nil, nil, reg, t.TempDir(), nil, "", nil, "", identity{}, localguard.New("router", "", localguard.DevServerOrigins), nil, nil, frontDoor{}, nil, nil, nil, nil, nil, nil, nil))
	defer srv.Close()

	post := func(host string, headers map[string]string) int {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/sessions", strings.NewReader(`{"opening_prompt":"run this"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "text/plain")
		if host != "" {
			req.Host = host
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := post("attacker.example:17373", map[string]string{"Origin": "http://attacker.example:17373", "Sec-Fetch-Site": "same-origin"}); code != http.StatusForbidden {
		t.Errorf("DNS rebinding: %d, want 403", code)
	}
	if code := post("", map[string]string{"Origin": "https://attacker.example", "Sec-Fetch-Site": "cross-site"}); code != http.StatusForbidden {
		t.Errorf("blind cross-site POST: %d, want 403", code)
	}
	if code := post("", map[string]string{"Origin": "http://localhost:3000", "Sec-Fetch-Site": "same-site"}); code != http.StatusForbidden {
		t.Errorf("another local dev server: %d, want 403", code)
	}
	// A program: no browser headers. It gets past the guard to the handler
	// (which fails on its own terms here — there's no Data Service).
	if code := post("", nil); code == http.StatusForbidden {
		t.Errorf("local program: 403, want the handler's answer")
	}
	if code := post("", map[string]string{"Origin": "http://localhost:5173", "Sec-Fetch-Site": "same-site"}); code == http.StatusForbidden {
		t.Errorf("UI dev server: 403, want the handler's answer")
	}
}

// Without test mode (MADS_TEST_PROVIDERS) the scripted fake provider is not
// registered: it would otherwise show in the model picker and Settings.
func TestBuildProviderRegistryLeavesOutFakeOutsideTestMode(t *testing.T) {
	reg, err := buildProviderRegistry(t.TempDir(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Get("fake"); err == nil {
		t.Error("fake is registered outside test mode")
	}
	if _, err := reg.Get("claude-code"); err != nil {
		t.Errorf("claude-code: %v", err)
	}
}

// TestBuildProviderRegistryIncludesGoose pins the registration set main()
// boots with: goose, hermes, codex and antigravity alongside the
// pre-existing three, proving the extraction out of main() was lossless.
func TestBuildProviderRegistryIncludesGoose(t *testing.T) {
	reg, err := buildProviderRegistry(t.TempDir(), true, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude-code", "kiro-cli", "goose", "hermes", "codex", "antigravity", "fake"} {
		p, err := reg.Get(name)
		if err != nil {
			t.Fatalf("Get(%q): %v", name, err)
		}
		if p.Name() != name {
			t.Errorf("Get(%q).Name() = %q, want %q", name, p.Name(), name)
		}
	}
}

// TestProvidersEndpointListsGoose confirms GET /providers serves a goose
// row with its behavior matrix straight from the registry — the goose
// registration needed no handler changes (reads.go iterates the registry).
func TestProvidersEndpointListsGoose(t *testing.T) {
	providers, err := buildProviderRegistry(t.TempDir(), true, "")
	if err != nil {
		t.Fatal(err)
	}
	data := dataclient.New("http://localhost:0", "router")
	sup := supervisor.New(data, nil, nil, nil)
	reg := registryclient.New("")
	jobs := job.New(data, fastmodel.New(fake.New(), fastmodel.Config{}), reg)
	creds, err := credstore.Open(t.TempDir() + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newMux(data, sup, jobs, providers, creds, nil, nil, nil, nil, reg, t.TempDir(), nil, "", nil, "", identity{}, localguard.New("router", "", nil), nil, nil, frontDoor{}, nil, nil, nil, nil, nil, nil, nil))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/providers")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /providers = %d, want 200", resp.StatusCode)
	}
	var rows []struct {
		Name   string          `json:"name"`
		Matrix json.RawMessage `json:"matrix"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name == "goose" {
			if len(row.Matrix) == 0 || string(row.Matrix) == "null" {
				t.Fatalf("goose row has no behavior matrix: %s", row.Matrix)
			}
			return
		}
	}
	t.Fatalf("GET /providers has no goose row: %+v", rows)
}

func testRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	if err := reg.Register(fake.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(kirocli.New(kirocli.Config{})); err != nil {
		t.Fatal(err)
	}
	return reg
}

// An explicit Config field always wins over the -fastmodel-* flags — no
// ambiguity when both are present.
func TestFastModelDynamicConfigEndpointModeConfigWinsOverFlags(t *testing.T) {
	cfg := contracts.Config{
		FastModelMode:      contracts.FastModelModeEndpoint,
		FastModelBaseURL:   "https://config.example.com",
		FastModelAPIKeyEnv: "CONFIG_KEY",
		FastModel:          "config-model",
	}
	got := fastModelDynamicConfig(cfg, "https://flag.example.com", "FLAG_KEY", "flag-model", testRegistry(t))
	want := fastmodel.DynamicConfig{Model: "config-model", BaseURL: "https://config.example.com", APIKeyEnv: "CONFIG_KEY"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Endpoint mode with no Config endpoint falls back to the -fastmodel-*
// flags — the pre-mode-selector zero-config path some deployments still
// rely on (e.g. a flag-only docker-compose setup).
func TestFastModelDynamicConfigEndpointModeFallsBackToFlags(t *testing.T) {
	cfg := contracts.Config{FastModelMode: contracts.FastModelModeEndpoint}
	got := fastModelDynamicConfig(cfg, "https://flag.example.com", "FLAG_KEY", "flag-model", testRegistry(t))
	want := fastmodel.DynamicConfig{Model: "flag-model", BaseURL: "https://flag.example.com", APIKeyEnv: "FLAG_KEY"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Provider mode resolves cfg.DefaultProvider from the registry and passes
// it through for dynamicBackend to use via its Completer capability.
func TestFastModelDynamicConfigProviderMode(t *testing.T) {
	cfg := contracts.Config{FastModelMode: contracts.FastModelModeProvider, DefaultProvider: "fake", FastModel: "fake-model"}
	reg := testRegistry(t)
	got := fastModelDynamicConfig(cfg, "", "", "", reg)
	want, err := reg.Get("fake")
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != want || got.Model != "fake-model" || got.BaseURL != "" {
		t.Errorf("got %+v, want Provider=%v Model=fake-model BaseURL=\"\"", got, want)
	}
}

// Provider mode with an unregistered DefaultProvider must go dormant
// (BaseURL and Provider both unset), never a hard failure.
func TestFastModelDynamicConfigProviderModeUnknownProviderIsDormant(t *testing.T) {
	cfg := contracts.Config{FastModelMode: contracts.FastModelModeProvider, DefaultProvider: "no-such-provider"}
	got := fastModelDynamicConfig(cfg, "", "", "", testRegistry(t))
	if got.Provider != nil || got.BaseURL != "" {
		t.Errorf("got %+v, want dormant (no Provider, no BaseURL)", got)
	}
}

// Provider mode with no DefaultProvider set defaults to claude-code — the
// "unconfigured mads with claude-code default" acceptance criterion.
func TestFastModelDynamicConfigProviderModeDefaultsToClaudeCode(t *testing.T) {
	reg := provider.NewRegistry()
	if err := reg.Register(claudecode.New(claudecode.Config{})); err != nil {
		t.Fatal(err)
	}
	cfg := contracts.Config{FastModelMode: contracts.FastModelModeProvider}
	got := fastModelDynamicConfig(cfg, "", "", "", reg)
	want, err := reg.Get("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != want {
		t.Errorf("Provider = %v, want the registered claude-code provider", got.Provider)
	}
}

// Off mode leaves the backend unconfigured regardless of what Config or the
// flags otherwise contain.
func TestFastModelDynamicConfigOffMode(t *testing.T) {
	cfg := contracts.Config{
		FastModelMode:    contracts.FastModelModeOff,
		FastModelBaseURL: "https://config.example.com",
		DefaultProvider:  "fake",
	}
	got := fastModelDynamicConfig(cfg, "https://flag.example.com", "", "", testRegistry(t))
	if got != (fastmodel.DynamicConfig{}) {
		t.Errorf("got %+v, want zero value (off mode)", got)
	}
}

// An unset FastModelMode (pre-mode-selector install) with no endpoint
// configured anywhere resolves to provider mode — the zero-config default
// flips from dormant to working (spec).
func TestFastModelDynamicConfigUnsetModeDefaultsToProvider(t *testing.T) {
	reg := testRegistry(t)
	cfg := contracts.Config{DefaultProvider: "fake"}
	got := fastModelDynamicConfig(cfg, "", "", "", reg)
	want, err := reg.Get("fake")
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != want || got.BaseURL != "" {
		t.Errorf("got %+v, want the fake provider, no BaseURL", got)
	}
}

// An unset FastModelMode with a flag-only endpoint (Config.FastModelBaseURL
// empty) must still resolve to endpoint mode — the regression this test
// guards: a pre-mode-selector install configured entirely via
// -fastmodel-base-url must keep working after this field is introduced.
func TestFastModelDynamicConfigUnsetModePreservesFlagOnlyEndpoint(t *testing.T) {
	cfg := contracts.Config{DefaultProvider: "fake"}
	got := fastModelDynamicConfig(cfg, "https://flag.example.com", "FLAG_KEY", "flag-model", testRegistry(t))
	want := fastmodel.DynamicConfig{Model: "flag-model", BaseURL: "https://flag.example.com", APIKeyEnv: "FLAG_KEY"}
	if got != want {
		t.Errorf("got %+v, want %+v (flag-only endpoint must still win over the provider default)", got, want)
	}
}

// A repo change is announced as one stored repo.changed, with no session,
// naming the main checkout and the git dir.
func TestAnnounceRepoChange(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	announceRepoChange(data)("/work/mads/.git")
	events, err := data.Events(context.Background(), 0, "", []string{string(contracts.RepoChanged)})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].SessionID != "" {
		t.Fatalf("events = %+v, want one session-less repo.changed", events)
	}
	var p contracts.RepoChangedPayload
	if err := json.Unmarshal(events[0].Payload, &p); err != nil || p.Repo != "/work/mads" || p.GitDir != "/work/mads/.git" {
		t.Errorf("payload = %+v, %v", p, err)
	}
}

// The 30 s sweep of active sessions' repos is gone: repo state watches the
// checkouts gitstate's kept sessions use (from memory), and a settled
// change there — a commit by someone else — still recounts the session
// working in that repo, without a turn of its own, and announces
// repo.changed.
func TestRepoChangeRecountsKeptSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	data := dataclient.New(datatest.Start(t), "router")
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main", ".")
	git("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	sess := contracts.Session{Name: "B", Provider: "fake", Dir: repo, Isolation: contracts.IsolationCurrentDir}
	if err := data.CreateSession(ctx, &sess); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(repo, "scratch.md")
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := data.RecordFileChange(ctx, &contracts.FileChange{SessionID: sess.ID, Path: file, Change: "added", Origin: contracts.OriginToolUse}); err != nil {
		t.Fatal(err)
	}

	var repoState *repostate.Service
	gs := gitstate.New(gitstate.Options{
		Emit:           api.GitStateEmitter(data),
		Debounce:       50 * time.Millisecond,
		TargetsChanged: func() { repoState.Reconcile() },
	})
	t.Cleanup(gs.Close)
	repoState = repostate.NewService(ctx, gs.Checkouts, onRepoChange(data, gs))
	sup := supervisor.New(data, nil, nil, nil)
	reg := registryclient.New("")
	jobs := job.New(data, fastmodel.New(fake.New(), fastmodel.Config{}), reg)
	providers := provider.NewRegistry()
	creds, err := credstore.Open(t.TempDir() + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newMux(data, sup, jobs, providers, creds, nil, nil, nil, nil, reg, t.TempDir(), nil, "", nil, "", identity{}, localguard.New("router", "", nil), repoState, gs, frontDoor{}, nil, nil, nil, nil, nil, nil, nil))
	t.Cleanup(srv.Close)

	// A window opens it: the session is kept, and its checkout watched.
	resp, err := http.Post(srv.URL+"/sessions/"+sess.ID+"/worktree/refresh", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("refresh: %d, want 202", resp.StatusCode)
	}
	uncommitted := func() int {
		rec, err := data.Session(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rec.UncommittedCount
	}
	waitFor(t, "the first recount", func() bool { return uncommitted() == 1 })
	waitFor(t, "the session's checkout in the watch list", func() bool {
		got, _ := gs.Checkouts(ctx)
		return len(got) == 1 && sameDir(got[0], repo)
	})
	time.Sleep(300 * time.Millisecond) // the watcher's reconcile

	git("add", "scratch.md")
	git("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "someone else")
	waitFor(t, "a recount after someone else's commit", func() bool { return uncommitted() == 0 })
	waitFor(t, "repo.changed", func() bool {
		evs, _ := data.Events(ctx, 0, "", []string{string(contracts.RepoChanged)})
		return len(evs) > 0
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func sameDir(a, b string) bool {
	ra, _ := filepath.EvalSymlinks(a)
	rb, _ := filepath.EvalSymlinks(b)
	return ra == rb
}

// The Router's -fastmodel-* flags ride along to every Session Service
// child, so in-session synthesis resolves the same endpoint; unset flags
// pass nothing.
func TestFastModelSessionArgs(t *testing.T) {
	if got := fastModelSessionArgs("", "", ""); len(got) != 0 {
		t.Errorf("no flags = %q", got)
	}
	got := fastModelSessionArgs("https://fm.example", "", "m")
	want := []string{"-fastmodel-base-url", "https://fm.example", "-fastmodel-model", "m"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}
