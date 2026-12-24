package contracts

import (
	"strings"
	"time"
)

// SessionActivity is derived state, not a user-managed one (spec §1): active
// while the agent process runs or activity is recent, inactive otherwise.
type SessionActivity string

const (
	SessionActive   SessionActivity = "active"
	SessionInactive SessionActivity = "inactive"
)

// Isolation modes (spec §17): worktree is the default in git repos.
const (
	IsolationWorktree   = "worktree"
	IsolationCurrentDir = "current_dir"
)

// Where a session ended up running, as its "worktree" provisioning step
// reports it (SessionProvisioningPayload.Mode). In place covers asking for
// the current directory and every fallback that lands there: isolation
// switched off, an implicit folder, a folder that isn't a git repo, a
// detached HEAD, and a session that ran in place before isolation existed.
const (
	ProvisioningInPlace  = "in_place"
	ProvisioningWorktree = "worktree"
)

// SessionProvisioningPayload is the payload of SessionProvisioning: one
// Start step that finished. Only Step is always set. Rows written before
// Mode and Skipped existed carry Step alone (and Provider on
// provider_ready), and read as a worktree step and an installed hook did
// before: the zero values claim nothing.
type SessionProvisioningPayload struct {
	// Step is "worktree", "hook", "mcp_up", "agent_starting", or
	// "provider_ready", in that order.
	Step string `json:"step"`
	// Mode is set on the "worktree" step: ProvisioningInPlace or
	// ProvisioningWorktree.
	Mode string `json:"mode,omitempty"`
	// Skipped is set on the "hook" step when no commit hook was installed
	// (no folder chosen, not a git repo, another session's worktree, or
	// the install failed).
	Skipped bool `json:"skipped,omitempty"`
	// Provider is set on the "provider_ready" step.
	Provider string `json:"provider,omitempty"`
	// HarnessPath and HarnessVersion are set on "provider_ready" for a
	// provider with a harness catalog entry: the binary this session's agent
	// runs, so a later update can be told apart from what the session
	// started with (docs/HARNESS-DETECTION-DESIGN.md, version tracking).
	HarnessPath    string `json:"harness_path,omitempty"`
	HarnessVersion string `json:"harness_version,omitempty"`
}

// SessionTrust is the session's trust level (MADS-UX §3.2 Trust pill): a flat
// per-session field with no workspace-level default propagation yet.
type SessionTrust string

const (
	TrustFull SessionTrust = "full"
	// TrustAutoReview delegates the routine approvals to a reviewer inside
	// the harness — typically a smaller model judging each call — which lets
	// routine calls through and escalates only the risky or uncertain ones
	// to the user, as the same Allow/Deny card limited shows. Not every
	// harness has a reviewer: a provider declaring
	// BehaviorTrustAutoReview unsupported runs such a session as
	// TrustLimited instead, and the Router says so on the record
	// (Session.EffectiveTrust).
	TrustAutoReview SessionTrust = "auto_review"
	TrustLimited    SessionTrust = "limited"
	TrustReadOnly   SessionTrust = "read_only"
)

// SessionTrusts is the full registry, for validation and enumeration, in
// picker order: most to least permissive.
var SessionTrusts = []SessionTrust{TrustFull, TrustAutoReview, TrustLimited, TrustReadOnly}

// SessionTrustChoices is SessionTrusts as the "must be one of: …" list a
// validation message names, so no message can fall behind the registry.
func SessionTrustChoices() string {
	names := make([]string, len(SessionTrusts))
	for i, t := range SessionTrusts {
		names[i] = string(t)
	}
	return strings.Join(names, ", ")
}

// Valid reports whether t is a registered trust level.
func (t SessionTrust) Valid() bool {
	for _, v := range SessionTrusts {
		if t == v {
			return true
		}
	}
	return false
}

// SynthesisMode controls the synthesis engine's trigger sensitivity (spec §4,
// §10): off does nothing, light surfaces only high-confidence drafts, full
// surfaces everything the fast model proposes.
type SynthesisMode string

const (
	SynthesisOff   SynthesisMode = "off"
	SynthesisLight SynthesisMode = "light"
	SynthesisFull  SynthesisMode = "full"
)

// SynthesisModes is the full registry, for validation and enumeration.
var SynthesisModes = []SynthesisMode{SynthesisOff, SynthesisLight, SynthesisFull}

// Valid reports whether m is a registered synthesis mode.
func (m SynthesisMode) Valid() bool {
	for _, v := range SynthesisModes {
		if m == v {
			return true
		}
	}
	return false
}

// FastModelMode selects where Fast Model completions run (spec §11/§13):
// provider uses the user's default provider's hermetic Completer capability
// (zero-config, dormant if that provider doesn't implement one); endpoint
// uses the explicit OpenAI-compatible FastModelBaseURL; off disables Fast
// Model features entirely.
type FastModelMode string

const (
	FastModelModeProvider FastModelMode = "provider"
	FastModelModeEndpoint FastModelMode = "endpoint"
	FastModelModeOff      FastModelMode = "off"
)

// FastModelModes is the full registry, for validation and enumeration.
var FastModelModes = []FastModelMode{FastModelModeProvider, FastModelModeEndpoint, FastModelModeOff}

// Valid reports whether m is a registered Fast Model mode.
func (m FastModelMode) Valid() bool {
	for _, v := range FastModelModes {
		if m == v {
			return true
		}
	}
	return false
}

// SessionNameSource says whether Name still reflects its placeholder origin
// or has been claimed by a human: Derived is the first-line-of-the-launch-
// message placeholder (or any other auto-derived starting point) that the
// session-title job is still free to replace; User marks a name the human
// set via the header rename affordance; Generated marks the session-title
// job's own output. Only Derived is ever overwritten by that job — User and
// Generated both mean "leave this alone."
type SessionNameSource string

const (
	SessionNameSourceDerived   SessionNameSource = "derived"
	SessionNameSourceUser      SessionNameSource = "user"
	SessionNameSourceGenerated SessionNameSource = "generated"
)

// SessionTagAside marks a session the user has set aside: done with for now,
// folded out of the rail's main list. Three things bring it back: going
// looking for it; the session needing its user, which surfaces the card with
// the tag intact until the approval is handled; and the user sending it a
// message, which clears the tag outright, because that is the user revising
// the judgement rather than the rail reinterpreting it.
//
// It is the user's own judgement about a session, so unlike every other state
// the rail paints it cannot be derived from anything the session does, and it
// has to outlive a browser. That is why it lives on the record rather than in
// localStorage beside the rail's unseen set (ui/.../railUnseen.ts), which is a
// view preference and rightly stays local.
const SessionTagAside = "aside"

// IsAside reports whether the user has set this session aside.
func (s *Session) IsAside() bool {
	for _, tag := range s.Tags {
		if tag == SessionTagAside {
			return true
		}
	}
	return false
}

// SetAside adds or removes SessionTagAside, leaving every other tag alone and
// never adding a duplicate. Idempotent in both directions: the rail's control
// is a toggle, and a double click must not leave two of them on the record.
func (s *Session) SetAside(aside bool) {
	kept := make([]string, 0, len(s.Tags)+1)
	for _, tag := range s.Tags {
		if tag != SessionTagAside {
			kept = append(kept, tag)
		}
	}
	if aside {
		kept = append(kept, SessionTagAside)
	}
	if len(kept) == 0 {
		// Back to nil rather than an empty slice, so `tags` stays omitted from
		// the JSON exactly as it was before the session was ever set aside.
		s.Tags = nil
		return
	}
	s.Tags = kept
}

// Session is the workspace-of-record for one conversation-with-work (spec §1).
// Provider and Model bind at first message (spec §11.5); Summary is the
// compressed narrative regenerated on each deactivation (spec §16).
type Session struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// NameSource governs whether the session-title job may replace Name;
	// empty defaults to Derived on Create (see store.Sessions.Create).
	NameSource SessionNameSource `json:"name_source,omitempty"`
	Activity   SessionActivity   `json:"activity"`
	// Workspace references a registry Workspace by id *or* name: Create
	// canonicalises it to the id (resolveSessionDefaultsSourced), while the
	// registry lookup accepts either (dataclient.Workspace(ctx, idOrName)).
	// It is a reference, not a label — resolve it before showing it.
	Workspace string `json:"workspace,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	// Effort is the reasoning-effort level the user chose (/effort), in the
	// harness's native vocabulary; empty = the harness's default. Persisted
	// like Model: what the next cold start reads.
	Effort string `json:"effort,omitempty"`
	// Agent binds this session to a registry Agent (spec §9), the source of
	// its declared capabilities (spec §12) for capability-runtime wiring.
	// Empty means no agent binding — no capability wiring occurs.
	Agent     string `json:"agent,omitempty"`
	Isolation string `json:"isolation,omitempty"`
	// Trust is the session's trust level (MADS-UX §3.2 Trust pill) — the
	// level the user asked for.
	Trust SessionTrust `json:"trust,omitempty"`
	// EffectiveTrust is the level the session actually runs at, set only
	// when that differs from Trust: auto_review on a provider whose harness
	// has no reviewer (BehaviorTrustAutoReview unsupported) runs as limited,
	// and the UI must say so rather than downgrade silently. Derived, never
	// stored: the Router fills it from the provider's declaration on every
	// read (services/router/internal/api decorateSession), and the Data
	// Service drops whatever a write carries, so a stale value can't outlive
	// a provider that has since grown the capability.
	EffectiveTrust SessionTrust `json:"effective_trust,omitempty"`
	// WaitingUpdates counts link pushes deferred because this session was
	// asleep (digests, done signals, the orchestrate grant notice) that will
	// replay when its child next starts. Derived like EffectiveTrust: the
	// Router fills it from the Data Service's mailbox on every read and the
	// Data Service drops whatever a write carries.
	WaitingUpdates int `json:"waiting_updates,omitempty"`
	// WorktreeDir is the absolute path of this session's isolated worktree
	// (spec §17; docs/SESSION-WORKTREES-DESIGN.md D1), set at its first start
	// when Isolation is "worktree" and Dir is a git repo. Empty means the
	// session works directly in its configured directory. Like
	// WorktreeBranch and WorktreeBase, written only through the scoped
	// PATCH /sessions/{id}/worktree; a full-record PUT leaves it as it was.
	WorktreeDir string `json:"worktree_dir,omitempty"`
	// Dir is the directory the session was asked to start in — absolute,
	// "~" already expanded: the Launchpad's folder pick, else the
	// workspace's primary repo, else Config.DefaultDir (resolved by the
	// Router at create). The Session runner starts from here, isolating
	// into a worktree on top when Isolation asks for one and Dir is a git
	// repo. Empty means no directory was asked for: the runner keeps its
	// own -cwd, which is wherever the Router itself was started.
	Dir string `json:"dir,omitempty"`
	// Cwd is the absolute directory the agent actually runs in — the worktree
	// for worktree isolation, otherwise the session's configured directory.
	// Set by the Session runner at start so clients (e.g. the docked shell) can
	// open in the same context as the agent instead of guessing.
	Cwd string `json:"cwd,omitempty"`
	// WorktreeBranch is the branch backing WorktreeDir, always
	// mads/session/<id>. It lives as long as the session does; whether it
	// holds work not yet landed is UnlandedCount's to say.
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	// WorktreeBase is the branch the primary had checked out when the
	// session's worktree was created: where its branch started, what its
	// unlanded commits are counted against, and the Land target
	// (docs/SESSION-WORKTREES-DESIGN.md D1). Empty for sessions that work in
	// place.
	WorktreeBase string `json:"worktree_base,omitempty"`
	// UncommittedCount and UnlandedCount are the header state (D4): how many
	// of the session's files git still reports changed, and how many commits
	// its branch has that WorktreeBase doesn't (always 0 in place). Computed
	// by whoever just changed them — the live runner at start and turn end —
	// never per render, and written only through the scoped
	// PATCH /sessions/{id}/worktree (SessionWorktreePatch), so a full-record
	// PUT carrying an older read can't roll them back.
	UncommittedCount int `json:"uncommitted_count,omitempty"`
	UnlandedCount    int `json:"unlanded_count,omitempty"`
	// OutsideCount is how many other files are changed in an isolated
	// session's folder — off the change list, so Commit can't take them,
	// but Land refuses over them (sessionwt.CountOutside). Same writers and
	// moments as the two above; always 0 in place.
	OutsideCount int `json:"outside_count,omitempty"`
	// Repos breaks the three counts above down by repo when the session's
	// work spans more than its folder's repo, or its folder isn't one
	// (docs/COMMIT-LAND-PUSH-DESIGN.md D1): one entry per repo it has
	// uncommitted or unlanded work in, the counts above being their sums.
	// Same writers and moments. Empty when there's nothing to count.
	Repos []SessionRepo `json:"repos,omitempty"`
	// ShadowDir is the absolute base path of this session's shadow git store
	// (docs/SHADOW-GIT-DIFFS-ADR.md; services/session/shadow) — one shadow
	// git dir per touched root underneath it, plus the capture index. Set by
	// the Session runner at provisioning so the Router reads diffs from the
	// recorded location instead of guessing; empty means no shadow store
	// (shadowing disabled, or a session predating it).
	ShadowDir string `json:"shadow_dir,omitempty"`
	Summary   string `json:"summary,omitempty"`
	// ActiveTaskID is the session's current task context (spec §1) — the
	// second rung of the commit-linkage chain.
	ActiveTaskID string `json:"active_task_id,omitempty"`
	// Tags marks a session for cross-cutting classification — "retro" for a
	// retro-generated follow-up session (spec §7's retro-of-retros: selecting
	// tagged sessions, not a separate mode), "imported" for one the
	// conversation import created, and SessionTagAside below.
	Tags []string `json:"tags,omitempty"`
	// RailRank is the user's own position for this session in the rail's
	// active list: higher sits nearer the top. It shares a unit with
	// CreatedAt in Unix milliseconds, which is what the rail ranks a session
	// by while this is nil — so a session the user never moved sits where its
	// start time puts it, and a new one lands on top of the list. Set by a
	// drag (store.Sessions.SetRailRank) and by bringing a session back from
	// Done (SetAside), which puts it on top; never by a full-record PUT, which
	// carries the stored value forward the way it carries SessionTagAside.
	RailRank *float64 `json:"rail_rank,omitempty"`
	// RetroID is set when this session was created as a retro's follow-up
	// (spec §7 DPA → task flow) — the traceability link back to the analysis.
	RetroID string `json:"retro_id,omitempty"`
	// SynthesisMode controls the synthesis engine (spec §4, §10). Empty is
	// treated as SynthesisOff by the engine — no DB default needed, since
	// sessions are a JSON blob column.
	SynthesisMode SynthesisMode `json:"synthesis_mode,omitempty"`
	// ProviderRef is the provider-native session handle (provider.Session.Ref) —
	// set once, right after the provider session starts, and passed back as
	// StartOptions.Resume to reattach after a bounce. Also the transcript
	// pointer: TranscriptReader.Transcript(ctx, ref) reads by this same value.
	ProviderRef string `json:"provider_ref,omitempty"`
	// ForkOnResume marks ProviderRef as someone else's native conversation
	// (an imported transcript) that must never be appended to: the next
	// start passes it as StartOptions.Resume with Fork set, and the Runner
	// clears this in the same write that replaces ProviderRef with the fork's
	// own ref. While ProviderRef is still the original it stays set, so a
	// start that dies before the fork exists re-forks from the untouched
	// original.
	ForkOnResume bool `json:"fork_on_resume,omitempty"`
	// ImportedFrom is the provider-native id of the conversation this session
	// was imported from — set once at import and never changed. ProviderRef
	// can't answer "have I imported this already?" on its own: the first
	// wake forks, and the fork's id replaces ProviderRef, so a re-run of the
	// import would otherwise see the original id as unknown and import it
	// again. The import dedupes on both fields.
	ImportedFrom string `json:"imported_from,omitempty"`
	// RerootedFrom is the folder this session was recorded in before the
	// Runner found it gone and moved the session to the default workspace's
	// primary repo (Dir now holds the new folder, Tags carries "rerooted").
	// Kept because the history still names the old path — and a Claude fork
	// rewrites the native file's cwd, so nothing else remembers it. Empty
	// for a session that was never re-rooted.
	RerootedFrom string `json:"rerooted_from,omitempty"`
	// RerootNotePending is true from the re-root until the agent has been
	// told about it: the Runner prepends a note to the first turn it sends
	// and clears this afterwards. A wake that finds it still set (the
	// process died before the clear landed, or only terminal input arrived)
	// sends the note again — at least once, never zero.
	RerootNotePending bool `json:"reroot_note_pending,omitempty"`
	// PendingNotes are short "[mads] …" notes owed to the agent about
	// something done to its files outside its tools — a file the user moved
	// into a repo (docs/COMMIT-LAND-PUSH-DESIGN.md D4). The Runner prepends
	// them to the next turn it sends, like the re-root note, and removes the
	// ones it sent. Written only through PATCH /sessions/{id}/notes
	// (SessionNotesPatch), so a full-record PUT can't drop one.
	PendingNotes []string `json:"pending_notes,omitempty"`
	// LastUsage is the most recent turn's token accounting (provider.Usage,
	// mirrored as Usage above), persisted by the Runner on every turn end —
	// the context meter's data source at wake time, before this process has
	// seen any turn_end of its own, and the resume-compaction trigger's input
	// (services/session/internal/runner/compact.go). Nil until the session's
	// first turn ends.
	LastUsage *Usage `json:"last_usage,omitempty"`
	// UsageTotals is the running sum of every turn's usage, delegates
	// included (see its type). Runner-owned like LastTurnAt: written only by
	// the scoped AddUsage, carried forward by a full-record PUT. Nil until
	// the first turn ends.
	UsageTotals *UsageTotals `json:"usage_totals,omitempty"`
	// Billing is the harness's latest billing snapshot — mode and plan
	// rate-limit windows. Runner-owned and scoped like UsageTotals. Nil
	// means unknown, which every provider but claude-code always is.
	Billing *SessionBilling `json:"billing,omitempty"`
	// AgentState mirrors the latest SessionAgentState transition the Runner
	// appended — the same payload, written by the same scoped store call
	// that appends the event (store.Sessions.SetAgentState), so the record
	// and the stream can never disagree. It exists because an event stream
	// alone leaves a cold reader blind: a page load or an SSE reconnect
	// mid-turn would show every session idle until its next transition.
	// Nil before the session's first transition. A consumer should read it
	// as idle on an inactive session: only the live Runner clears it, so a
	// hard-killed process (the supervisor's boot sweep reconciles those to
	// inactive, services/router/internal/supervisor) leaves its last
	// working state behind.
	AgentState *AgentState `json:"agent_state,omitempty"`
	// LastTurnAt is when this session's most recent turn ended, stamped
	// beside LastUsage by the Runner on every turn end. Deliberately not
	// UpdatedAt, which renames, summary writes and activity flips all bump:
	// this is the only field that means "last response", which makes it the
	// rail's last-reply stamp and its recency sort key — one a rename
	// cannot perturb. Nil until the session's first turn ends.
	LastTurnAt *time.Time `json:"last_turn_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// SessionWorktreePatch is a scoped write of a session's isolation state:
// nil leaves a field alone, a non-nil zero value clears it. The Data Service
// applies it inside one transaction (store.Sessions.SetWorktree), so writers
// of these fields — the session runner, and later the Router and the
// pipeline child — can't drop each other's or anyone else's fields the way
// a Session-then-UpdateSession round trip can.
type SessionWorktreePatch struct {
	WorktreeDir      *string `json:"worktree_dir,omitempty"`
	WorktreeBranch   *string `json:"worktree_branch,omitempty"`
	WorktreeBase     *string `json:"worktree_base,omitempty"`
	UncommittedCount *int    `json:"uncommitted_count,omitempty"`
	UnlandedCount    *int    `json:"unlanded_count,omitempty"`
	OutsideCount     *int    `json:"outside_count,omitempty"`
	// Repos replaces Session.Repos whole; a non-nil empty slice clears it.
	Repos *[]SessionRepo `json:"repos,omitempty"`
}

// SessionNotesPatch is a scoped write of Session.PendingNotes: Add appends
// notes not already owed; Remove drops one owed copy of each.
type SessionNotesPatch struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// SessionRepo is one repo's share of a session's header counts.
type SessionRepo struct {
	// Root is the top of the repo's working tree: the session's worktree
	// when Isolated, else the checkout the work was done in.
	Root     string `json:"root"`
	Branch   string `json:"branch,omitempty"`
	Isolated bool   `json:"isolated,omitempty"`
	// Primary marks the repo of the session's own folder, the one the
	// header's one-click Commit and Land act on.
	Primary          bool `json:"primary,omitempty"`
	UncommittedCount int  `json:"uncommitted_count,omitempty"`
	UnlandedCount    int  `json:"unlanded_count,omitempty"`
	OutsideCount     int  `json:"outside_count,omitempty"`
}

// ChangeOrigin is how a file change was noticed (spec §5).
type ChangeOrigin string

const (
	// OriginToolUse: the session's agent edited the file through its tools.
	OriginToolUse ChangeOrigin = "tool_use"
	// OriginCommit: the change arrived in a commit made in session context.
	OriginCommit ChangeOrigin = "commit"
	// OriginObserved: the watcher saw it change — user edits, scripts, other
	// processes.
	OriginObserved ChangeOrigin = "observed"
)

// AttributedChange is the §5 attribution rule (decided): in an isolated
// worktree everything is session work — the worktree exists only for this
// session. Outside isolation, only what the agent verifiably did (tool use,
// session-context commits) is attributed; other observed changes are recorded
// as unattributed observations, visible but never counted as session work.
// This lives in contracts so the Data Service and the Session Service apply
// the identical rule.
func AttributedChange(isolation string, origin ChangeOrigin) bool {
	if isolation == IsolationWorktree {
		return true
	}
	return origin == OriginToolUse || origin == OriginCommit
}

// FileChange is one tracked change (spec §5).
type FileChange struct {
	ID         int64        `json:"id"`
	SessionID  string       `json:"session_id"`
	TaskID     string       `json:"task_id,omitempty"`
	Repo       string       `json:"repo,omitempty"` // multi-repo tracking hook (spec §17)
	Path       string       `json:"path"`
	Change     string       `json:"change"` // added | modified | deleted
	Origin     ChangeOrigin `json:"origin"`
	Attributed bool         `json:"attributed"`
	Actor      string       `json:"actor,omitempty"`
	Timestamp  time.Time    `json:"timestamp"`
}

// ShellFileChange is one file a session's shell command changed, found by
// comparing the folder before and after the command rather than reported by
// a file tool (POST /sessions/{id}/files/shell). It is recorded as tool use:
// the agent's own command wrote it. Since..Until is when the change could
// have happened; if another session's tools recorded the same path inside
// it, the change is skipped as contested, so two agents sharing a checkout
// don't both claim one edit.
type ShellFileChange struct {
	Repo      string    `json:"repo,omitempty"`
	Path      string    `json:"path"`
	Change    string    `json:"change"` // added | modified | deleted
	Timestamp time.Time `json:"timestamp"`
	Since     time.Time `json:"since"`
	Until     time.Time `json:"until"`
}

// ShellFileChanges is POST /sessions/{id}/files/shell's body: one scan's
// findings, recorded in a single transaction.
type ShellFileChanges struct {
	Changes []ShellFileChange `json:"changes"`
}

// ShellFileChangesResult is what POST /sessions/{id}/files/shell recorded,
// and the paths it skipped because another session claimed them.
type ShellFileChangesResult struct {
	Recorded  []FileChange `json:"recorded"`
	Contested []string     `json:"contested"`
}

// PathTouchersRequest is POST /file-changes/touchers: which sessions other
// than ExcludeSession last changed each of Paths (absolute) through their
// own tools — the Commit dialog's "changed by someone else" names.
type PathTouchersRequest struct {
	Paths          []string `json:"paths"`
	ExcludeSession string   `json:"exclude_session,omitempty"`
}

// PathToucher is the session that most recently changed Path, per its
// ledger (attributed rows only). Paths no other session changed are
// absent from the answer.
type PathToucher struct {
	Path        string `json:"path"`
	SessionID   string `json:"session_id"`
	SessionName string `json:"session_name,omitempty"`
}

// FolderOwnersRequest is POST /file-changes/folder-owners: Folders are
// absolute paths whose dominant session the touch ledger should name.
type FolderOwnersRequest struct {
	Folders []string `json:"folders"`
}

// FolderOwnersResponse is the answer: one entry per folder with attributed
// ledger rows; folders nobody touched are absent.
type FolderOwnersResponse struct {
	Owners []FolderOwner `json:"owners"`
}

// FolderOwner is the session with the most attributed ledger rows inside
// Folder. Rows inside a nested requested folder count for that deeper folder
// only. SessionID is empty when the session was deleted (its rows keep
// SessionName); LastAt is the newest of the counted rows.
type FolderOwner struct {
	Folder      string    `json:"folder"`
	SessionID   string    `json:"session_id,omitempty"`
	SessionName string    `json:"session_name,omitempty"`
	Rows        int       `json:"rows"`
	LastAt      time.Time `json:"last_at"`
}

// CommitOwnersRequest is POST /commits/owners: Hashes are full commit hashes
// whose recording session the Data Service should name.
type CommitOwnersRequest struct {
	Hashes []string `json:"hashes"`
}

// CommitOwnersResponse is the answer: one entry per recorded hash; hashes
// nobody recorded are absent.
type CommitOwnersResponse struct {
	Owners []CommitOwner `json:"owners"`
}

// CommitOwner is the session that recorded Hash. SessionID is empty when
// that session was deleted (the record kept SessionName).
type CommitOwner struct {
	Hash        string `json:"hash"`
	SessionID   string `json:"session_id,omitempty"`
	SessionName string `json:"session_name,omitempty"`
}

// How a commit got linked to a task — the §3/§5 resolution chain, in order.
const (
	LinkedViaTrailer        = "trailer"         // explicit Task: <id> trailer
	LinkedViaSessionContext = "session_context" // the session's active task
	LinkedViaHeuristic      = "heuristic"       // file-overlap candidates
)

// Commit is a recorded commit and its task linkage (spec §5). Orphan commits
// are flagged, never silently dropped — visible in file tracking and retro.
type Commit struct {
	Hash      string    `json:"hash"`
	SessionID string    `json:"session_id"`
	TaskID    string    `json:"task_id,omitempty"`
	Repo      string    `json:"repo,omitempty"`
	Message   string    `json:"message"`
	Author    string    `json:"author,omitempty"`
	LinkedVia string    `json:"linked_via,omitempty"`
	Orphan    bool      `json:"orphan,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// SetSessionModelResponse is POST /sessions/{id}/model's wire shape. Session
// is the updated record — the model is persisted whatever happens to the
// live process, so a later cold start always reads the user's choice.
//
// Queued reports what happened to the process running right now: false means
// it was cycled onto the new model immediately, true means a turn was in
// flight and the switch is parked until that turn ends (a model change never
// interrupts an agent mid-turn — see runner.SetModel). It is the UI's cue to
// say "applies when this turn finishes" rather than claiming the model
// already changed.
type SetSessionModelResponse struct {
	Session Session `json:"session"`
	Queued  bool    `json:"queued"`
	// EffortCleared is set when the new model doesn't accept the session's
	// effort level: the Router cleared Session.Effort (back to the harness
	// default) and names the level dropped here so the UI can say so.
	EffortCleared string `json:"effort_cleared,omitempty"`
}

// SetSessionEffortRequest is POST /sessions/{id}/effort's body. An empty
// Effort clears the choice (the harness's own default).
type SetSessionEffortRequest struct {
	Effort string `json:"effort"`
}

// SetSessionEffortResponse is POST /sessions/{id}/effort's wire shape, with
// Queued meaning exactly what it does on SetSessionModelResponse.
type SetSessionEffortResponse struct {
	Session Session `json:"session"`
	Queued  bool    `json:"queued"`
}

// TrustChange is the payload of SessionTrustChanged: a session's trust level
// moved From → To through POST /sessions/{id}/trust. Restarted reports what
// happened to the agent process: true means a live child was bounced and is
// already running at To; false means To applies at the next spawn — either
// nothing was running, or the bounce failed (RestartError says why, and the
// child stays down until something starts it again). The conversation draws
// this as an inline notice where it happened, which is why it is a logged
// event rather than only the POST's answer: the answer is gone on reload.
type TrustChange struct {
	From         SessionTrust `json:"from"`
	To           SessionTrust `json:"to"`
	Restarted    bool         `json:"restarted"`
	RestartError string       `json:"restart_error,omitempty"`
}
