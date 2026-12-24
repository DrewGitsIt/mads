package footprint

import (
	"path/filepath"
	"strings"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// owners attributes a repo's folders to whoever made them, from the hints
// the Router passes in (sessions, delegates) and mads' own path layout.
type owners struct {
	madsHome  string
	sessions  []SessionHint
	byID      map[string]*SessionHint
	delegates []DelegateHint
	// home maps each session (index into sessions) to the repo folder its
	// dirs live in: the deepest folder containing one of them, so a session
	// working in .claude/worktrees/x of the main folder owns x, not main.
	home map[string][]int
	// ledger is Inputs.FolderOwners: the touch ledger's dominant session
	// per folder, the last resort before "unknown".
	ledger map[string]FolderOwner
	// commits is Inputs.CommitOwners: the session that recorded each commit.
	commits map[string]CommitOwner
}

// newOwners prepares hints for one repo whose folders are given.
func newOwners(in Inputs, folders []string) *owners {
	o := &owners{byID: map[string]*SessionHint{}, home: map[string][]int{}}
	if in.MadsHome != "" {
		o.madsHome = canonPath(in.MadsHome)
	}
	o.ledger = in.FolderOwners
	o.commits = in.CommitOwners
	o.sessions = in.Sessions
	for i := range o.sessions {
		if o.sessions[i].ID != "" {
			o.byID[o.sessions[i].ID] = &o.sessions[i]
		}
		seen := map[string]bool{}
		for _, d := range o.sessions[i].Dirs {
			if d == "" {
				continue
			}
			if f := deepestContaining(folders, canonPath(d)); f != "" && !seen[f] {
				seen[f] = true
				o.home[f] = append(o.home[f], i)
			}
		}
	}
	for _, d := range in.Delegates {
		if d.WorktreePath != "" {
			d.WorktreePath = canonPath(d.WorktreePath)
		}
		o.delegates = append(o.delegates, d)
	}
	return o
}

// within reports whether p is dir or inside it.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func deepestContaining(folders []string, p string) string {
	best := ""
	for _, f := range folders {
		if within(p, f) && len(f) > len(best) {
			best = f
		}
	}
	return best
}

// homeSession is the session working in folder, preferring an active one.
func (o *owners) homeSession(folder string) *SessionHint {
	var pick *SessionHint
	for _, i := range o.home[folder] {
		s := &o.sessions[i]
		if pick == nil || (s.Active && !pick.Active) {
			pick = s
		}
	}
	return pick
}

func (o *owners) session(kind, id string) contracts.FootprintOwner {
	ow := contracts.FootprintOwner{Kind: kind, SessionID: id}
	if s := o.byID[id]; s != nil {
		ow.SessionName, ow.Active = s.Name, s.Active
	}
	return ow
}

// madsDir is <MadsHome>/<sub>, or "" without a MadsHome.
func (o *owners) madsDir(sub string) string {
	if o.madsHome == "" {
		return ""
	}
	return filepath.Join(o.madsHome, sub)
}

// subPath splits p's path below dir into elements; nil when p isn't
// strictly inside dir.
func subPath(p, dir string) []string {
	if dir == "" || !within(p, dir) || p == dir {
		return nil
	}
	return strings.Split(p[len(dir)+1:], string(filepath.Separator))
}

// isHarnessWorktree reports a harness subagent's folder: Claude Code puts
// them in .claude/worktrees/<name>, Hermes in .worktrees/subagent-<id>.
func isHarnessWorktree(p string) bool {
	slashed := filepath.ToSlash(p)
	return strings.Contains(slashed, "/.claude/worktrees/") || strings.Contains(slashed, "/.worktrees/subagent-")
}

// Branch names the harnesses give their own branches.
const (
	harnessAgentPrefix   = "worktree-agent-" // Claude Code subagent worktrees
	madsSessionBranchPre = "mads/session/"   // sessionwt.BranchPrefix
	madsTaskBranchPre    = "mads/tsk_"       // pipeline task worktrees: mads/<task id>
)

// tag returns ow marked as traced by how.
func tag(ow contracts.FootprintOwner, how string) contracts.FootprintOwner {
	ow.TracedBy = how
	return ow
}

// harnessNamed traces a branch by the name a harness gave it: a Claude Code
// subagent's worktree-agent-*, a session's mads/session/<id>, a task's
// mads/<task id>. The session behind a subagent or task name is not known.
func (o *owners) harnessNamed(branch string) (contracts.FootprintOwner, bool) {
	switch {
	case strings.HasPrefix(branch, harnessAgentPrefix) && len(branch) > len(harnessAgentPrefix):
		return tag(contracts.FootprintOwner{Kind: contracts.OwnerSubagent}, contracts.TracedHarnessName), true
	case strings.HasPrefix(branch, madsSessionBranchPre) && len(branch) > len(madsSessionBranchPre):
		return tag(o.session(contracts.OwnerSession, branch[len(madsSessionBranchPre):]), contracts.TracedHarnessName), true
	case strings.HasPrefix(branch, madsTaskBranchPre) && !strings.Contains(branch[len("mads/"):], "/"):
		return tag(contracts.FootprintOwner{Kind: contracts.OwnerTask}, contracts.TracedHarnessName), true
	}
	return contracts.FootprintOwner{}, false
}

// owner says who made the item, and whether a live mads session works in its
// folder (folder is nil for a branch without one). Sources, in order, the
// first that knows wins:
//
//  1. hints (hint): the session / delegate / mads worktree layout of its folder, or a session's worktree branch;
//  2. the touch ledger (ledger): the dominant session for its folder;
//  3. commit records (commit): the branch's TIP commit was recorded under a
//     session. Only the tip: for work already in main, the branch's other
//     commits are indistinguishable from main's own history;
//  4. harness branch names (harness_name): worktree-agent-*,
//     mads/session/<id>, mads/<task id>.
//
// Anything else is unknown (a branch without a folder: none).
func (o *owners) owner(folder *contracts.FootprintFolder, branch, tip string) (contracts.FootprintOwner, bool) {
	live := false
	if folder != nil {
		if ow, l, ok := o.folderOwner(folder, branch); ok {
			return ow, l
		}
		live = o.liveHome(folder)
	}
	if ow, ok := o.commitOwner(tip); ok {
		return ow, live || ow.Active
	}
	if ow, ok := o.harnessNamed(branch); ok {
		return ow, live || ow.Active
	}
	if folder == nil {
		return contracts.FootprintOwner{Kind: contracts.OwnerNone}, false
	}
	return contracts.FootprintOwner{Kind: contracts.OwnerUnknown}, live
}

// commitOwner traces tip through the commit records.
func (o *owners) commitOwner(tip string) (contracts.FootprintOwner, bool) {
	c, ok := o.commits[tip]
	if tip == "" || !ok || (c.SessionID == "" && c.SessionName == "") {
		return contracts.FootprintOwner{}, false
	}
	ow := contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: c.SessionID,
		SessionName: c.SessionName, Deleted: c.SessionID == "", TracedBy: contracts.TracedCommit}
	if s := o.byID[c.SessionID]; s != nil {
		ow.SessionName, ow.Active = s.Name, s.Active
	}
	return ow, true
}

// liveHome: a live session works in folder.
func (o *owners) liveHome(folder *contracts.FootprintFolder) bool {
	h := o.homeSession(folder.Path)
	return h != nil && h.Active
}

// folderOwner is sources 1 and 2: what the folder and the hints say. ok is
// false when they don't name anyone (unless the folder is a harness
// subagent's, which is a kind of answer by itself).
func (o *owners) folderOwner(folder *contracts.FootprintFolder, branch string) (ow contracts.FootprintOwner, live, ok bool) {
	p := folder.Path
	home := o.homeSession(p)
	if home != nil && home.Active {
		live = true
	}
	hint := func(ow contracts.FootprintOwner) (contracts.FootprintOwner, bool, bool) {
		if ow.SessionID != "" {
			ow.TracedBy = contracts.TracedHint
		}
		return ow, live, true
	}

	for _, d := range o.delegates {
		if d.WorktreePath != "" && d.WorktreePath == p {
			return hint(o.session(contracts.OwnerSubagent, d.SessionID))
		}
	}
	if parts := subPath(p, o.madsDir("worktrees")); len(parts) >= 2 {
		return hint(o.session(contracts.OwnerTask, parts[0]))
	}
	if parts := subPath(p, o.madsDir("session-worktrees")); len(parts) >= 1 {
		ow := o.session(contracts.OwnerSession, parts[0])
		ow.TracedBy = contracts.TracedHint
		return ow, live || ow.Active, true
	}
	if isHarnessWorktree(p) && !folder.Primary {
		for _, d := range o.delegates {
			if d.Branch != "" && d.Branch == branch {
				return hint(o.session(contracts.OwnerSubagent, d.SessionID))
			}
		}
		ow := contracts.FootprintOwner{Kind: contracts.OwnerSubagent}
		if home != nil {
			ow.SessionID, ow.SessionName, ow.Active = home.ID, home.Name, home.Active
			ow.TracedBy = contracts.TracedHint
		} else if strings.HasPrefix(branch, harnessAgentPrefix) {
			ow.TracedBy = contracts.TracedHarnessName
		}
		return ow, live, true
	}
	if home != nil {
		return tag(contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: home.ID, SessionName: home.Name, Active: home.Active}, contracts.TracedHint), live, true
	}
	for i := range o.sessions {
		if s := &o.sessions[i]; s.Branch != "" && s.Branch == branch {
			return tag(contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: s.ID, SessionName: s.Name, Active: s.Active}, contracts.TracedHint), live, true
		}
	}
	if lo, found := o.ledger[p]; found && (lo.SessionID != "" || lo.SessionName != "") {
		// An empty ledger SessionID is a deleted session (its rows kept the
		// name). A set one is taken at its word even if the session list
		// didn't include it, so a failed listing never reads as "deleted".
		ow := contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: lo.SessionID,
			SessionName: lo.SessionName, Deleted: lo.SessionID == "", TracedBy: contracts.TracedLedger}
		if s := o.byID[lo.SessionID]; s != nil {
			ow.SessionName, ow.Active = s.Name, s.Active
		}
		return ow, live || ow.Active, true
	}
	return contracts.FootprintOwner{}, live, false
}
