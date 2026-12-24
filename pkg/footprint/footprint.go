package footprint

import (
	"context"
	"errors"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// ErrNotImplemented marks skeleton functions not yet filled in.
var ErrNotImplemented = errors.New("footprint: not implemented")

// DefaultMinAge is the minimum-age guard: a branch that moved more recently
// than this is never safe (a branch fresh off main looks merged).
const DefaultMinAge = 24 * time.Hour

// Inputs is everything the scan needs that isn't in the repos themselves.
// The Router fills it from the data service; the CLI from the data service
// when reachable, else just the repo list.
type Inputs struct {
	// Repos are paths anywhere inside repos (main folders, linked
	// worktrees, subdirectories). Scan resolves each to its main folder via
	// --git-common-dir and de-duplicates.
	Repos     []string
	Sessions  []SessionHint
	Delegates []DelegateHint
	// MadsHome is $MADS_HOME (default ~/.mads): folders under
	// <MadsHome>/session-worktrees/<session> are session worktrees and
	// <MadsHome>/worktrees/<session>/<task> pipeline task worktrees.
	MadsHome string
	// Landed holds branch tip SHAs mads recorded as landed (Land /
	// merge.completed). Nil means "unavailable" (the landed check reports
	// na), not "none landed".
	Landed map[string]bool
	// FolderOwners maps a folder (canonical absolute path) to the session
	// the touch ledger names as its dominant toucher. It is consulted only
	// when the hints above don't identify an owner. Nil means unavailable.
	FolderOwners map[string]FolderOwner
	// CommitOwners maps a commit hash to the session that recorded it (the
	// Data Service's commit records). The scan looks up each branch's tip.
	// Nil means unavailable.
	CommitOwners map[string]CommitOwner
	// MinAge is the minimum-age guard: an item that would be safe but moved
	// within MinAge is kept (reason too_new). 0 means DefaultMinAge; a
	// negative value turns the guard off.
	MinAge time.Duration
	// Keeps are the user's Keep decisions (the Data Service's, P5). BuildPlan
	// suppresses a card whose work has one that isn't stale. Nil: none.
	Keeps []contracts.FootprintKeep
	// Checks are the T3 job's cached content checks (the Data Service's, P8).
	// BuildPlan applies the ones still fresh for a bag's tips and central
	// (name, and an in_main card's answer). Nil: none.
	Checks []contracts.FootprintBagCheck
	// ResumeStates maps a session ID to whether its conversation can still
	// resume (P3, provider-agnostic: see ResumeState). BuildPlan reads it
	// for Ask the session. A session without an entry counts as available.
	ResumeStates map[string]ResumeState
	// Now is the clock (tests pin it); nil means time.Now.
	Now func() time.Time
}

// FolderOwner is the ledger's dominant session for a folder. An empty
// SessionID means the session was deleted; SessionName is what its rows kept.
type FolderOwner struct {
	SessionID   string
	SessionName string
	Rows        int
	LastAt      time.Time
}

// CommitOwner is the session that recorded a commit. An empty SessionID
// means the session was deleted; SessionName is what the record kept.
type CommitOwner struct {
	SessionID   string
	SessionName string
}

// SessionHint is one mads session, for ownership and liveness.
type SessionHint struct {
	ID     string
	Name   string
	Active bool
	// Dirs are the session's dir, cwd and worktree_dir (any may be empty).
	Dirs []string
	// Branch is its worktree branch (mads/session/<id>), if isolated.
	Branch string
	// Provider and ProviderRef name its harness conversation, for the
	// resume check (footprintdata.ResumeStates). Either may be empty.
	Provider    string
	ProviderRef string
}

// DelegateHint is one subagent record (contracts.Delegate) with a worktree.
type DelegateHint struct {
	SessionID    string
	WorktreePath string
	Branch       string
}

// Scanner runs scans and keeps the caches that make a rescan cheap:
// verdicts keyed by (repo, branch tip, central tip) and folder sizes with a
// short TTL. Safe for concurrent use. The zero value is not ready; use
// NewScanner.
type Scanner struct {
	impl *scanner
}

// NewScanner returns a Scanner with empty caches.
func NewScanner() *Scanner { return &Scanner{impl: newScanner()} }

// Scan resolves in.Repos and scans each (in parallel, bounded), returning a
// complete snapshot with Totals filled. A repo that fails gets Error set and
// a note; it never fails the whole scan.
func (s *Scanner) Scan(ctx context.Context, in Inputs) contracts.Footprint {
	return s.impl.scan(ctx, in)
}

// ScanRepo scans one repo (its main folder path, or any path inside it).
func (s *Scanner) ScanRepo(ctx context.Context, repo string, in Inputs) contracts.FootprintRepo {
	return s.impl.scanRepo(ctx, repo, in)
}

// ResolveRepos maps paths to de-duplicated repo main folders, dropping paths
// that aren't in a git repo.
func ResolveRepos(ctx context.Context, paths []string) []string {
	return resolveRepos(ctx, paths)
}

// Fetch fetches the repo's default remote (no prompts, bounded by
// fetchTimeout). A repo without a remote returns nil.
func Fetch(ctx context.Context, repo string) error { return fetch(ctx, repo) }

// Totals sums items by safety (checkout folders under Checkout).
func Totals(repos []contracts.FootprintRepo) contracts.FootprintTotals { return totals(repos) }
