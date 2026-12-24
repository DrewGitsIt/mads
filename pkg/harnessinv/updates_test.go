package harnessinv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
)

func TestUpdatePlanPerChannel(t *testing.T) {
	d := newDevice(t)
	goose := d.install(".local/bin/goose") // the goose installer's copy
	// The hermes installer's launchers in ~/.local/bin link into its
	// checkout under ~/.hermes, which is what marks the channel.
	for _, name := range []string{"hermes-acp", "hermes"} {
		target := d.install(filepath.Join(".hermes", "hermes-agent", "bin", name))
		if err := os.MkdirAll(filepath.Join(d.home, ".local", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(d.home, ".local", "bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	hermes := filepath.Join(d.home, ".local", "bin", "hermes-acp")
	codex := d.install(filepath.Join(d.path1, "codex")) // channel unknown: codex's "*"
	inv := NewScanner(Options{Probe: newProbe(nil).probe}).Scan(context.Background())

	if g := find(t, inv, "goose"); g.Update == nil || strings.Join(g.Update.Argv, " ") != goose+" update" {
		t.Errorf("goose plan = %+v; want %s update", g.Update, goose)
	}
	if h := find(t, inv, "hermes"); h.Update == nil || strings.Join(h.Update.Argv, " ") != filepath.Join(filepath.Dir(hermes), "hermes")+" update" {
		t.Errorf("hermes plan = %+v; want the sibling hermes update", h.Update)
	}
	if c := find(t, inv, "codex"); c.Update == nil || strings.Join(c.Update.Argv, " ") != codex+" update" {
		t.Errorf("codex plan = %+v", c.Update)
	}
	if k := find(t, inv, "kiro-cli"); k.Update != nil {
		t.Errorf("kiro with nothing installed has a plan: %+v", k.Update)
	}
}

func TestUpdatePlanNeverRunsGooseUpdateOnDesktopOrUnknownCopies(t *testing.T) {
	goose, _ := harnesscatalog.ByID("goose")
	if p := planFor(goose, Copy{Path: "/usr/lib/goose/resources/bin/goose", Channel: "goose-desktop"}); p == nil || p.Manual == "" || len(p.Argv) != 0 {
		t.Errorf("desktop plan = %+v; want a note, no command", p)
	}
	if p := planFor(goose, Copy{Path: "/opt/x/goose"}); p == nil || p.Manual != unknownChannelNote {
		t.Errorf("unknown channel plan = %+v; want the generic note", p)
	}
	t.Setenv("PATH", t.TempDir()) // no brew
	if p := planFor(goose, Copy{Path: "/x/goose", Channel: "homebrew"}); p == nil || len(p.Argv) != 0 || !strings.Contains(p.Manual, "brew upgrade block-goose-cli") {
		t.Errorf("homebrew without brew = %+v; want the command spelled out", p)
	}
}

func latestServer(t *testing.T, hits *atomic.Int32, npmVersion string, fail *atomic.Bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail != nil && fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch {
		case r.URL.EscapedPath() == "/@openai%2Fcodex/latest":
			_, _ = fmt.Fprintf(w, `{"version":%q}`, npmVersion)
		case r.URL.Path == "/repos/aaif-goose/goose/releases":
			_, _ = fmt.Fprint(w, `[{"tag_name":"stable","prerelease":false},{"tag_name":"v1.62.0-rc1","prerelease":true},
				{"tag_name":"v1.61.1","prerelease":false},{"tag_name":"v1.9.9","prerelease":false},{"tag_name":"v1.70.0","draft":true}]`)
		case r.URL.Path == "/repos/NousResearch/hermes-agent/releases":
			_, _ = fmt.Fprint(w, `[{"tag_name":"canary.20261201-v0.23.5","prerelease":true},{"tag_name":"v0.23.6","prerelease":false}]`)
		case r.URL.Path == "/cask/kiro-cli.json":
			_, _ = fmt.Fprint(w, `{"token":"kiro-cli","version":"3.14.0,77"}`)
		case r.URL.Path == "/formula/block-goose-cli.json":
			_, _ = fmt.Fprint(w, `{"name":"block-goose-cli","versions":{"stable":"1.60.0","head":"HEAD"}}`)
		case r.URL.EscapedPath() == "/@anthropic-ai%2Fclaude-code/latest":
			_, _ = fmt.Fprint(w, `{"version":"2.1.357"}`)
		case r.URL.EscapedPath() == "/@anthropic-ai%2Fclaude-code/stable", r.URL.Path == "/cask/claude-code.json":
			_, _ = fmt.Fprint(w, `{"version":"2.1.352"}`)
		case r.URL.Path == "/cask/claude-code@latest.json":
			_, _ = fmt.Fprint(w, `{"version":"2.1.356"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestFromNPMAndGitHub(t *testing.T) {
	t.Setenv(binlocate.EnvAgentBinDir, "")
	var hits atomic.Int32
	var fail atomic.Bool
	srv := latestServer(t, &hits, "0.173.0", &fail)
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	l := NewLatestChecker(LatestOptions{NPMBase: srv.URL, GitHubBase: srv.URL, BrewBase: srv.URL, Now: func() time.Time { return now }})
	var entries []harnesscatalog.Harness
	for _, id := range []string{"codex", "goose", "hermes", "kiro-cli"} {
		e, _ := harnesscatalog.ByID(id)
		entries = append(entries, e)
	}
	got := l.Check(context.Background(), entries, false)
	if got["codex"].Version != "0.173.0" || got["goose"].Version != "1.61.1" || got["hermes"].Version != "0.23.6" {
		t.Fatalf("latest = %+v", got)
	}
	if k := got["kiro-cli"]; k.Version != "" || k.Tracks["homebrew"].Version != "3.14.0" {
		t.Errorf("kiro = %+v; want only Homebrew's version", k)
	}
	if v := got["goose"].Tracks["homebrew"].Version; v != "1.60.0" {
		t.Errorf("goose in Homebrew = %q", v)
	}

	first := hits.Load()
	l.Check(context.Background(), entries, false)
	if hits.Load() != first {
		t.Error("a check within the hour went to the network")
	}

	// An hour later the source is down: the last good answer stays, with the error.
	now = now.Add(2 * time.Hour)
	fail.Store(true)
	got = l.Check(context.Background(), entries, false)
	if got["codex"].Version != "0.173.0" || got["codex"].Error == "" {
		t.Errorf("failed refresh = %+v; want the last good version and the error", got["codex"])
	}
	fail.Store(false)
	if got := l.Check(context.Background(), entries, true); got["codex"].Error != "" {
		t.Errorf("forced refresh = %+v", got["codex"])
	}
}

func TestLatestIsOffInHermeticRuns(t *testing.T) {
	var hits atomic.Int32
	srv := latestServer(t, &hits, "0.173.0", nil)
	t.Setenv(binlocate.EnvAgentBinDir, t.TempDir())
	e, _ := harnesscatalog.ByID("codex")
	got := NewLatestChecker(LatestOptions{NPMBase: srv.URL, GitHubBase: srv.URL, BrewBase: srv.URL}).Check(context.Background(), []harnesscatalog.Harness{e}, true)
	if hits.Load() != 0 || got["codex"].Version != "" {
		t.Errorf("hermetic run reached the network (%d hits): %+v", hits.Load(), got)
	}
}

// selfUpdating writes a stand-in that prints version, and on `update`
// rewrites itself to print next: a harness updating itself in place.
func selfUpdating(t *testing.T, path, version, next string, pause string) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = update ]; then
  %s
  echo "updating to %s"
  printf '#!/bin/sh\necho "codex-cli %s"\n' > "$0.new" && /bin/chmod +x "$0.new" && /bin/mv "$0.new" "$0"
  exit 0
fi
echo "codex-cli %s"
`, pause, next, next, version)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func waitJob(t *testing.T, svc *Service, id string) UpdateJob {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := svc.UpdateStatus(id); ok && j.State != UpdateRunning {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("update didn't finish")
	return UpdateJob{}
}

func TestExplicitUpdateRunsTheChannelCommandAndRecordsTheChange(t *testing.T) {
	d := newDevice(t)
	codex := filepath.Join(d.path1, "codex")
	selfUpdating(t, codex, "0.173.0", "0.174.0", "")
	svc := NewService(d.madsHome, Options{})
	rec := &recorder{}
	svc.OnChange = rec.on
	ctx := context.Background()
	svc.Inventory(ctx) // baseline

	job, err := svc.StartUpdate(ctx, "codex")
	if err != nil || job.State != UpdateRunning || job.FromVersion != "0.173.0" || strings.Join(job.Argv, " ") != codex+" update" {
		t.Fatalf("StartUpdate = %+v, %v", job, err)
	}
	done := waitJob(t, svc, "codex")
	if done.State != UpdateSucceeded || done.ToVersion != "0.174.0" || !strings.Contains(done.Output, "updating to 0.174.0") {
		t.Fatalf("job = %+v", done)
	}
	changes := rec.take()
	if len(changes) != 1 || changes[0].Change != contracts.HarnessUpdated || changes[0].Version != "0.174.0" {
		t.Errorf("changes = %+v; want one update to 0.174.0", changes)
	}
}

func TestOneUpdateAtATimeAndOnlyWithACommand(t *testing.T) {
	d := newDevice(t)
	codex := filepath.Join(d.path1, "codex")
	selfUpdating(t, codex, "0.173.0", "0.174.0", "/bin/sleep 1")
	svc := NewService(d.madsHome, Options{})
	ctx := context.Background()
	if _, err := svc.StartUpdate(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartUpdate(ctx, "codex"); !errors.Is(err, ErrUpdateRunning) {
		t.Errorf("second update while running: err = %v", err)
	}
	waitJob(t, svc, "codex")
	if _, err := svc.StartUpdate(ctx, "kiro-cli"); !errors.Is(err, ErrNoUpdateCommand) {
		t.Errorf("kiro with nothing installed: err = %v", err)
	}
	if _, err := svc.StartUpdate(ctx, "nope"); !errors.Is(err, ErrUnknownHarness) {
		t.Errorf("unknown harness: err = %v", err)
	}
}

func TestFailedUpdateKeepsOutput(t *testing.T) {
	d := newDevice(t)
	codex := filepath.Join(d.path1, "codex")
	if err := os.WriteFile(codex, []byte("#!/bin/sh\n[ \"$1\" = update ] && { echo 'npm ERR! EACCES' >&2; exit 1; }\necho 'codex-cli 0.173.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(d.madsHome, Options{})
	if _, err := svc.StartUpdate(context.Background(), "codex"); err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, svc, "codex")
	if j.State != UpdateFailed || !strings.Contains(j.Output, "EACCES") || j.ToVersion != "0.173.0" {
		t.Errorf("job = %+v", j)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.2", 1}, {"0.173.0", "0.173.0", 0}, {"0.171.0-alpha.13", "0.171.0", 0},
		{"2.1.322", "2.1.334", -1}, {"1.2", "1.2.0", 0},
	} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%s, %s) = %d; want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestCancelUpdateStopsItAndNotifies(t *testing.T) {
	d := newDevice(t)
	codex := filepath.Join(d.path1, "codex")
	selfUpdating(t, codex, "0.173.0", "0.174.0", "/bin/sleep 30")
	svc := NewService(d.madsHome, Options{})
	done := make(chan UpdateJob, 1)
	if _, err := svc.StartUpdateNotify(context.Background(), "codex", func(j UpdateJob) { done <- j }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !svc.CancelUpdate("codex") {
		t.Fatal("CancelUpdate found nothing running")
	}
	select {
	case j := <-done:
		if j.State != UpdateFailed || j.Error != "cancelled" || j.ToVersion != "0.173.0" {
			t.Errorf("cancelled job = %+v", j)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled update didn't end")
	}
	if svc.CancelUpdate("codex") {
		t.Error("CancelUpdate after the end found something running")
	}
}

func TestLatestURLOverrideWorksInHermeticRuns(t *testing.T) {
	var hits atomic.Int32
	srv := latestServer(t, &hits, "0.173.0", nil)
	t.Setenv(binlocate.EnvAgentBinDir, t.TempDir())
	t.Setenv(EnvLatestURL, srv.URL)
	e, _ := harnesscatalog.ByID("codex")
	got := NewLatestChecker(LatestOptions{}).Check(context.Background(), []harnesscatalog.Harness{e}, true)
	if got["codex"].Version != "0.173.0" {
		t.Errorf("with %s set: %+v", EnvLatestURL, got)
	}
}

// brewDevice is a Homebrew prefix holding cask's claude at 2.1.322, linked
// from bin as brew links it, and a brew that upgrades it the way the real
// one does: relink to the new version, delete the old.
func brewDevice(t *testing.T, cask string) (d *device, claude, brew string) {
	t.Helper()
	d = newDevice(t)
	prefix := filepath.Join(d.home, "homebrew")
	room := filepath.Join(prefix, "Caskroom", cask)
	old := d.install(filepath.Join(room, "2.1.322", "claude"))
	// `claude update` on a Homebrew copy: advice, exit 0, nothing installed.
	if err := os.WriteFile(old, []byte("#!/bin/sh\n[ \"$1\" = update ] && { echo 'Claude is managed by Homebrew.'; exit 0; }\necho '2.1.322 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	claude = filepath.Join(prefix, "bin", "claude")
	brew = d.install(filepath.Join(prefix, "bin", "brew"))
	if err := os.Symlink(old, claude); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
[ "$*" = "upgrade --cask %[2]s" ] || { echo "unexpected: $*" >&2; exit 1; }
/bin/mkdir -p %[1]s/2.1.352
printf '#!/bin/sh\necho "2.1.352 (Claude Code)"\n' > %[1]s/2.1.352/claude
/bin/chmod +x %[1]s/2.1.352/claude
/bin/ln -sfn %[1]s/2.1.352/claude %[3]s
/bin/rm -r %[1]s/2.1.322
`, room, cask, claude)
	if err := os.WriteFile(brew, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(claude))
	return d, claude, brew
}

func TestHomebrewClaudeUpdatesThroughBrew(t *testing.T) {
	for cask, track := range map[string]string{"claude-code": "homebrew", "claude-code@latest": "homebrew-latest"} {
		t.Run(cask, func(t *testing.T) {
			d, _, brew := brewDevice(t, cask)
			// The cask decides the channel; the setting is for other installs.
			writeClaudeSettings(t, d, `{"autoUpdatesChannel":"stable"}`)
			svc := NewService(d.madsHome, Options{})
			ctx := context.Background()
			u := find(t, svc.Inventory(ctx), "claude-code").Update
			if u == nil || strings.Join(u.Argv, " ") != brew+" upgrade --cask "+cask || u.Track != track || !u.RemovesOld {
				t.Fatalf("plan = %+v", u)
			}
			if _, err := svc.StartUpdate(ctx, "claude-code"); err != nil {
				t.Fatal(err)
			}
			if j := waitJob(t, svc, "claude-code"); j.State != UpdateSucceeded || j.FromVersion != "2.1.322" || j.ToVersion != "2.1.352" {
				t.Errorf("job = %+v", j)
			}
		})
	}
}

func writeClaudeSettings(t *testing.T, d *device, body string) {
	t.Helper()
	dir := filepath.Join(d.home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeFollowsItsReleaseChannelSetting(t *testing.T) {
	d := newDevice(t)
	claude := d.install(".local/bin/claude")
	for body, want := range map[string]string{
		`{"autoUpdatesChannel":"stable"}`: "stable", `{"autoUpdatesChannel":"latest"}`: "",
		`{"autoUpdatesChannel":7}`: "", `not json`: "", `{}`: "",
	} {
		writeClaudeSettings(t, d, body)
		u := find(t, NewScanner(Options{Probe: newProbe(nil).probe}).Scan(context.Background()), "claude-code").Update
		if u == nil || u.Track != want || u.RemovesOld || strings.Join(u.Argv, " ") != claude+" update" {
			t.Errorf("settings %s: plan = %+v; want track %q", body, u, want)
		}
	}
}

func TestLatestPerTrack(t *testing.T) {
	t.Setenv(binlocate.EnvAgentBinDir, "")
	var hits atomic.Int32
	srv := latestServer(t, &hits, "0", nil)
	e, _ := harnesscatalog.ByID("claude-code")
	got := NewLatestChecker(LatestOptions{NPMBase: srv.URL, GitHubBase: srv.URL, BrewBase: srv.URL}).Check(context.Background(), []harnesscatalog.Harness{e}, false)["claude-code"]
	if got.Version != "2.1.357" || got.Tracks["stable"].Version != "2.1.352" || got.Tracks["homebrew"].Version != "2.1.352" || got.Tracks["homebrew-latest"].Version != "2.1.356" {
		t.Errorf("latest = %+v", got)
	}
}
