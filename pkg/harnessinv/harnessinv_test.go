package harnessinv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnesspin"
)

// device is a scratch device: an empty HOME, MADS_HOME and PATH, with
// helpers to install fake harness binaries into it.
type device struct {
	t                     *testing.T
	home, madsHome, path1 string
}

func newDevice(t *testing.T) *device {
	t.Helper()
	t.Cleanup(harnesscatalog.SetForTesting(harnesscatalog.Hermetic(harnesscatalog.All())))
	d := &device{t: t, home: t.TempDir(), madsHome: t.TempDir(), path1: t.TempDir()}
	t.Setenv("HOME", d.home)
	t.Setenv("MADS_HOME", d.madsHome)
	t.Setenv("PATH", d.path1)
	t.Setenv(binlocate.EnvAgentBinDir, "")
	for _, v := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "HERMES_HOME", "KIRO_HOME"} {
		t.Setenv(v, "")
	}
	return d
}

// install writes an executable at path (relative paths are under HOME).
func (d *device) install(path string) string {
	d.t.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(d.home, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		d.t.Fatal(err)
	}
	return path
}

// fakeProbe answers version probes from a path → output table and counts
// calls per path.
type fakeProbe struct {
	mu      sync.Mutex
	outputs map[string]string
	calls   map[string]int
}

func newProbe(outputs map[string]string) *fakeProbe {
	return &fakeProbe{outputs: outputs, calls: map[string]int{}}
}

func (p *fakeProbe) probe(_ context.Context, path string, _ []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls[path]++
	if out, ok := p.outputs[path]; ok {
		return out, nil
	}
	// The scanner probes a copy's realpath; tests name the path they
	// installed. They differ where the temp dir is behind a symlink (macOS:
	// /var -> /private/var).
	for name, out := range p.outputs {
		if real, err := filepath.EvalSymlinks(name); err == nil && real == path {
			return out, nil
		}
	}
	return "", nil
}

func (p *fakeProbe) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		n += c
	}
	return n
}

func find(t *testing.T, inv Inventory, id string) Harness {
	t.Helper()
	for _, h := range inv.Harnesses {
		if h.ID == id {
			return h
		}
	}
	t.Fatalf("%s not in inventory: %+v", id, inv.Harnesses)
	return Harness{}
}

func hasNotice(h Harness, code string) bool {
	for _, n := range h.Notices {
		if n.Code == code {
			return true
		}
	}
	return false
}

func TestTerminalCopyIsChosenAndOtherVersionsFlagged(t *testing.T) {
	d := newDevice(t)
	onPath := d.install(filepath.Join(d.path1, "goose"))
	installer := d.install(".local/bin/goose") // a catalog location
	p := newProbe(map[string]string{onPath: " 1.45.0", installer: " 1.57.1"})

	inv := NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Scan(context.Background())
	g := find(t, inv, "goose")

	if g.Chosen != onPath || g.ChosenBy != "path" {
		t.Errorf("chosen = %q by %q; want the PATH copy", g.Chosen, g.ChosenBy)
	}
	if len(g.Copies) != 2 || g.Copies[0].Version != "1.45.0" || g.Copies[1].Version != "1.57.1" {
		t.Errorf("copies = %+v", g.Copies)
	}
	if g.Copies[1].Channel != "goose-installer" {
		t.Errorf("channel = %q; want the catalog's goose-installer", g.Copies[1].Channel)
	}
	if !hasNotice(g, NoticeVersionsDiffer) {
		t.Errorf("notices = %+v; want versions_differ", g.Notices)
	}
}

func TestPinChoosesAndAMissingPinIsReported(t *testing.T) {
	d := newDevice(t)
	onPath := d.install(filepath.Join(d.path1, "goose"))
	installer := d.install(".local/bin/goose")
	p := newProbe(map[string]string{onPath: "1.45.0", installer: "1.57.1"})
	if err := harnesspin.Set(d.madsHome, "goose", installer); err != nil {
		t.Fatal(err)
	}
	s := NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe})

	g := find(t, s.Scan(context.Background()), "goose")
	if g.Chosen != installer || g.ChosenBy != "pin" || hasNotice(g, NoticePinMissing) {
		t.Errorf("pinned: chosen = %q by %q, notices %+v", g.Chosen, g.ChosenBy, g.Notices)
	}

	if err := os.Remove(installer); err != nil {
		t.Fatal(err)
	}
	g = find(t, s.Scan(context.Background()), "goose")
	if g.Chosen != onPath || !hasNotice(g, NoticePinMissing) {
		t.Errorf("pinned copy removed: chosen = %q, notices %+v; want the PATH copy and pin_missing", g.Chosen, g.Notices)
	}
}

func TestVersionsProbedOnlyWhenFingerprintChanges(t *testing.T) {
	d := newDevice(t)
	codex := d.install(filepath.Join(d.path1, "codex"))
	p := newProbe(map[string]string{codex: "codex-cli 0.172.0"})

	first := NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe})
	first.Scan(context.Background())
	first.Scan(context.Background())
	if p.total() != 1 {
		t.Fatalf("two scans of an unchanged binary probed %d times; want 1", p.total())
	}

	// A new Scanner (a restart) reads the persisted cache.
	NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Scan(context.Background())
	if p.total() != 1 {
		t.Fatalf("after a restart: %d probes; want the cached version", p.total())
	}

	// A self-updater swaps the binary: new mtime, new fingerprint.
	p.outputs[codex] = "codex-cli 0.173.0"
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(codex, later, later); err != nil {
		t.Fatal(err)
	}
	inv := first.Scan(context.Background())
	if c := find(t, inv, "codex").Copies[0]; p.total() != 2 || c.Version != "0.173.0" {
		t.Errorf("after an update: %d probes, version %q; want a re-probe reading 0.173.0", p.total(), c.Version)
	}
}

func TestDesktopAppIsNeverProbedOrChosen(t *testing.T) {
	d := newDevice(t)
	app := t.TempDir()
	d.install(filepath.Join(app, "Goose"))
	d.install(filepath.Join(app, "chrome-sandbox"))
	if err := os.Symlink(filepath.Join(app, "Goose"), filepath.Join(d.path1, "goose")); err != nil {
		t.Fatal(err)
	}
	p := newProbe(nil)

	g := find(t, NewScanner(Options{Probe: p.probe}).Scan(context.Background()), "goose")
	if p.total() != 0 {
		t.Errorf("a desktop app was probed %d times", p.total())
	}
	if g.Chosen != "" || len(g.Copies) != 1 || !g.Copies[0].DesktopApp || !hasNotice(g, NoticeOnlyDesktopApp) {
		t.Errorf("goose = %+v; want the app listed as a desktop app, nothing chosen, only_desktop_app", g)
	}
}

func TestReportedCopiesAreNeverChosenOrCounted(t *testing.T) {
	d := newDevice(t)
	cli := d.install(".local/bin/claude")
	desktop := d.install(".config/Claude/claude-code/2.1.215/claude")
	p := newProbe(map[string]string{cli: "2.1.322 (Claude Code)", desktop: "2.1.215 (Claude Code)"})

	c := find(t, NewScanner(Options{Probe: p.probe}).Scan(context.Background()), "claude-code")
	if c.Chosen != cli {
		t.Errorf("chosen = %q; want the CLI", c.Chosen)
	}
	var role string
	for _, cp := range c.Copies {
		if cp.Path == desktop {
			role = cp.Role
			if cp.Chosen {
				t.Error("Claude Desktop's copy was chosen")
			}
		}
	}
	if role != "claude-desktop" {
		t.Errorf("Claude Desktop's copy role = %q", role)
	}
	if hasNotice(c, NoticeVersionsDiffer) {
		t.Error("a reported-only copy counted toward versions_differ")
	}
}

func TestSignInAndConfigFollowRelocation(t *testing.T) {
	d := newDevice(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	d.install(filepath.Join(d.path1, "codex"))
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := find(t, NewScanner(Options{Probe: newProbe(nil).probe}).Scan(context.Background()), "codex")
	if c.ConfigHome != codexHome || !c.ConfigFound {
		t.Errorf("config home = %q (found %v); want $CODEX_HOME", c.ConfigHome, c.ConfigFound)
	}
	if len(c.Auth) != 1 || !c.Auth[0].Found || c.Auth[0].Means != "signed_in" {
		t.Errorf("auth = %+v; want auth.json found", c.Auth)
	}
}

func TestDetectOnlyHarnessesAppearOnlyWhenFound(t *testing.T) {
	d := newDevice(t)
	if err := os.MkdirAll(filepath.Join(d.home, ".copilot"), 0o755); err != nil {
		t.Fatal(err)
	}
	qwen := d.install(filepath.Join(d.path1, "qwen"))
	p := newProbe(map[string]string{qwen: "0.30.1"})

	inv := NewScanner(Options{Probe: p.probe}).Scan(context.Background())
	if g := find(t, inv, "qwen"); g.Adapter != "" || g.Copies[0].Version != "0.30.1" {
		t.Errorf("qwen = %+v", g)
	}
	if c := find(t, inv, "copilot"); !hasNotice(c, NoticeConfigNoBinary) {
		t.Errorf("copilot notices = %+v; want config_without_binary", c.Notices)
	}
	for _, h := range inv.Harnesses {
		if h.ID == "aider" {
			t.Error("a detect-only harness with nothing found was listed")
		}
	}
	// Adapter harnesses are always listed, found or not.
	if k := find(t, inv, "kiro-cli"); len(k.Copies) != 0 || k.Chosen != "" {
		t.Errorf("kiro-cli = %+v", k)
	}
}

func TestAgyInstallerCopyAndSignInMarker(t *testing.T) {
	d := newDevice(t)
	agy := d.install(".local/bin/agy") // install.sh's location, off PATH
	p := newProbe(map[string]string{agy: "1.6.3\n"})
	scan := func() Harness {
		return find(t, NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Scan(context.Background()), "agy")
	}

	h := scan()
	if h.Adapter != "antigravity" || h.Chosen != agy || h.ChosenBy != "location" {
		t.Fatalf("agy = %+v; want the installer copy chosen by location", h)
	}
	if c := h.Copies[0]; c.Version != "1.6.3" || c.Channel != "agy-installer" {
		t.Errorf("copy = %+v; want 1.6.3 on agy-installer", c)
	}
	if h.Update == nil || len(h.Update.Argv) != 2 || h.Update.Argv[1] != "update" {
		t.Errorf("update = %+v; want agy update", h.Update)
	}
	home := filepath.Join(d.home, ".gemini", "antigravity-cli")
	if h.ConfigHome != home || h.ConfigFound || len(h.Auth) != 1 || h.Auth[0].Found {
		t.Errorf("before sign-in: home %q found %v auth %+v", h.ConfigHome, h.ConfigFound, h.Auth)
	}

	// The marker is only ever stat'ed: an unreadable token file still
	// counts, so the scan can't have opened it.
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(home, "antigravity-oauth-token-unified")
	if err := os.WriteFile(token, []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(token); err == nil {
		_ = f.Close()
		t.Skip("running with privileges that can read a 0000 file")
	}
	h = scan()
	if !h.ConfigFound || len(h.Auth) != 1 || !h.Auth[0].Found || h.Auth[0].Means != "signed_in" {
		t.Errorf("after sign-in: found %v auth %+v; want the marker found", h.ConfigFound, h.Auth)
	}
}

func TestHermeticScanSeesOnlyAgentBinDir(t *testing.T) {
	d := newDevice(t)
	d.install(filepath.Join(d.path1, "codex"))
	binDir := t.TempDir()
	standIn := d.install(filepath.Join(binDir, "codex"))
	t.Setenv(binlocate.EnvAgentBinDir, binDir)

	c := find(t, NewScanner(Options{Probe: newProbe(nil).probe}).Scan(context.Background()), "codex")
	if len(c.Copies) != 1 || c.Copies[0].Path != standIn || c.Chosen != standIn {
		t.Errorf("codex = %+v; want only the stand-in", c)
	}
}

func TestReadyCheckBlocksProbe(t *testing.T) {
	d := newDevice(t)
	acp := d.install(filepath.Join(d.path1, "hermes-acp"))
	saved := ReadyChecks["hermes"]
	ReadyChecks["hermes"] = func(string) error { return os.ErrPermission }
	t.Cleanup(func() { ReadyChecks["hermes"] = saved })
	p := newProbe(map[string]string{acp: "0.22.2"})

	h := find(t, NewScanner(Options{Probe: p.probe}).Scan(context.Background()), "hermes")
	if p.total() != 0 || !strings.Contains(h.Copies[0].VersionError, "not probed") {
		t.Errorf("probes = %d, copy = %+v; want no probe and the reason", p.total(), h.Copies[0])
	}
}

func TestRealProbeTimesOutWholeGroup(t *testing.T) {
	dir := t.TempDir()
	slow := filepath.Join(dir, "slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runProbe(ctx, slow, nil); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v; want timed out", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("the probe waited for the backgrounded child")
	}
}

func TestEveryAdapterIsInTheCatalog(t *testing.T) {
	// The inventory lists adapter harnesses even when absent; that relies on
	// each shipped adapter having a catalog entry.
	for _, a := range []string{"antigravity", "claude-code", "codex", "goose", "hermes", "kiro-cli"} {
		if _, ok := harnesscatalog.ByAdapter(a); !ok {
			t.Errorf("adapter %s has no catalog entry", a)
		}
	}
}

// The UI reads copies and harnesses as arrays: never null on the wire.
func TestEncodesEmptyListsAsArrays(t *testing.T) {
	newDevice(t)
	inv := NewScanner(Options{Probe: newProbe(nil).probe}).Scan(context.Background())
	data, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"copies":null`) || strings.Contains(string(data), `"harnesses":null`) {
		t.Errorf("null list in %s", data)
	}
}

func TestIdentifyUsesTheCacheAndPrunesNothing(t *testing.T) {
	d := newDevice(t)
	codex := d.install(filepath.Join(d.path1, "codex"))
	goose := d.install(filepath.Join(d.path1, "goose"))
	p := newProbe(map[string]string{codex: "codex-cli 0.172.0", goose: " 1.45.0"})
	ctx := context.Background()
	NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Scan(ctx)
	before := p.total()

	id, ok := NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Identify(ctx, "codex")
	if !ok || id.Harness != "codex" || id.Path != codex || id.Version != "0.172.0" {
		t.Fatalf("Identify = %+v, %v", id, ok)
	}
	if p.total() != before {
		t.Errorf("Identify probed a cached binary")
	}
	// goose's cache entry survives Identify's save.
	NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Identify(ctx, "goose")
	if p.total() != before {
		t.Errorf("Identify pruned another harness's cache entry")
	}
	if _, ok := NewScanner(Options{Probe: p.probe}).Identify(ctx, "fake"); ok {
		t.Error("Identify answered for a provider with no catalog entry")
	}
}

func TestIdentifyProbesANewBinary(t *testing.T) {
	d := newDevice(t)
	codex := d.install(filepath.Join(d.path1, "codex"))
	p := newProbe(map[string]string{codex: "codex-cli 0.173.0"})
	id, ok := NewScanner(Options{MadsHome: d.madsHome, Probe: p.probe}).Identify(context.Background(), "codex")
	if !ok || id.Version != "0.173.0" || p.total() != 1 {
		t.Errorf("Identify = %+v, %v after %d probes", id, ok, p.total())
	}
}
