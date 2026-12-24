package contracts

import "time"

// Footprint is GET /footprint: every repo's branches, worktree folders and
// in-repo test output, with a verdict on whether the work is in the repo's
// central branch and what the user can safely clean up
// (docs/FOOTPRINT-DESIGN.md). The Router serves it from pkg/footprint; the
// UI never re-derives verdicts or safety.
type Footprint struct {
	Repos []FootprintRepo `json:"repos"`
	// Totals sums Items (not checkouts) by safety.
	Totals FootprintTotals `json:"totals"`
	// ScannedAt is when this snapshot was computed; zero before the first
	// scan finishes.
	ScannedAt time.Time `json:"scanned_at"`
	// Scanning is true while a refresh (fetch + scan) is running. A
	// footprint.updated event follows when it finishes.
	Scanning bool `json:"scanning"`
	// Notes are honest caveats ("2 repos couldn't be read", "fetch failed
	// for goose-trace"), shown as a quiet line.
	Notes []string `json:"notes,omitempty"`
}

// FootprintTotals is bytes and item counts per safety class.
type FootprintTotals struct {
	Safe   FootprintTotal `json:"safe"`
	Review FootprintTotal `json:"review"`
	Keep   FootprintTotal `json:"keep"`
	// Checkout is the repos' main folders: never removed, shown for scale.
	Checkout FootprintTotal `json:"checkout"`
}

// FootprintTotal is one safety class's sum.
type FootprintTotal struct {
	Bytes int64 `json:"bytes"`
	// Items counts branches; Folders counts the ones with a worktree folder.
	Items   int `json:"items"`
	Folders int `json:"folders"`
}

// FootprintRepo is one repository, identified by its main folder.
type FootprintRepo struct {
	// Path is the repo's main folder (the primary worktree), absolute. The
	// key the compare/cleanup endpoints take.
	Path string `json:"path"`
	// Name is the folder's base name, for display.
	Name    string           `json:"name"`
	Central FootprintCentral `json:"central"`
	// CheckedOut is the branch checked out in the main folder ("" when
	// detached).
	CheckedOut string `json:"checked_out,omitempty"`
	// Items are the repo's local branches, minus the central branch's
	// local counterpart, each with its folder if it has one. The checked
	// out branch of the main folder is an item with safety "checkout".
	Items []FootprintItem `json:"items"`
	// History is the repo-level frame the History view draws.
	History FootprintRepoHistory `json:"history"`
	// Shallow marks a shallow clone: verdicts beyond ancestry are unreliable
	// there, so its items are never safe unless their tip is in central.
	Shallow bool `json:"shallow,omitempty"`
	// Error is set when the repo couldn't be scanned; Items is then empty.
	Error string `json:"error,omitempty"`
}

// Central-branch sources for FootprintCentral.Source.
const (
	CentralOriginHead = "origin_head" // refs/remotes/origin/HEAD
	CentralGuessed    = "guessed"     // a remote, but no origin/HEAD: local main/master
	CentralLocalOnly  = "local_only"  // no remote at all
)

// FootprintCentral is the branch "in main" is measured against.
type FootprintCentral struct {
	// Ref is what verdicts compare against: "origin/main", or "main" when
	// guessed / local only.
	Ref string `json:"ref"`
	// Local is the local counterpart ("main"), never an item.
	Local  string `json:"local"`
	Source string `json:"source"`
	// SHA is Ref's tip when scanned (what the T3 check cache keys on).
	SHA string `json:"sha,omitempty"`
	// Ahead/Behind are the local counterpart vs Ref (unpushed / to pull);
	// zero when Ref is local.
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
	// FetchedAt is the mtime of FETCH_HEAD, nil when never fetched.
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	// FetchError is the last fetch's failure, if it failed.
	FetchError string `json:"fetch_error,omitempty"`
}

// FootprintRepoHistory frames the History view's tree for one repo.
type FootprintRepoHistory struct {
	// MainStart is the central branch's root commit time.
	MainStart time.Time `json:"main_start"`
	// BeforeRewrite is set when some branches share no history with the
	// central branch (it was rewritten): the span of the old trunk those
	// branches share. Items hanging off it have History.Host
	// HostBeforeRewrite.
	BeforeRewrite *FootprintSpan `json:"before_rewrite,omitempty"`
}

// FootprintSpan is a time range.
type FootprintSpan struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// Safety classes, in display order (FootprintItem.Safety).
const (
	SafetySafe     = "safe"     // work kept elsewhere; folder clean; nothing live
	SafetyReview   = "review"   // "Look first": diverged, or kept only by a review branch
	SafetyKeep     = "keep"     // uncommitted, locked, live, or unlanded-and-applies
	SafetyCheckout = "checkout" // checked out in the repo's main folder; never removed
)

// Keep/review reasons (FootprintItem.Reasons).
const (
	ReasonUncommitted  = "uncommitted"    // folder has uncommitted changes
	ReasonLocked       = "locked"         // `git worktree lock`ed
	ReasonLiveSession  = "live_session"   // an active mads session works in the folder
	ReasonLiveProcess  = "live_process"   // a process has its cwd inside the folder
	ReasonUnlanded     = "unlanded"       // not in central, and merging would change it cleanly
	ReasonKeptByReview = "kept_by_review" // kept only by a branch that needs a look
	ReasonDiverged     = "diverged"       // merging conflicts with central
	ReasonTooNew       = "too_new"        // moved within the minimum-age guard (24h)
	ReasonShallow      = "shallow"        // shallow clone: content verdicts are unreliable
)

// FootprintItem is one local branch, with its worktree folder if it has one.
type FootprintItem struct {
	// ID is stable across scans: "<repo path>#<branch>". Cleanup takes IDs.
	ID      string    `json:"id"`
	Branch  string    `json:"branch"`
	Tip     string    `json:"tip"` // full SHA
	TipAt   time.Time `json:"tip_at"`
	Subject string    `json:"subject"` // tip commit's first line
	// MovedAt is when the branch last moved: the newest reflog entry of
	// refs/heads/<branch>, else its worktree admin dir's mtime, else the
	// tip's commit time. The minimum-age guard measures from here.
	MovedAt time.Time `json:"moved_at"`
	// Folder is nil for a branch without a worktree.
	Folder  *FootprintFolder `json:"folder,omitempty"`
	Owner   FootprintOwner   `json:"owner"`
	Verdict FootprintVerdict `json:"verdict"`
	// Bookmark marks a branch nobody committed to: its reflog holds only the
	// creation entry. Its tip belongs to whoever made that commit, not to
	// whoever made the branch.
	Bookmark bool   `json:"bookmark,omitempty"`
	Safety   string `json:"safety"`
	// Reasons explain keep/review (Reason* consts), most important first.
	Reasons []string `json:"reasons,omitempty"`
	// Artifacts are logs and test output inside Folder (none without one).
	Artifacts []FootprintArtifact `json:"artifacts,omitempty"`
	History   FootprintHistory    `json:"history"`
}

// FootprintFolder is a branch's worktree folder.
type FootprintFolder struct {
	Path string `json:"path"` // absolute
	// Primary marks the repo's main folder (the checkout). Its Bytes exclude
	// nested linked worktrees (e.g. .claude/worktrees/*).
	Primary bool `json:"primary,omitempty"`
	// Bytes is the folder's size on disk; RebuildableBytes the part in
	// rebuildable dirs (node_modules, build, …). -1 while not yet measured.
	Bytes            int64 `json:"bytes"`
	RebuildableBytes int64 `json:"rebuildable_bytes"`
	// LastWriteAt is the newest modification time of any file or directory
	// in the folder outside .git and node_modules (nil when not measured).
	// Per-folder liveness and the plan's "untouched N days" read it.
	LastWriteAt *time.Time `json:"last_write_at,omitempty"`
	// Dirty counts `git status --porcelain` lines (untracked included,
	// ignored excluded).
	Dirty int `json:"dirty"`
	// DirtyFingerprint identifies that uncommitted state (footprint.
	// UncommittedFingerprint: statuses plus file contents); set when Dirty
	// is > 0, "" when it couldn't be read.
	DirtyFingerprint string `json:"dirty_fingerprint,omitempty"`
	Locked           bool   `json:"locked,omitempty"`
	// Missing marks a registered worktree whose folder is gone
	// ("prunable"); cleanup prunes it.
	Missing bool `json:"missing,omitempty"`
}

// Owner kinds (FootprintOwner.Kind).
const (
	OwnerSession  = "session"  // a mads session's folder (isolated or in place)
	OwnerTask     = "task"     // a pipeline task's worktree
	OwnerSubagent = "subagent" // a harness subagent worktree (.claude/worktrees, .worktrees/subagent-*)
	OwnerUnknown  = "unknown"  // a folder mads didn't make
	OwnerNone     = "none"     // a branch without a folder
)

// FootprintOwner is who made the item, as far as mads knows.
type FootprintOwner struct {
	Kind        string `json:"kind"`
	SessionID   string `json:"session_id,omitempty"`
	SessionName string `json:"session_name,omitempty"`
	// Active is whether that session is running now.
	Active bool `json:"active,omitempty"`
	// Deleted marks a session owner whose session no longer exists: the
	// touch ledger still names it (SessionName), SessionID is empty.
	Deleted bool `json:"deleted,omitempty"`
	// TracedBy says how mads knows who made it (Traced* consts); empty when
	// it doesn't, or for a branch without a folder it never heard of.
	TracedBy string `json:"traced_by,omitempty"`
}

// How an owner was traced (FootprintOwner.TracedBy), in the order the
// sources are tried.
const (
	TracedHint        = "hint"         // a session's dir/branch, a subagent, a mads worktree path
	TracedLedger      = "ledger"       // the touch ledger's dominant session for the folder
	TracedCommit      = "commit"       // the branch's tip commit was recorded under a session
	TracedHarnessName = "harness_name" // a harness-made branch name (worktree-agent-*, mads/session/<id>, mads/<task>)
)

// Verdict kinds (FootprintVerdict.Kind).
const (
	VerdictInMain     = "in_main"     // ancestor of central, or landed by mads
	VerdictEquivalent = "equivalent"  // same patches / merging adds nothing
	VerdictKept       = "kept"        // contained in another local branch (KeptBy)
	VerdictDiverged   = "diverged"    // merging conflicts with central
	VerdictNotInMain  = "not_in_main" // merging would cleanly change central
	VerdictUnknown    = "unknown"     // can't tell (shallow clone): never claims in or not in main
)

// Verdict check ids, in ladder order (FootprintCheck.ID).
const (
	CheckAncestor  = "ancestor"
	CheckLanded    = "landed"
	CheckPatchID   = "patch_id"
	CheckSquash    = "squash"
	CheckMergeTree = "merge_tree"
	CheckContained = "contained"
)

// FootprintChecks is the ladder order; Verdict.Checks always lists all six.
var FootprintChecks = []string{CheckAncestor, CheckLanded, CheckPatchID, CheckSquash, CheckMergeTree, CheckContained}

// FootprintVerdict is whether the branch's work is in the central branch.
type FootprintVerdict struct {
	Kind string `json:"kind"`
	// Checks lists every rung, in FootprintChecks order.
	Checks []FootprintCheck `json:"checks"`
	// KeptBy is the containing branch when Kind is kept; KeptByEnd the end
	// of the kept-by chain (the branch whose safety decided this one's).
	KeptBy    string `json:"kept_by,omitempty"`
	KeptByEnd string `json:"kept_by_end,omitempty"`
	// Ahead counts commits not in central (capped at 10000).
	Ahead int `json:"ahead"`
	// Conflicts lists up to 20 conflicting paths when Kind is diverged.
	Conflicts []string `json:"conflicts,omitempty"`
}

// FootprintCheck is one rung of the verdict ladder.
type FootprintCheck struct {
	ID string `json:"id"`
	// Status: "pass", "fail", or "na" (doesn't apply / not run because an
	// earlier rung passed / input unavailable).
	Status string `json:"status"`
	// Detail is one human sentence: "no shared history: main was
	// rewritten", "conflicts in 9 files", "kept by ios-port".
	Detail string `json:"detail,omitempty"`
}

// Check statuses.
const (
	CheckPass = "pass"
	CheckFail = "fail"
	CheckNA   = "na"
)

// Artifact kinds (FootprintArtifact.Kind).
const (
	ArtifactLog        = "log"         // *.log
	ArtifactTestOutput = "test_output" // test-results/, playwright-report/, coverage/, …
)

// FootprintArtifact is one ignored log / test-output path inside a folder.
type FootprintArtifact struct {
	Path  string `json:"path"` // relative to the folder
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
}

// Hosts for FootprintHistory.Host besides a branch name.
const (
	HostCentral       = ""                // lives on the central branch
	HostBeforeRewrite = "@before_rewrite" // lives on the trunk from before a rewrite
)

// FootprintHistory places the item in its repo's family tree.
type FootprintHistory struct {
	// Host is the branch this one lives on (merged into, or forked from):
	// a branch name, HostCentral, or HostBeforeRewrite.
	Host string `json:"host"`
	// ForkAt is where it left the host (commit time of the fork point).
	ForkAt time.Time `json:"fork_at"`
	// RejoinAt is when it was merged back into the host (nil when not).
	RejoinAt *time.Time `json:"rejoin_at,omitempty"`
	// FastForward marks a branch whose commits are on the host's own
	// first-parent line (drawn as a dot on the host).
	FastForward bool `json:"fast_forward,omitempty"`
	// SameAs is another branch at the same commit (drawn as one node).
	SameAs string `json:"same_as,omitempty"`
}

// FootprintCompare is GET /footprint/compare: two branches of one repo.
// Counts exclude commits already in the central branch.
type FootprintCompare struct {
	A      string `json:"a"`
	B      string `json:"b"`
	OnlyA  int    `json:"only_a"`
	OnlyB  int    `json:"only_b"`
	Shared int    `json:"shared"`
	// MergeBase is their merge base ("" when they share no history);
	// PartAt its commit time.
	MergeBase string     `json:"merge_base,omitempty"`
	PartAt    *time.Time `json:"part_at,omitempty"`
}

// Cleanup modes (FootprintCleanupRequest.Mode).
const (
	CleanupRemove            = "remove"             // archive tip, remove folder, delete branch
	CleanupClearArtifacts    = "clear_artifacts"    // delete in-folder logs / test output
	CleanupClearRebuildables = "clear_rebuildables" // delete node_modules, build, … in a non-checkout folder
)

// FootprintCleanupRequest is POST /footprint/cleanup and /cleanup/plan.
type FootprintCleanupRequest struct {
	Mode  string   `json:"mode"`
	Items []string `json:"items"` // FootprintItem.ID
	// ConfirmReview must be true to remove review ("Look first") items.
	ConfirmReview bool `json:"confirm_review,omitempty"`
	// DiscardUncommitted lets a remove take a folder whose only blocker is
	// uncommitted files (a Needs you card that warned "Clean up discards
	// them"). The tip is still archived; the uncommitted files are deleted
	// for good (never snapshotted). Every other refusal (live session or
	// process, lock, checkout, a moved tip, nested repo) still applies.
	DiscardUncommitted bool `json:"discard_uncommitted,omitempty"`
	// UncommittedFingerprints names what the user saw: item ID to the
	// FootprintFolder.DirtyFingerprint of its folder when the card was drawn.
	// DiscardUncommitted only discards a folder whose uncommitted state still
	// matches; new or changed files since (by the user or an agent) skip the
	// item ("changed since you looked: new uncommitted changes"), and so does
	// a folder with no fingerprint here.
	UncommittedFingerprints map[string]string `json:"uncommitted_fingerprints,omitempty"`
}

// FootprintCleanupPlan is what a cleanup would do, re-verified against a
// fresh scan: the confirmation dialog's wording comes from here.
type FootprintCleanupPlan struct {
	Mode    string                 `json:"mode"`
	Actions []FootprintCleanupStep `json:"actions"`
	Skipped []FootprintSkip        `json:"skipped"`
	// Bytes is what the actions free.
	Bytes   int64 `json:"bytes"`
	Folders int   `json:"folders"`
	// Branches counts branches deleted (each archived first).
	Branches int `json:"branches"`
	// Discards counts commits that will no longer be on any branch
	// (review items); still kept in the archive ref.
	Discards int `json:"discards"`
	// DiscardsUncommitted counts uncommitted files that will be deleted for
	// good (not in the archive); only with DiscardUncommitted.
	DiscardsUncommitted int `json:"discards_uncommitted,omitempty"`
	// Dependents names branches being removed that other, kept branches
	// don't need — and kept-by chains this cleanup relies on ("kept by
	// c1-acp-keys ×35"), for the dialog's callout.
	Dependents []FootprintDependent `json:"dependents,omitempty"`
	Repos      int                  `json:"repos"`
}

// FootprintCleanupStep is one item's planned (or performed) action.
type FootprintCleanupStep struct {
	ID     string `json:"id"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Folder is removed / cleared ("" for a branch without one).
	Folder string `json:"folder,omitempty"`
	// Paths are the artifact / rebuildable paths cleared (relative).
	Paths []string `json:"paths,omitempty"`
	Bytes int64    `json:"bytes"`
	// ArchiveRef is where the tip is (or will be) saved, for remove.
	ArchiveRef string `json:"archive_ref,omitempty"`
	Safety     string `json:"safety"`
	// DiscardsUncommitted is how many uncommitted files this step deletes
	// for good (not archived); set only with DiscardUncommitted.
	DiscardsUncommitted int `json:"discards_uncommitted,omitempty"`
}

// FootprintDependent is a kept-by relationship the cleanup relies on.
type FootprintDependent struct {
	Keeper string `json:"keeper"` // the branch that keeps them
	Count  int    `json:"count"`
}

// FootprintSkip is an item the cleanup won't touch, and why.
type FootprintSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"` // human sentence
}

// FootprintCleanupResult is what POST /footprint/cleanup did.
type FootprintCleanupResult struct {
	Done    []FootprintCleanupStep `json:"done"`
	Skipped []FootprintSkip        `json:"skipped"`
	Bytes   int64                  `json:"bytes"`
}

// FootprintArchived is one archived branch tip (refs/mads/archive/…).
type FootprintArchived struct {
	Repo       string    `json:"repo"` // main folder path
	Branch     string    `json:"branch"`
	Ref        string    `json:"ref"`
	Tip        string    `json:"tip"`
	Subject    string    `json:"subject"`
	ArchivedAt time.Time `json:"archived_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// FootprintArchiveRetention is how long archived tips are kept.
const FootprintArchiveRetention = 30 * 24 * time.Hour

// FootprintArchivePrefix is the ref namespace archived tips live under.
const FootprintArchivePrefix = "refs/mads/archive/"
