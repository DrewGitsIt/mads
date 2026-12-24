package acprpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

func TestDiscoverModelsListsAndDefault(t *testing.T) {
	e := testEngine(t, gooseConfig(), "goose", t.TempDir())
	models, err := e.DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	want := []provider.Model{
		{ID: "fake-default", Name: "Fake Default", Default: true},
		{ID: "fake-alt", Name: "Fake Alt"},
	}
	if len(models) != len(want) {
		t.Fatalf("models = %+v, want %+v", models, want)
	}
	for i := range want {
		if !reflect.DeepEqual(models[i], want[i]) {
			t.Fatalf("models[%d] = %+v, want %+v", i, models[i], want[i])
		}
	}
}

func TestDiscoverModelsMissingBinary(t *testing.T) {
	cfg := gooseConfig()
	cfg.Bin = filepath.Join(t.TempDir(), "no-such-agent")
	cfg.SpawnArgs = []string{"acp"}
	_, err := New(cfg).DiscoverModels(context.Background())
	if !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("err = %v, want ErrDiscoveryUnavailable", err)
	}
}

func TestDiscoverModelsNoModelOptionID(t *testing.T) {
	cfg := gooseConfig()
	cfg.ModelConfigOptionID = ""
	_, err := testEngine(t, cfg, "goose", t.TempDir()).DiscoverModels(context.Background())
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// The probe's session is an artifact of asking a question, so it must not
// survive as a user-visible session. session/close alone leaves it
// persisted: goose had accumulated 1,011 rows in sessions.db from earlier
// discovery probes before this was fixed, and a per-boot warm would add
// one every startup.
func TestDiscoverModelsDeletesItsThrowawaySession(t *testing.T) {
	dir := t.TempDir()
	if _, err := testEngine(t, gooseConfig(), "goose", dir).DiscoverModels(context.Background()); err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "delete-called")); err != nil {
		t.Errorf("probe did not send session/delete: %v", err)
	}
}

// goose 1.45.0 serves session/delete without advertising it, so gating
// the probe's delete on the advertisement skipped it there — 487 leaked
// rows on pop-os. The delete is sent regardless.
func TestDiscoverModelsDeletesWhenDeleteIsUnadvertised(t *testing.T) {
	dir := t.TempDir()
	if _, err := testEngine(t, gooseConfig(), "goose-1.45", dir).DiscoverModels(context.Background()); err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 || !strings.HasPrefix(got[0], "sess_") {
		t.Fatalf("deleted %v: want the probe's session", got)
	}
}

// An agent that really lacks session/delete answers -32601: discovery
// still succeeds (the session stays; nothing else can remove it).
func TestDiscoverModelsToleratesMethodNotFoundDelete(t *testing.T) {
	dir := t.TempDir()
	cfg := gooseConfig()
	cfg.ModelConfigOptionID = ""
	models, err := testEngine(t, cfg, "selector", dir).DiscoverModels(context.Background())
	if err != nil || len(models) == 0 {
		t.Fatalf("DiscoverModels = %v, %v", models, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "delete-called")); err != nil {
		t.Fatalf("session/delete not tried: %v", err)
	}
}

// A session/new that persists the session and then never answers (goose
// on an unreachable ollama) leaves no id; the probe's scratch dir is its
// own, so the session listed there is deleted.
func TestDiscoverModelsCleansUpAPersistedSessionAfterSessionNewTimesOut(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := testEngine(t, gooseConfig(), "goose", dir, "MADS_FAKE_ACP_NEW_HANG=1").DiscoverModels(ctx)
	if !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("err = %v", err)
	}
	listed := lines(filepath.Join(dir, "sessions"))
	if len(listed) != 2 {
		t.Fatalf("sessions %v: want the one the hung session/new persisted", listed)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 || got[0] != listed[0] {
		t.Fatalf("deleted %v: want %s", got, listed[0])
	}
}

// discard runs on its own short context: a probe whose own context is
// already done must still delete.
func TestDiscardIgnoresTheCallContext(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	sess, err := testEngine(t, gooseConfig(), "goose", dir).Start(ctx, provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir(), Trust: provider.TrustFull})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	cancel()
	if err := sess.(*streamSession).discard(); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if got := lines(filepath.Join(dir, "deleted")); len(got) != 1 {
		t.Fatalf("deleted %v", got)
	}
}

// An agent carrying only ACP's `models` selector — hermes ships 70 models
// this way with no configOptions at all — must be discoverable. Reading
// just the configOption made it look model-less.
func TestDiscoverModelsFromSelectorOnly(t *testing.T) {
	cfg := gooseConfig()
	cfg.ModelConfigOptionID = ""
	models, err := testEngine(t, cfg, "selector", t.TempDir()).DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	want := []provider.Model{
		{ID: "sel-a", Name: "Selector A"},
		{ID: "sel-b", Name: "Selector B", Default: true},
		// No name on the wire: the id is the only label the UI can show.
		{ID: "sel-c", Name: "sel-c"},
	}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("models = %+v, want %+v", models, want)
	}
}

// Where an agent ships both surfaces (codex), the selector wins: it is the
// finer-grained list and the only one that names the live selection.
func TestDiscoverModelsPrefersSelectorOverConfigOption(t *testing.T) {
	models, err := testEngine(t, gooseConfig(), "dual", t.TempDir()).DiscoverModels(context.Background())
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	for _, m := range models {
		if m.ID == "fake-default" || m.ID == "fake-alt" {
			t.Fatalf("models = %+v, want the selector's ids, not the configOption's", models)
		}
	}
	if len(models) != 3 || models[1].ID != "sel-b" || !models[1].Default {
		t.Fatalf("models = %+v, want the 3 selector entries with sel-b current", models)
	}
}

// An agent with neither surface is a different fact from one offering an
// empty list, and the distinction has to survive to the caller: silently
// returning no models is what hid hermes.
func TestDiscoverModelsNoSurfaceAtAll(t *testing.T) {
	_, err := testEngine(t, gooseConfig(), "bare", t.TempDir()).DiscoverModels(context.Background())
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

// Selection must use the setter matching the surface discovery read from,
// or the picker offers ids that cannot be selected. The fake rejects a
// configOption value arriving at session/set_model and vice versa.
func TestStartSelectsModelViaSetModel(t *testing.T) {
	cfg := gooseConfig()
	cfg.ModelConfigOptionID = ""
	e := testEngine(t, cfg, "selector", t.TempDir())
	sess, err := e.Start(context.Background(), provider.StartOptions{
		Mode: provider.ModeACP, Cwd: t.TempDir(), Trust: provider.TrustFull, Model: "sel-a",
	})
	if err != nil {
		t.Fatalf("Start with a selector model: %v", err)
	}
	_ = sess.Close()
}

// The configOption path is unchanged for agents that only offer it — goose
// is the shipped one, and it must not start riding session/set_model.
func TestStartSelectsModelViaConfigOption(t *testing.T) {
	e := testEngine(t, gooseConfig(), "goose", t.TempDir())
	sess, err := e.Start(context.Background(), provider.StartOptions{
		Mode: provider.ModeACP, Cwd: t.TempDir(), Trust: provider.TrustFull, Model: "fake-alt",
	})
	if err != nil {
		t.Fatalf("Start with a configOption model: %v", err)
	}
	_ = sess.Close()
}

// A probe that times out must not leave anything behind: the goose
// desktop launcher answered `goose acp` by opening its GUI, never spoke
// ACP, and every retry orphaned the GUI's children (ppid 1).
func TestDiscoverModelsTimeoutKillsTheWholeTree(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	bin := filepath.Join(dir, "silent-agent")
	script := "#!/bin/sh\nsleep 300 &\necho $! > " + pidFile + "\nexec sleep 300\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := gooseConfig()
	cfg.Bin = bin
	cfg.SpawnArgs = nil
	cfg.OwnProcessTree = false // the binding's choice; the probe overrides it
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := New(cfg).DiscoverModels(ctx); !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("err = %v, want ErrDiscoveryUnavailable", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the fake never started its child: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the probe's child %d outlived it", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
