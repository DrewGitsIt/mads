package footprint

import (
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestLedgerOwnerResolution(t *testing.T) {
	folders := []string{"/r/main", "/r/led", "/r/gone", "/r/hinted", "/r/none"}
	in := Inputs{
		Sessions: []SessionHint{
			{ID: "hint", Name: "hinted", Dirs: []string{"/r/hinted"}},
			{ID: "led", Name: "ledger now", Active: true},
		},
		FolderOwners: map[string]FolderOwner{
			"/r/led":    {SessionID: "led", SessionName: "stale name", Rows: 3},
			"/r/gone":   {SessionName: "Old work", Rows: 2},
			"/r/hinted": {SessionID: "led", SessionName: "ledger", Rows: 9},
		},
	}
	ow := newOwners(in, folders)
	get := func(p string) (contracts.FootprintOwner, bool) {
		return ow.owner(&contracts.FootprintFolder{Path: p}, "b", "")
	}

	if o, live := get("/r/led"); o.Kind != contracts.OwnerSession || o.SessionID != "led" || o.SessionName != "ledger now" || !o.Active || o.Deleted || !live {
		t.Errorf("ledger live owner = %+v live %v", o, live)
	}
	if o, live := get("/r/gone"); o.Kind != contracts.OwnerSession || o.SessionID != "" || o.SessionName != "Old work" || !o.Deleted || live {
		t.Errorf("deleted owner = %+v live %v", o, live)
	}
	// Hints win over the ledger.
	if o, _ := get("/r/hinted"); o.SessionID != "hint" || o.Deleted {
		t.Errorf("hinted owner = %+v, want the hint's session", o)
	}
	if o, _ := get("/r/none"); o.Kind != contracts.OwnerUnknown {
		t.Errorf("no ledger entry = %+v, want unknown", o)
	}
	// An id the session list lacks is not called deleted (listing may have failed).
	in.FolderOwners["/r/none"] = FolderOwner{SessionID: "missing", SessionName: "X"}
	if o, _ := newOwners(in, folders).owner(&contracts.FootprintFolder{Path: "/r/none"}, "b", ""); o.SessionID != "missing" || o.Deleted {
		t.Errorf("unlisted id = %+v", o)
	}
}

func TestTraceSourcesAndOrder(t *testing.T) {
	folders := []string{"/r/main", "/r/hinted", "/r/led", "/r/plain"}
	in := Inputs{
		Sessions: []SessionHint{
			{ID: "hint", Name: "Hinted", Dirs: []string{"/r/hinted"}},
			{ID: "led", Name: "Ledgered"},
			{ID: "com", Name: "Committed now"},
		},
		FolderOwners: map[string]FolderOwner{"/r/led": {SessionID: "led", SessionName: "x"}, "/r/hinted": {SessionID: "led"}},
		CommitOwners: map[string]CommitOwner{
			"tipA": {SessionID: "com", SessionName: "stale"},
			"tipB": {SessionName: "Gone session"},
			"tipC": {SessionID: "com"},
		},
	}
	ow := newOwners(in, folders)
	f := func(p string) *contracts.FootprintFolder { return &contracts.FootprintFolder{Path: p} }
	type want struct {
		kind, by, id, name string
		deleted            bool
	}
	cases := []struct {
		label       string
		folder      *contracts.FootprintFolder
		branch, tip string
		want        want
	}{
		{"hint beats ledger, commit and name", f("/r/hinted"), "worktree-agent-1", "tipA", want{contracts.OwnerSession, contracts.TracedHint, "hint", "Hinted", false}},
		{"ledger beats commit", f("/r/led"), "b", "tipA", want{contracts.OwnerSession, contracts.TracedLedger, "led", "Ledgered", false}},
		{"commit, folder without owner", f("/r/plain"), "b", "tipA", want{contracts.OwnerSession, contracts.TracedCommit, "com", "Committed now", false}},
		{"commit beats harness name", nil, "worktree-agent-1", "tipA", want{contracts.OwnerSession, contracts.TracedCommit, "com", "Committed now", false}},
		{"commit by a deleted session", nil, "b", "tipB", want{contracts.OwnerSession, contracts.TracedCommit, "", "Gone session", true}},
		{"commit, name from record when session unlisted", nil, "b", "tipD", want{contracts.OwnerNone, "", "", "", false}},
		{"worktree-agent name", nil, "worktree-agent-a6d58b3bf15e23863", "z", want{contracts.OwnerSubagent, contracts.TracedHarnessName, "", "", false}},
		{"mads/session name", nil, "mads/session/led", "z", want{contracts.OwnerSession, contracts.TracedHarnessName, "led", "Ledgered", false}},
		{"mads/<task> name", nil, "mads/tsk_9f2c41d8a03b7e65", "z", want{contracts.OwnerTask, contracts.TracedHarnessName, "", "", false}},
		{"other mads/ branch is untraced", nil, "mads/perf", "z", want{contracts.OwnerNone, "", "", "", false}},
		{"ordinary branch with folder", f("/r/plain"), "feature", "z", want{contracts.OwnerUnknown, "", "", "", false}},
		{"ordinary branch no folder", nil, "feature", "z", want{contracts.OwnerNone, "", "", "", false}},
		{"empty tip never matches", nil, "feature", "", want{contracts.OwnerNone, "", "", "", false}},
	}
	for _, c := range cases {
		o, _ := ow.owner(c.folder, c.branch, c.tip)
		got := want{o.Kind, o.TracedBy, o.SessionID, o.SessionName, o.Deleted}
		if got != c.want {
			t.Errorf("%s: owner = %+v, want %+v", c.label, got, c.want)
		}
	}
	// An unlisted session id in a commit record is taken at its word.
	in.CommitOwners["tipE"] = CommitOwner{SessionID: "unlisted", SessionName: "Kept name"}
	if o, _ := newOwners(in, folders).owner(nil, "b", "tipE"); o.SessionID != "unlisted" || o.Deleted || o.SessionName != "Kept name" {
		t.Errorf("unlisted commit owner = %+v", o)
	}
	// A harness worktree folder for a worktree-agent branch is traced by name.
	if o, _ := ow.owner(f("/r/main/.claude/worktrees/x"), "worktree-agent-x", "z"); o.TracedBy != contracts.TracedHarnessName || o.Kind != contracts.OwnerSubagent {
		t.Errorf("harness folder owner = %+v", o)
	}
}
