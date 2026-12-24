package footprintdata_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/pkg/footprintdata"
)

func TestFromRecords(t *testing.T) {
	ws := []contracts.Workspace{{Repos: []contracts.WorkspaceRepo{{Path: "/r/mads", Primary: true}, {Path: "relative/ignored"}}}}
	sessions := []contracts.Session{
		{ID: "s1", Name: "one", Provider: "claude", ProviderRef: "ref-1", Activity: contracts.SessionActive, Dir: "/r/mads", Cwd: "/home/.mads/session-worktrees/s1", WorktreeDir: "/home/.mads/session-worktrees/s1", WorktreeBranch: "mads/session/s1"},
		{ID: "s2", Name: "two", Activity: contracts.SessionInactive, Dir: "/r/goose/"},
	}
	delegates := []contracts.Delegate{
		{SessionID: "s1", WorktreePath: "/r/mads/.claude/worktrees/agent-1", Branch: "worktree-agent-1"},
		{SessionID: "s1"}, // no worktree: not a hint
	}
	in := footprintdata.FromRecords(ws, sessions, delegates, "/home/.mads")

	wantRepos := []string{"/r/mads", "/home/.mads/session-worktrees/s1", "/r/goose", "/r/mads/.claude/worktrees/agent-1"}
	if !reflect.DeepEqual(in.Repos, wantRepos) {
		t.Errorf("repos = %v, want %v", in.Repos, wantRepos)
	}
	wantSessions := []footprint.SessionHint{
		{ID: "s1", Name: "one", Provider: "claude", ProviderRef: "ref-1", Active: true, Dirs: []string{"/r/mads", "/home/.mads/session-worktrees/s1", "/home/.mads/session-worktrees/s1"}, Branch: "mads/session/s1"},
		{ID: "s2", Name: "two", Dirs: []string{"/r/goose/"}},
	}
	if !reflect.DeepEqual(in.Sessions, wantSessions) {
		t.Errorf("sessions = %+v, want %+v", in.Sessions, wantSessions)
	}
	if len(in.Delegates) != 1 || in.Delegates[0].Branch != "worktree-agent-1" {
		t.Errorf("delegates = %+v", in.Delegates)
	}
	if in.MadsHome != "/home/.mads" || in.Landed != nil {
		t.Errorf("madshome %q, landed %v", in.MadsHome, in.Landed)
	}
}

type src struct {
	failSessions bool
	repo         string
}

func (s src) Workspaces(context.Context) ([]contracts.Workspace, error) {
	return []contracts.Workspace{{Repos: []contracts.WorkspaceRepo{{Path: s.workspacesAt()}}}}, nil
}

func (s src) workspacesAt() string {
	if s.repo != "" {
		return s.repo
	}
	return "/r/a"
}

func (s src) Sessions(context.Context, string) ([]contracts.Session, error) {
	if s.failSessions {
		return nil, errors.New("boom")
	}
	return []contracts.Session{{ID: "s", Dir: "/r/b"}}, nil
}

func (src) Delegates(context.Context, contracts.DelegateState) ([]contracts.Delegate, error) {
	return nil, nil
}

func TestGatherDegradesPerListing(t *testing.T) {
	in, notes := footprintdata.Gather(context.Background(), src{}, "")
	if len(notes) != 0 || !reflect.DeepEqual(in.Repos, []string{"/r/a", "/r/b"}) {
		t.Errorf("gather = %v, notes %q", in.Repos, notes)
	}
	in, notes = footprintdata.Gather(context.Background(), src{failSessions: true}, "")
	if len(notes) != 1 || !reflect.DeepEqual(in.Repos, []string{"/r/a"}) {
		t.Errorf("gather with failing sessions = %v, notes %q; want the workspace repo and one note", in.Repos, notes)
	}
}

type ledgerSrc struct {
	src
	asked []string
}

func (l *ledgerSrc) FolderOwners(_ context.Context, folders []string) ([]contracts.FolderOwner, error) {
	l.asked = folders
	return []contracts.FolderOwner{{Folder: folders[0], SessionName: "Gone", Rows: 4}}, nil
}

func TestGatherFetchesFolderOwnersForWorktrees(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	wt := filepath.Join(root, "repo-wt")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "i"},
		{"-C", repo, "worktree", "add", "-q", "-b", "side", wt},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	l := &ledgerSrc{src: src{repo: repo}}
	in, notes := footprintdata.Gather(context.Background(), l, "")
	if len(notes) != 0 {
		t.Errorf("notes = %v", notes)
	}
	if !reflect.DeepEqual(l.asked, []string{repo, wt}) {
		t.Errorf("asked %v, want [%s %s]", l.asked, repo, wt)
	}
	if fo := in.FolderOwners[repo]; fo.SessionID != "" || fo.SessionName != "Gone" || fo.Rows != 4 {
		t.Errorf("FolderOwners = %+v", in.FolderOwners)
	}
	// A source without the ledger leaves FolderOwners nil.
	if in, _ := footprintdata.Gather(context.Background(), src{}, ""); in.FolderOwners != nil {
		t.Errorf("FolderOwners = %v without a ledger source", in.FolderOwners)
	}
}

type keepSrc struct {
	src
	err error
}

func (k keepSrc) FootprintKeeps(context.Context, string) ([]contracts.FootprintKeep, error) {
	if k.err != nil {
		return nil, k.err
	}
	return []contracts.FootprintKeep{{Repo: "/r/a", BagKey: "b"}}, nil
}

func TestGatherReadsKeeps(t *testing.T) {
	in, notes := footprintdata.Gather(context.Background(), keepSrc{}, "")
	if len(notes) != 0 || len(in.Keeps) != 1 || in.Keeps[0].BagKey != "b" {
		t.Errorf("keeps = %+v, notes %q", in.Keeps, notes)
	}
	in, notes = footprintdata.Gather(context.Background(), keepSrc{err: errors.New("down")}, "")
	if len(notes) != 1 || len(in.Keeps) != 0 {
		t.Errorf("failing keeps: %+v, notes %q", in.Keeps, notes)
	}
	if in, _ := footprintdata.Gather(context.Background(), src{}, ""); in.Keeps != nil {
		t.Errorf("Keeps = %v without a keep source", in.Keeps)
	}
}

func TestResumeStates(t *testing.T) {
	exp := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	snap := contracts.Footprint{Repos: []contracts.FootprintRepo{{Items: []contracts.FootprintItem{
		{Owner: contracts.FootprintOwner{SessionID: "asleep"}},
		{Owner: contracts.FootprintOwner{SessionID: "asleep"}}, // asked once
		{Owner: contracts.FootprintOwner{SessionID: "running"}},
		{Owner: contracts.FootprintOwner{SessionID: "noref"}},
		{Owner: contracts.FootprintOwner{SessionID: "broken"}},
		{Owner: contracts.FootprintOwner{}},
	}}}}
	in := footprint.Inputs{Sessions: []footprint.SessionHint{
		{ID: "asleep", Provider: "claude", ProviderRef: "r1"},
		{ID: "running", Active: true, Provider: "claude", ProviderRef: "r2"},
		{ID: "noref", Provider: "claude"},
		{ID: "broken", Provider: "claude", ProviderRef: "r3"},
	}}
	var asked []string
	fn := func(_ context.Context, name, ref string) (footprint.ResumeState, error) {
		asked = append(asked, name+"/"+ref)
		if ref == "r3" {
			return footprint.ResumeState{}, errors.New("bad call")
		}
		return footprint.ResumeState{Status: footprint.ResumeExpired, ExpiresAt: &exp}, nil
	}
	footprintdata.ResumeStates(context.Background(), snap, &in, nil)
	if in.ResumeStates != nil {
		t.Errorf("nil func filled %v", in.ResumeStates)
	}
	footprintdata.ResumeStates(context.Background(), snap, &in, fn)
	if !reflect.DeepEqual(asked, []string{"claude/r1", "claude/r3"}) {
		t.Errorf("asked %v: only sleeping sessions with a handle, once each", asked)
	}
	if st, ok := in.ResumeStates["asleep"]; !ok || st.Status != footprint.ResumeExpired || st.ExpiresAt == nil {
		t.Errorf("states = %+v", in.ResumeStates)
	}
	if _, ok := in.ResumeStates["broken"]; ok {
		t.Error("a failed check left an entry")
	}
}

type commitSrc struct {
	src
	asked []string
	fail  bool
}

func (c *commitSrc) CommitOwners(_ context.Context, hashes []string) ([]contracts.CommitOwner, error) {
	c.asked = hashes
	if c.fail {
		return nil, errors.New("boom")
	}
	return []contracts.CommitOwner{{Hash: hashes[0], SessionID: "s9", SessionName: "Recorder"}}, nil
}

func TestGatherFetchesCommitOwnersForBranchTips(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "i"},
		{"-C", repo, "branch", "side"}, // same tip as main: asked once
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "two"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	c := &commitSrc{src: src{repo: repo}}
	in, notes := footprintdata.Gather(context.Background(), c, "")
	if len(notes) != 0 || len(c.asked) != 2 {
		t.Fatalf("notes %v, asked %v: want both branch tips", notes, c.asked)
	}
	if co := in.CommitOwners[c.asked[0]]; co.SessionID != "s9" || co.SessionName != "Recorder" {
		t.Errorf("CommitOwners = %+v", in.CommitOwners)
	}
	// A failing lookup degrades to a note.
	c = &commitSrc{src: src{repo: repo}, fail: true}
	in, notes = footprintdata.Gather(context.Background(), c, "")
	if len(notes) != 1 || len(in.CommitOwners) != 0 {
		t.Errorf("failing source: notes %v owners %v", notes, in.CommitOwners)
	}
	// A source without commit records leaves CommitOwners nil.
	if in, _ := footprintdata.Gather(context.Background(), src{}, ""); in.CommitOwners != nil {
		t.Errorf("CommitOwners = %v without a commit source", in.CommitOwners)
	}
}
