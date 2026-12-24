package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/services/data/datatest"
)

func TestParseFootprintArgs(t *testing.T) {
	cases := []struct {
		args []string
		want footprintArgs
	}{
		{nil, footprintArgs{Data: "http://localhost:17374"}},
		{[]string{"--json", "a", "--fetch", "b"}, footprintArgs{JSON: true, Fetch: true, Data: "http://localhost:17374", Paths: []string{"a", "b"}}},
		{[]string{"-data", "http://x", "."}, footprintArgs{Data: "http://x", Paths: []string{"."}}},
	}
	for _, c := range cases {
		got, err := parseFootprintArgs(c.args, io.Discard)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v = %+v, want %+v", c.args, got, c.want)
		}
	}
	if _, err := parseFootprintArgs([]string{"--cleanup"}, io.Discard); err == nil {
		t.Error("an unknown flag parsed")
	}
}

type cliFakeScanner struct {
	mu      sync.Mutex
	in      footprint.Inputs
	fetched []string
	snap    contracts.Footprint
}

func (f *cliFakeScanner) Scan(_ context.Context, in footprint.Inputs) contracts.Footprint {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.in = in
	return f.snap
}

func (f *cliFakeScanner) ResolveRepos(_ context.Context, paths []string) []string { return paths }

func (f *cliFakeScanner) Fetch(_ context.Context, repo string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetched = append(f.fetched, repo)
	if strings.HasSuffix(repo, "offline") {
		return errors.New("no network")
	}
	return nil
}

type cliSource struct{ down bool }

func (s cliSource) Workspaces(context.Context) ([]contracts.Workspace, error) {
	if s.down {
		return nil, errors.New("connection refused")
	}
	return []contracts.Workspace{{Repos: []contracts.WorkspaceRepo{{Path: "/r/ws"}}}}, nil
}

func (s cliSource) Sessions(context.Context, string) ([]contracts.Session, error) {
	return []contracts.Session{{ID: "s1", Name: "one", Activity: contracts.SessionActive, Dir: "/r/sess"}}, nil
}

func (cliSource) Delegates(context.Context, contracts.DelegateState) ([]contracts.Delegate, error) {
	return nil, nil
}

func TestFootprintInputs(t *testing.T) {
	ctx := context.Background()
	// Data Service up, no paths: its repos and sessions.
	in, notes := footprintInputs(ctx, cliSource{}, nil, "/cwd", "/h")
	if !reflect.DeepEqual(in.Repos, []string{"/r/ws", "/r/sess"}) || len(in.Sessions) != 1 || len(notes) != 0 {
		t.Errorf("up, no paths: repos %v sessions %d notes %q", in.Repos, len(in.Sessions), notes)
	}
	// Paths win over its repo list, keeping its sessions; relative to cwd.
	in, _ = footprintInputs(ctx, cliSource{}, []string{"sub", "/abs"}, "/cwd", "/h")
	if !reflect.DeepEqual(in.Repos, []string{"/cwd/sub", "/abs"}) || len(in.Sessions) != 1 {
		t.Errorf("up, paths: repos %v sessions %d", in.Repos, len(in.Sessions))
	}
	// Down: the current directory, with a note.
	in, notes = footprintInputs(ctx, cliSource{down: true}, nil, "/cwd", "/h")
	if !reflect.DeepEqual(in.Repos, []string{"/cwd"}) || len(in.Sessions) != 0 || len(notes) != 1 || in.MadsHome != "/h" {
		t.Errorf("down: repos %v sessions %d notes %q", in.Repos, len(in.Sessions), notes)
	}
}

func cliSnapshot() contracts.Footprint {
	return contracts.Footprint{
		Totals: contracts.FootprintTotals{Safe: contracts.FootprintTotal{Bytes: 1_500_000_000, Items: 1, Folders: 1}},
		Repos: []contracts.FootprintRepo{
			{Path: "/r/mads", Name: "mads", Items: []contracts.FootprintItem{
				{Branch: "ios-port", Safety: contracts.SafetyKeep, Reasons: []string{contracts.ReasonUncommitted}, Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictNotInMain}, Folder: &contracts.FootprintFolder{Bytes: 2048}},
				{Branch: "old", Safety: contracts.SafetySafe, Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictInMain}, Folder: &contracts.FootprintFolder{Bytes: 1_500_000_000}},
				{Branch: "wip", Safety: contracts.SafetySafe, Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictKept, KeptBy: "ios-port"}},
			}},
			{Path: "/r/offline", Name: "offline", Error: "not a git repository"},
		},
	}
}

func TestRunFootprintFetches(t *testing.T) {
	sc := &cliFakeScanner{snap: cliSnapshot()}
	snap := runFootprint(context.Background(), footprintArgs{Fetch: true, Paths: []string{"/r/mads", "/r/offline"}}, nil, sc, "/cwd", "/h")
	if len(sc.fetched) != 2 {
		t.Errorf("fetched %v, want both repos", sc.fetched)
	}
	if snap.Repos[1].Central.FetchError != "no network" || len(snap.Notes) != 1 || !strings.Contains(snap.Notes[0], "offline") {
		t.Errorf("fetch error %q, notes %q", snap.Repos[1].Central.FetchError, snap.Notes)
	}
	// Without --fetch nothing is fetched.
	sc = &cliFakeScanner{snap: cliSnapshot()}
	runFootprint(context.Background(), footprintArgs{Paths: []string{"/r/mads"}}, nil, sc, "/cwd", "/h")
	if len(sc.fetched) != 0 {
		t.Errorf("fetched %v without --fetch", sc.fetched)
	}
}

func TestPrintFootprintTable(t *testing.T) {
	var buf bytes.Buffer
	if err := printFootprint(&buf, cliSnapshot(), false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{
		"safe to clean up 1.5 GB (1) · look first 0 B (0) · keep 0 B (0)",
		"",
		"REPO     BRANCH    SAFETY              VERDICT               SIZE",
		"mads     old       safe                in main               1.5 GB",
		"mads     wip       safe                kept by ios-port      -",
		"mads     ios-port  keep (uncommitted)  not in main           2.0 kB",
		"offline  -         error               not a git repository  -",
	}
	if len(lines) != len(want) {
		t.Fatalf("output:\n%s", out)
	}
	for i := range want {
		if strings.TrimRight(lines[i], " ") != want[i] {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestPrintFootprintJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := printFootprint(&buf, cliSnapshot(), true); err != nil {
		t.Fatal(err)
	}
	var got contracts.Footprint
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("--json output doesn't parse: %v\n%s", err, buf.String())
	}
	if len(got.Repos) != 2 || got.Repos[0].Items[1].Branch != "old" {
		t.Errorf("round trip = %+v", got)
	}
}

func gitCLI(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// The plan on a real fixture repo: a landed branch nobody made is an in-main
// nobody-claims card (never t2), an old unmerged
// one with no owner is a nobody-claims card, a fresh one is absent.
func TestFootprintPlanOnFixtureRepo(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "fix")
	longAgo := []string{"GIT_COMMITTER_DATE=2020-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z"}
	gitCLI(t, root, nil, "init", "-q", repo)
	gitCLI(t, repo, longAgo, "commit", "-q", "--allow-empty", "-m", "init")
	gitCLI(t, repo, longAgo, "branch", "landed")
	gitCLI(t, repo, longAgo, "checkout", "-q", "-b", "old-work")
	if err := os.WriteFile(filepath.Join(repo, "w.txt"), []byte("w\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCLI(t, repo, longAgo, "add", "w.txt")
	gitCLI(t, repo, longAgo, "commit", "-q", "-m", "work")
	gitCLI(t, repo, longAgo, "checkout", "-q", "main")
	gitCLI(t, repo, nil, "branch", "fresh")

	a := footprintArgs{Paths: []string{repo}}
	plan := runFootprintPlan(context.Background(), a, nil, realFootprintScanner{sc: footprint.NewScanner()}, root, filepath.Join(root, "home"))
	got := map[string]contracts.FootprintBag{}
	for _, b := range plan.Bags {
		got[b.Key] = b
	}
	// In main but nobody made it (a bookmark): asked about, never removed.
	if b := got["landed"]; b.Tier != contracts.TierCard || b.Action != "" || !b.Card.InMain || b.Card.Kind != contracts.CardNobodyClaims || b.Card.Primary != contracts.PrimaryCleanUp {
		t.Errorf("landed = %+v", b)
	}
	if b := got["old-work"]; b.Tier != contracts.TierCard || b.Card.Kind != contracts.CardNobodyClaims || b.Card.Ask.Reason != "No session made this" {
		t.Errorf("old-work = %+v", b)
	}
	if b := got["fresh"]; b.Tier != contracts.TierAbsent || !strings.Contains(b.AbsentReason, "age guard") {
		t.Errorf("fresh = %+v", b)
	}

	var buf bytes.Buffer
	if err := printFootprintPlan(&buf, plan, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"3 works", "t2 remove 0", "cards 2", "nobody claims 2, of those in main 1", "absent 1", "old-work", "nobody claims", "age guard"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	// Cards list first, absent last.
	if strings.Index(out, "old-work") > strings.Index(out, "fresh") || strings.Index(out, "landed") > strings.Index(out, "fresh") {
		t.Errorf("rows out of order:\n%s", out)
	}

	buf.Reset()
	if err := printFootprintPlan(&buf, plan, true); err != nil {
		t.Fatal(err)
	}
	var back contracts.FootprintPlan
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil || len(back.Bags) != 3 {
		t.Errorf("--json: %v, %d bags", err, len(back.Bags))
	}
}

// Behind the local front door the CLI's client carries the install token; a
// client without it is refused, which is an error, not "unreachable".
func TestFootprintAuthenticatesAndReportsRefusal(t *testing.T) {
	g := datatest.StartGuarded(t)
	t.Setenv("MADS_HOME", g.Home)
	ctx := context.Background()

	if err := footprintAccess(ctx, dataClient(g.URL, "user")); err != nil {
		t.Fatalf("with the install token: %v", err)
	}
	in, notes := footprintInputs(ctx, dataClient(g.URL, "user"), []string{"/r"}, "/cwd", "/h")
	if len(notes) != 0 || in.MadsHome != "/h" {
		t.Errorf("authenticated inputs: notes %q", notes)
	}

	bare := dataclient.New(g.URL, "user")
	err := footprintAccess(ctx, bare)
	if err == nil || !errors.Is(err, errDataRefused) || !strings.Contains(err.Error(), "install token") {
		t.Fatalf("tokenless access = %v, want the refusal", err)
	}
	_, notes = footprintInputs(ctx, bare, []string{"/r"}, "/cwd", "/h")
	if len(notes) != 1 || !strings.Contains(notes[0], "refused") || strings.Contains(notes[0], "not reachable") {
		t.Errorf("tokenless notes = %q, want a refusal, not unreachable", notes)
	}
	// Down is still just a note, never an error.
	if err := footprintAccess(ctx, cliSource{down: true}); err != nil {
		t.Errorf("unreachable service: %v", err)
	}
}
