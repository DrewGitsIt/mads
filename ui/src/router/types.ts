// Hand-written mirrors of pkg/contracts wire types actually consumed by the
// UI. Field names stay snake_case to match the JSON the Go services emit —
// no camelCase translation layer for this first pass.

import type { PaletteName } from "../tokens/palettes";
import type { PeerRemote } from "./devices";

export type SessionActivity = "active" | "inactive";
// Picker order, most to least permissive (pkg/contracts SessionTrusts).
export type SessionTrust = "full" | "auto_review" | "limited" | "read_only";
export type SessionNameSource = "derived" | "user" | "generated";

export interface Session {
  id: string;
  name: string;
  /** Whether `name` is still a placeholder the auto-title job may replace ("derived"), or claimed ("user"/"generated"). */
  name_source?: SessionNameSource;
  activity: SessionActivity;
  workspace?: string;
  provider?: string;
  model?: string;
  /** Reasoning-effort level (/effort), the harness's native name; absent = the harness's default. */
  effort?: string;
  agent?: string;
  isolation?: string;
  /** The level the user asked for. */
  trust?: SessionTrust;
  /**
   * The level the session actually runs at, present only when that differs
   * from `trust`: auto_review on a provider whose harness has no reviewer
   * runs as limited. Derived by the Router from the provider's capability
   * declaration on every read, never stored — show it, never write it back.
   */
  effective_trust?: SessionTrust;
  /**
   * Link pushes (digests, done signals, the orchestrate grant notice) held
   * back because this session was asleep; they replay when its agent next
   * starts. Derived by the Router from the link mailbox on every read, never
   * stored — show it, never write it back.
   */
  waiting_updates?: number;
  worktree_dir?: string;
  worktree_branch?: string;
  /** The branch the checkout had open when this session's worktree was made — the Land target. Absent for a session working in place. */
  worktree_base?: string;
  /**
   * The Commit/Land state (docs/SESSION-WORKTREES-DESIGN.md D4): this session's
   * files git still reports changed, and its branch's commits the base
   * lacks (always 0 in place). Recomputed server-side after file changes,
   * Commit, Land and pipeline merges — read, never derived, here.
   */
  uncommitted_count?: number;
  unlanded_count?: number;
  /**
   * Files changed in an isolated session's folder that aren't on its change
   * list (edited through a shell, say): Commit can't take them, and Land
   * refuses while there are any. Same writers and moments as the two above.
   */
  outside_count?: number;
  /**
   * The counts above by repo, when the session's work spans more than
   * its folder's repo or its folder isn't one (docs/COMMIT-LAND-PUSH-DESIGN.md
   * D1): one entry per repo with uncommitted or unlanded work, the counts
   * above being their sums. Same writers and moments; absent when there's
   * nothing to count.
   */
  repos?: SessionRepo[];
  /**
   * The directory the session asked to start in — the Launchpad's folder,
   * else its workspace's primary repo, else Config.default_dir. Absent means
   * nobody asked: the agent runs wherever the Router was started.
   */
  dir?: string;
  /** Absolute directory the agent runs in — the docked shell opens here so it shares the agent's context. */
  cwd?: string;
  /**
   * The session-summary job's compressed narrative (pkg/sessionsummary),
   * rewritten from task data on every active → inactive transition. Nothing
   * in the UI renders it: the rail teaser and the full SessionSummaryCard
   * were both pulled 2026-10-09 — a clamped fragment of a document written
   * to be read whole, and a full card placed at the top of a stream that
   * opens scrolled to the bottom. The field is not dead: get_summary hands
   * it to a leader session as the `prologue` beside the live turn digest
   * (services/router/internal/api/orchestrate.go), which is the only
   * consumer it has ever really had.
   */
  summary?: string;
  active_task_id?: string;
  tags?: string[];
  /**
   * The user's position for this session in the rail's active list, in
   * Unix ms (higher = nearer the top); absent means "rank by created_at".
   * Set by a drag (setSessionRailRank) and by bringing a session back from
   * Done (contracts.Session.RailRank).
   */
  rail_rank?: number;
  retro_id?: string;
  synthesis_mode?: string;
  provider_ref?: string;
  /** provider_ref is an imported native conversation: the next start forks it into a new ref (then clears this) instead of appending to it. */
  fork_on_resume?: boolean;
  /** Native conversation id this session was imported from; survives the first wake's fork, which replaces provider_ref. Set once by the import. */
  imported_from?: string;
  /** The folder this session was recorded in before the Runner found it gone and re-rooted it to the default workspace (dir is now the new folder, tags has "rerooted"). */
  rerooted_from?: string;
  /** True until the agent has been told about the re-root (a note prepended to its first turn). */
  reroot_note_pending?: boolean;
  /** Most recent turn's token accounting, persisted by the Runner on every turn end — the context meter's data source at wake time, before this process has seen a turn_end of its own. */
  last_usage?: Usage;
  /**
   * The latest main-agent transition, mirrored onto the record by the same
   * write that appends the session.agent_state event — so a cold reader (a
   * page load or an SSE reconnect mid-turn) is correct without replaying the
   * log. Absent before the session's first transition, and to be read as
   * idle on an inactive session: only the live Runner clears it, so a
   * hard-killed process leaves its last working state behind.
   */
  agent_state?: AgentState;
  /**
   * When the most recent turn ended. The rail's last-reply stamp and its
   * recency key: unlike updated_at — which renames, summary writes and
   * activity flips all bump — this is the only field that means "last
   * response". Absent until the session's first turn ends.
   */
  last_turn_at?: string;
  created_at: string;
  updated_at: string;
  /**
   * The device this session lives on — only on GET /sessions?scope=all
   * (mesh mode, docs/MESH-MODE-DESIGN.md D4). Absent means this device.
   */
  host?: SessionHost;
}

/**
 * mirrors pkg/contracts/conversation.go AgentState — the session main agent's
 * in-flight state. The payload of a session.agent_state envelope, and the
 * value mirrored onto Session.agent_state above.
 */
export interface AgentState {
  state: "working" | "idle";
  /**
   * The server-built one-line clause naming what the agent is doing: a verb
   * for the enriched tool kind plus the adapter-built title verbatim
   * ("Running bash · make check"), the generic "Working…" before a turn's
   * first activity, or "Thinking…". Built from the same enrichment
   * ToolUse.title carries, so the rail line and the conversation's working
   * indicator can never disagree. Empty on idle.
   */
  label?: string;
  /**
   * When the CURRENT state began — the turn's start for every working event
   * in that turn, unchanged as the label transitions, so an elapsed counter
   * driven off it spans the whole turn rather than resetting per tool.
   */
  since: string;
  /**
   * How many background processes the agent started are still running (a
   * run_in_background Bash call, a Monitor watch — never subagents).
   * Independent of `state`: once the turn ends it is what tells "waiting on
   * a process" apart from idle. Absent means none.
   */
  background?: number;
}

export interface WorkspaceRepo {
  path: string;
  primary?: boolean;
}

export interface WorkspaceDefaults {
  agent?: string;
  /** Redesign §7: the workspace's default persona. Mirror of `agent` (the
   * single source of truth is `agent`); the persona UI reads/writes this. */
  persona?: string;
  model?: string;
  isolation?: string;
  template?: string;
  /** Redesign §7: the workspace's preferred harness (falls back to the
   * global DefaultProvider when absent). */
  provider?: string;
}

export interface Workspace {
  id: string;
  name: string;
  description?: string;
  repos?: WorkspaceRepo[];
  defaults: WorkspaceDefaults;
  steering_files?: string[];
  capabilities?: string[];
  created_at: string;
  updated_at: string;
}

// mirrors pkg/contracts/sessiondefaults.go — which layer produced a
// resolved session-default value (GET /sessions/defaults, Launchpad preview).
export type SessionDefaultSource = "workspace" | "config" | "provider_default" | "builtin";

export interface ResolvedSessionField {
  value?: string;
  source?: SessionDefaultSource;
}

export interface SessionDefaults {
  provider: ResolvedSessionField;
  model: ResolvedSessionField;
  agent: ResolvedSessionField;
  isolation: ResolvedSessionField;
  trust: ResolvedSessionField;
  /** Where the session would start. Source "builtin" = the Router's own directory (nobody asked). */
  dir: ResolvedSessionField;
  /** What's at `dir` on disk — "plain": not a git repo, so worktree isolation runs in the folder itself and Commit only reaches the repos the agent touches. */
  dir_status?: DirStatus;
  /** Git repos directly inside a "plain" `dir` (one level), absolute — offered as shortcuts. At most 8. */
  dir_repos?: string[];
  /** The branch the checkout at `dir` has open — only for a git dir on a branch (absent when detached). */
  dir_branch?: string;
  /** The session whose worktree `dir` is (its branch is mads/session/<id>) — only while that session exists. */
  dir_owner_session?: WorktreeTenant;
  workspace?: string;
}

// mirrors pkg/contracts/sessiondefaults.go DirStatus.
export type DirStatus = "git" | "plain" | "missing";

// mirrors services/router/internal/dircomplete Completion (GET /fs/dirs).
/** A folder completion for what's typed in the folder pill: its name and the absolute path accepting it fills in. */
export interface DirCompletion {
  name: string;
  path: string;
}

// mirrors pkg/contracts/registry.go Quadrant/Quadrants — a closed 4-value
// enum (W6.8, MADS-UX §3.5's quadrant tooltip).
export type Quadrant =
  | "autonomous_executor"
  | "technical_partner"
  | "investigator"
  | "research_analyst";

export interface AgentCapabilities {
  tools?: string[];
  mcp_servers?: string[];
  skills?: string[];
}

/**
 * POST /agents/suggest-capabilities reply: registry-grounded skill and MCP
 * server names plus a ToolIntent allowlist. `dropped` names anything the
 * Fast Model proposed that isn't registered — already removed server-side.
 */
export interface CapabilitySuggestion {
  allowlist?: ToolIntent[];
  mcp_servers?: string[];
  skills?: string[];
  dropped?: string[];
}

export interface AgentPermissions {
  allowed_paths?: string[];
  denied_commands?: string[];
}

// mirrors pkg/contracts/permission.go PermissionIntent — the portable,
// provider-independent vocabulary that SessionTrust and AgentPermissions
// both compile down to (see AgentPermissions.Intents() in that file).
// read_only and require_approval are session-trust-only today: they have no
// AgentPermissions field, so nothing here can compile an agent record to
// those two intents yet.
export type PermissionIntent = "deny_commands" | "path_scope" | "read_only" | "require_approval";

// mirrors providers/provider/intent.go IntentMatrix — a provider's declared
// enforcement level for each intent in the v1 vocabulary. Absent means the
// provider doesn't implement IntentEnforcer and has taken no stance; treat
// that identically to "unsupported" (see ProviderInfo.intents below).
export type IntentMatrix = Partial<Record<PermissionIntent, ProviderSupport>>;

export interface AgentPreferences {
  model?: string;
}

// mirrors pkg/contracts/toolintent.go — the closed ToolIntent vocabulary the
// persona's allowlist/denylist speak (agent-concept redesign §2). Harness-
// free by construction: no concrete tool name belongs here.
export type ToolIntent =
  | "read"
  | "write"
  | "edit"
  | "shell"
  | "search"
  | "fetch"
  | "skill"
  | "mcp";

// The full v1 closed set (contracts.ToolIntents) — the enumeration the
// persona editor's chip list iterates over.
export const TOOL_INTENTS: readonly ToolIntent[] = [
  "read",
  "write",
  "edit",
  "shell",
  "search",
  "fetch",
  "skill",
  "mcp",
] as const;

export interface Agent {
  id: string;
  name: string;
  description?: string;
  prompt: string;
  quadrant?: Quadrant;
  tags?: string[];
  system?: boolean;
  created_at: string;
  updated_at: string;
  /** Redesign §2: the persona's allowed tool intents (harness-free). */
  allowlist?: ToolIntent[];
  /** Redesign §2: the persona's denied tool intents (override allowlist). */
  denylist?: ToolIntent[];
  capabilities?: AgentCapabilities;
  permissions?: AgentPermissions;
  preferences?: AgentPreferences;
}

// mirrors pkg/agentselect/similarity.go Similar — a near-duplicate warning
// attached to a freshly generated agent draft.
export interface Similar {
  agent: string;
  score: number;
}

export type CapabilityType = "skill" | "mcp";

export interface CapabilityConfig {
  path?: string; // skills
  command?: string; // mcp, local process
  url?: string; // mcp, remote
}

export interface CapabilityHealth {
  healthy: boolean;
  reason?: string;
  checked_at?: string;
}

// Full Capability — the Library editor's shape. CapabilitySummary (above)
// stays as-is for the / command palette.
export interface Capability {
  id: string;
  name: string;
  description?: string;
  type: CapabilityType;
  config: CapabilityConfig;
  credential_env_vars?: string[]; // NAMES ONLY — never a value, see CredentialEnvVarsField
  health?: CapabilityHealth;
  created_at: string;
  updated_at: string;
}

export interface Template {
  id: string;
  name: string;
  description?: string;
  source: string; // the YAML text — single source of truth for both editor views
  system?: boolean;
  // Monotonically increasing save counter — 1 on create, incremented on
  // every update. An audit-trail affordance only; never used for optimistic
  // concurrency or diffing.
  version: number;
  created_at: string;
  updated_at: string;
}

// mirrors the parallel validate-all sweep endpoint's response item — POST
// /templates/validate-all. `errors` is always an array, never null, even
// when `valid` is true.
export interface TemplateValidationResult {
  id: string;
  name: string;
  valid: boolean;
  errors: { field: string; message: string }[];
}

// mirrors pkg/registryclient's wire contract for the remote registry
// (spec §12.9, W7.6) — deliberately excludes workspace bundles.
export type RegistryItemType = "agent" | "capability" | "template";

export interface RegistryEntry {
  type: RegistryItemType;
  name: string;
  description?: string;
  versions: string[];
  latest: string;
}

export interface RegistryPublishItem {
  type: RegistryItemType;
  id: string;
}

// pkg/template's parsed grammar, frontend-only — this is YAML the Library's
// Templates shelf parses client-side for the visual editor view (no Go JSON
// tags to mirror; pkg/template only ever round-trips YAML).
// `when` on a stage's retry block defaults server-side to "error" (retry
// infrastructure failures only — crashes, transport errors, timeouts — but
// NOT a considered verdict like a reviewer's rejection or a command's
// non-zero exit); "always" also retries verdicts; "never" disables. Left as
// a plain string (not a closed union) since the frontend never branches on
// it — only renders whatever the Select picked and forwards it verbatim.
export interface TemplateRetry {
  max?: number; // 0..10; rejected outright by the validator on a `git merge` stage
  when?: string;
  backoff?: string; // Go duration string, e.g. "5s"
}

export interface TemplateStage {
  name: string;
  agent?: string; // "auto" or a registry agent name; mutually exclusive with command
  command?: string;
  when?: string;
  on_fail?: { loop_back?: string; max_loops?: number; then?: string };
  model?: string; // freeform model id; empty/absent = inherit (agent pref, then provider default)
  timeout?: string; // Go duration string, e.g. "15m"
  retry?: TemplateRetry;
}

// Template-level defaults a stage inherits when it doesn't set its own
// timeout/model/retry — same shapes as the per-stage fields above.
export interface TemplateDefaults {
  timeout?: string;
  model?: string;
  retry?: TemplateRetry;
}

export interface ParsedTemplate {
  name: string;
  stages: TemplateStage[];
  defaults?: TemplateDefaults;
  // Other top-level keys the grammar defines that this frontend doesn't
  // model explicitly yet. templateSync.parse() must preserve these verbatim
  // — see the comment there for why.
  [key: string]: unknown;
}

export type Provider = string;

export interface Model {
  id: string;
  name: string;
  default?: boolean;
  /** Effort levels this model accepts, native names, lowest first; absent when the provider has no effort support. */
  efforts?: ModelEffort[];
  /** The level the harness uses with none set, when it reports one. */
  default_effort?: string;
}

/** One reasoning-effort level (providers/provider Effort). */
export interface ModelEffort {
  id: string;
  description?: string;
}

// mirrors contracts.ModelsResponse's state field. An empty model list means
// three different things and the picker renders each differently:
// "refreshing" — discovery is still running, so say so rather than showing
// an empty menu; "unavailable" — the harness could not be asked (binary
// missing, not logged in), paired with a human-readable detail; "ready" —
// the provider genuinely offers nothing.
export type ModelCatalogState = "pending" | "refreshing" | "ready" | "unavailable";

export interface ModelCatalog {
  models: Model[];
  state?: ModelCatalogState;
  detail?: string;
  fetchedAt?: string;
}

export interface Envelope {
  seq: number;
  timestamp: string;
  type: string;
  session_id?: string;
  task_id?: string;
  actor: string;
  payload?: unknown;
}

/**
 * TS mirrors of Go contracts consumed by the Conversation tab. Keep field
 * names/optionality in lockstep with the Go source so wiring a real Router
 * endpoint later is a rename, not a redesign — see ui/src/conversation/
 * HANDOFF.md §1 for which of these already exist on the Router vs. only on
 * the per-session process or not at all.
 */

// mirrors providers/provider/event.go ToolKind — ACP's tool-kind vocabulary
// plus mads extensions (mcp, skill, plan). Icon choice and activity grouping
// key off this, never off the harness-specific tool name.
export type ToolKind =
  | "read"
  | "edit"
  | "delete"
  | "move"
  | "search"
  | "execute"
  | "think"
  | "fetch"
  | "agent"
  | "mcp"
  | "skill"
  | "plan"
  | "other";

// mirrors providers/provider/event.go ToolStatus — a tool call's lifecycle
// state. Absent means the wire didn't state one (yet). "blocked" is terminal
// like "failed": a permission decision refused the call (the user denied it,
// its request expired or was cancelled, or the harness itself refused it).
export type ToolStatus =
  | "pending"
  | "in_progress"
  | "completed"
  | "failed"
  | "interrupted"
  | "blocked";

// mirrors providers/provider/event.go ToolLocation — one file position a
// tool call touched (absolute path when known; line is 1-based, absent
// means the whole file).
export interface ToolLocation {
  path: string;
  line?: number;
}

// mirrors providers/provider/event.go ToolUse
export interface ToolUse {
  id?: string;
  name: string;
  input?: unknown; // json.RawMessage
  path?: string;
  // Enriched rendering fields (all optional — records persisted before
  // enrichment simply lack them; treat absence as unknown).
  kind?: ToolKind;
  // Server-built one-line human summary of the call — supersedes the UI's
  // own summarize() derivation when present.
  title?: string;
  status?: ToolStatus;
  locations?: ToolLocation[];
  // MCP server name, set only when kind is "mcp".
  server?: string;
  // Set on a tool_result's tool when the call kept running as a background
  // process (contracts ToolBackground); folded onto result.background.
  background?: ToolBackground;
  // result is attached client-side (toolPairing.ts's foldToolResults) by
  // correlating a "tool_result" TranscriptMessage back to this tool_use by
  // ID — never present on the wire shape itself.
  result?: ToolResult;
}

export interface ToolResult {
  text?: string;
  is_error?: boolean;
  timestamp?: string; // RFC3339
  // The call kept running as a background process: its output streams from
  // GET /sessions/{id}/tools/{toolUseId}/output (RouterClient.streamToolOutput).
  background?: ToolBackground;
}

// mirrors pkg/contracts/transcript.go ToolBackground
export interface ToolBackground {
  task_id: string;
}

// mirrors providers/provider/event.go Usage
export interface Usage {
  input_tokens: number;
  output_tokens: number;
  // Prompt-cache halves of context, billed separately from input_tokens.
  // On a cached turn the bulk of the real context is cache_read — omitting
  // these makes input_tokens look like just the newest (uncached) message.
  cache_creation_input_tokens?: number;
  cache_read_input_tokens?: number;
  model?: string;
  // Prompt-side occupancy of the turn's FINAL API call — the accurate
  // context measure. The token fields above are a per-turn billing
  // aggregate on providers that iterate (claude-code sums cache reads
  // across every tool round-trip), which overstates occupancy by roughly
  // the iteration count; prefer this when present.
  context_tokens?: number;
  // Provider-reported window size for model — authoritative over the
  // static CONTEXT_WINDOWS table (modelDisplay.ts).
  context_window?: number;
  // What the provider said the turn cost, whatever the billing; only a
  // SessionReport decides whether that is money spent.
  cost_usd?: number;
}

// mirrors pkg/contracts/session_report.go — GET /sessions/{id}/report, the
// /usage card's whole input. health and billing are always present; every
// other section is absent when unknown. limits appear only when
// billing.mode is "plan", cost only when it is "usage".
export type BillingMode = "plan" | "usage" | "unknown";

export type SessionHealthState = "working" | "idle" | "sleeping" | "crashed";

export interface TokenCounts {
  input: number;
  output: number;
  cache_read?: number;
  cache_write?: number;
}

export interface RateLimit {
  /** The harness's window key: "five_hour", "seven_day". */
  id: string;
  /** Display label: "5-hour", "Weekly". */
  label: string;
  /** 0-100. */
  used_pct: number;
  resets_at?: string; // RFC3339
  /** What the window limits — always "account": shared by every session on the login. */
  scope: string;
}

// GET /sessions/{id}/auth: the login a session runs on, and whether it is
// signed out (docs/AUTH-SIGNIN-DESIGN.md). Login state belongs to the
// account, so every session on one login reads the same.
export interface SessionAuth {
  /** Provider name ("claude-code"). */
  provider: string;
  /** The login's key (provider.AccountStatus.Account): "claude-code:<config dir>". */
  account: string;
  signed_out: boolean;
  failed_at?: string; // RFC3339
  signed_in_at?: string; // RFC3339
  /** How to sign back in, when the provider knows: argv[0] is an absolute path; env holds "K=V" overrides. */
  login?: { argv: string[]; env: string[] };
  /** The provider's login runs headless on the session's host and finishes in a browser anywhere (docs/SIGNIN-ANYWHERE-DESIGN.md). */
  sign_in?: boolean;
}

/** Where a headless sign-in is (services/router/internal/signin). */
export type SignInState = "starting" | "waiting" | "finishing" | "signed_in" | "failed" | "timed_out" | "cancelled";

/** One thing a sign-in asks of the user (provider.Prompt). */
export interface SignInPrompt {
  kind: "open_url" | "show_code" | "ask_code";
  url?: string;
  code?: string;
  /** An open_url whose redirect comes back to the CLI's listener on the session's host. */
  loopback?: { port: number; path: string };
}

/** A headless sign-in, as its starter reads it (GET /sessions/{id}/auth/sign-in/{sid}). */
export interface SignIn {
  id: string;
  session_id: string;
  provider: string;
  account: string;
  state: SignInState;
  version: number;
  prompts: SignInPrompt[];
  reason?: string;
  expires_at: string; // RFC3339
  /** The flow takes a pasted code (POST .../code). */
  paste: boolean;
}

/** POST /sign-in-forwards: this device listens for a remote sign-in's loopback. */
export interface SignInForwardRequest {
  session_id: string;
  sign_in_id: string;
  port: number;
  path: string;
}

// payload of the global "account.auth_changed" Envelope: a login's
// signed-out state flipped.
export interface AccountAuthChanged {
  account: string;
  provider: string;
  signed_out: boolean;
}

export interface SessionReport {
  session_id: string;
  health: {
    state: SessionHealthState;
    since?: string; // RFC3339
    /** Present only while a process runs (working/idle). */
    process_started_at?: string;
    last_event_at?: string;
    /** Provider name. */
    harness: string;
    /** From the harness's preflight row, when preflight knows it. */
    version?: string;
    preflight_ok?: boolean;
  };
  context?: {
    /** Measured occupancy; absent when unknown. */
    used?: number;
    /** The last turn measured no occupancy: show "unknown", never a figure. */
    unknown?: boolean;
    /** Provider-reported window; absent means fall back to CONTEXT_WINDOWS. */
    window?: number;
    /** The harness compacts natively — offer "Compact now". */
    can_compact: boolean;
  };
  /** Cumulative over the session's life; delegates are included in the totals and repeated as their own subtotal. */
  tokens?: TokenCounts & { turns: number; delegates?: TokenCounts };
  billing: { mode: BillingMode };
  limits?: RateLimit[];
  /** When `limits` were heard — by this session or another on the same login, whichever heard last. */
  limits_at?: string;
  /** basis "list_price": the harness's estimate at published API rates. */
  cost?: { usd: number; basis: string };
}

// mirrors pkg/contracts/transcript.go Attribution — identifies the linked
// session a message was injected from (docs/LINKED-SESSIONS-DESIGN.md
// decision 2).
export interface Attribution {
  /** Only set at delivery; a transcript's attribution is parsed from the in-text wrapper (pkg/linkwrap), which carries no link id. */
  link_id?: string;
  source_name: string;
  digest_attributed?: boolean;
  /** What the message is; absent reads as "message". */
  kind?: AttributionKind;
  /** The sender from the recipient's point of view ("your leader", "a session you lead", …); absent on mads's own notices. */
  relation?: string;
  /** On a digest: the subject's transcript turn it covers, get_session_turns numbering. */
  turn?: number;
  /**
   * Rode along with the human's own send rather than arriving as a turn of
   * its own: a held update attached to the message that woke its recipient
   * (docs/HELD-UPDATES-DESIGN.md decision 6). The human's own row follows
   * the last attached one, with no attribution.
   */
  attached?: boolean;
}

export type AttributionKind = "message" | "digest" | "signal" | "notice";

// mirrors pkg/contracts/transcript.go InboundSource — where an inbound
// message (a message that reached the agent from outside mads, over a channel
// its harness runs: claude-code's cross-session peer messages) came from.
// session_id/session_name/link_id are set only when the sender resolved to a
// mads session; otherwise from_name (the harness's own label) is all there is.
export interface InboundSource {
  channel: string;
  /** The RECIPIENT session's provider ("claude-code") — the harness whose channel carried it. */
  provider: string;
  from_name?: string;
  session_id?: string;
  session_name?: string;
  /** The link between sender and recipient, either direction, if one exists. */
  link_id?: string;
  /** Set when the sender is one of the recipient session's own delegates (a subagent): its harness id and description. */
  delegate_harness_id?: string;
  delegate_description?: string;
  /** "" / absent: delivered to the agent. "held": the harness held it back (hold_reason says why). */
  state?: "held";
  hold_reason?: string;
}

// mirrors providers/provider/event.go Message (TranscriptReader shape)
export interface TranscriptMessage {
  // "thinking": stored thinking, from the keyed /transcript?v=2 only
  role: "user" | "agent" | "tool" | "tool_result" | "compact" | "notification" | "inbound" | "thinking";
  // on role "compact", the summary the agent carried forward; on role
  // "notification" (a background task finished — the harness telling the
  // agent, not the human speaking), the harness's one-line summary
  text?: string;
  tool?: ToolUse;
  attribution?: Attribution;
  timestamp?: string; // RFC3339, when the provider recorded this entry
  /** On "tool_result": the call failed. On "agent": the harness reporting a failed turn in the agent's place (auth rejected, API unreachable, out of credits), not a reply. */
  is_error?: boolean;
  /** On an `is_error` "agent" row: "auth" when the harness refused the turn because its login is signed out. Absent: unclassified. */
  error_kind?: "auth";
  compact?: CompactMarker; // set on role "compact": one compaction pass, where it happened
  inbound?: InboundSource; // set on role "inbound" (text is the message body; not a user turn) — mirrors pkg/contracts/transcript.go TranscriptMessage.Inbound
  /** The row's conversation identity (opaque; compare for equality only). A tool call and its result share one. Absent from an adapter without stable keys. */
  key?: string;
  /** A synthetic row the agent itself wrote (an interrupt marker, a failed turn); role is unchanged. */
  notice?: boolean;
}

// mirrors pkg/contracts/transcript.go TranscriptPage: one page of the keyed
// transcript; rows[0].key is the next page's `before`.
export interface TranscriptPage {
  rows: TranscriptMessage[];
  has_more: boolean;
  /**
   * Set when the agent's store was read and doesn't hold this conversation:
   * rows is then empty. A session that hasn't had a turn yet reads this way
   * too (the agent writes its store on the first turn), so weigh it against
   * the session's own turn record.
   */
  missing?: TranscriptMissing;
}

// mirrors pkg/contracts/transcript.go TranscriptMissing
export interface TranscriptMissing {
  /** The agent's own setting for deleting old transcripts, when it has one. */
  retention?: TranscriptRetention;
}

// mirrors pkg/contracts/transcript.go TranscriptRetention
export interface TranscriptRetention {
  /** The agent's settings file, absolute. */
  file: string;
  /** The setting's key in that file. */
  setting: string;
  /** Absent when the agent's default isn't known. */
  default_days?: number;
  /** The setting's actual value (the default when unset); absent when unknown. */
  days?: number;
}

// mirrors pkg/contracts/transcript.go CompactMarker. Zero/absent fields mean
// the provider didn't record them.
export interface CompactMarker {
  trigger?: "manual" | "auto" | string;
  pre_tokens?: number;
  post_tokens?: number;
  duration_ms?: number;
}

// mirrors pkg/contracts/link.go Grant
export type Grant = "read" | "inject" | "orchestrate";

// mirrors pkg/contracts/link.go LinkPreset. "hand_raiser" is system-only —
// never offered via the user-facing link chooser or the user CRUD route.
export type LinkPreset = "monitor" | "hand_raiser" | "leader";

// mirrors pkg/contracts/link.go PresetGrants
export const PRESET_GRANTS: Record<LinkPreset, Grant[]> = {
  monitor: ["read"],
  hand_raiser: ["read", "inject"],
  leader: ["read", "inject", "orchestrate"],
};

// mirrors pkg/contracts/link.go LinkCadence
export type LinkCadence = "per_turn" | "on_signal" | "manual_only";

// mirrors pkg/contracts/link.go OrchestrateStatus. Server-computed only —
// never sent in a LinkRequest. Empty ("" — omitted from Link.orchestrate_status
// when the link carries no orchestrate grant) reads the same as absent.
export type OrchestrateStatus = "pending_restart" | "active" | "unsupported" | "failed";

// mirrors pkg/contracts/link.go HeldUpdate — one push deferred for a
// sleeping session, as the conversation's held list shows it
// (docs/HELD-UPDATES-DESIGN.md). source_name is the stored attribution's,
// else the subject session's current name.
export interface HeldUpdate {
  id: number;
  link_id: string;
  source_session_id: string;
  source_name: string;
  /** The stored attribution's kind; absent when the entry carried none. */
  kind?: AttributionKind;
  text: string;
  created_at: string; // RFC3339
  noop: boolean;
  /**
   * A note from a system sender (mads-system-*, docs/FOOTPRINT-DESIGN.md):
   * it belongs to the session, not a link, so link_id and source_session_id
   * are "" and source_name is the sender. Nothing to open.
   */
  system?: boolean;
}

// mirrors pkg/contracts/link.go HeldUpdates: GET /sessions/{id}/held-updates.
// Both lists oldest first, never null. `discarded` is what the user
// discarded since the session's last deferred drain (Undo can restore it);
// the next send clears it.
export interface HeldUpdates {
  held: HeldUpdate[];
  discarded: HeldUpdate[];
}

// mirrors pkg/contracts/link.go Link
export interface Link {
  id: string;
  granting_session_id: string;
  subject_session_id: string;
  grants: Grant[];
  cadence: LinkCadence;
  implicit?: boolean;
  orchestrate_status?: OrchestrateStatus;
  /** Why the tools failed to start; set only while orchestrate_status is "failed". */
  orchestrate_error?: string;
  created_at: string;
  updated_at: string;
}

// mirrors pkg/contracts/link.go LinkRequest
export interface LinkRequest {
  granting_session_id: string;
  subject_session_id: string;
  grants?: Grant[];
  preset?: LinkPreset;
  cadence?: LinkCadence;
}

// mirrors pkg/contracts/link.go NewSessionPlaceholder — the to-be-created
// session's slot in a staged LinkRequest on POST /sessions.
export const NEW_SESSION_PLACEHOLDER = "$new";

export type CreateSessionPayload = Partial<Session> & {
  links?: LinkRequest[];
  /** Composer's full opening text — only consumed when agent="auto" (pkg/capinfer inference); never persisted on the Session record. */
  opening_prompt?: string;
  /** The launchpad draft whose attachments move to the new session (AttachmentOwner's `draft`). */
  attachment_draft?: string;
};

// mirrors pkg/contracts/sessionvalidate.go SessionValidation — the answer to
// POST /sessions/validate, the dry run of POST /sessions. Always 200: a
// refused create comes back in `errors` (ValidationError's field shape), and
// nothing is created either way.
export interface SessionValidation {
  /** Resolved folder — the counterpart's worktree when joined. */
  dir: string;
  /** Resolved isolation — "current_dir" when joining a counterpart's worktree. */
  isolation: string;
  workspace?: string;
  /** The session whose isolated worktree the new one would share. */
  joined_worktree_of?: { session_id: string; name: string };
  /** Blocking problems; empty when the create would be accepted. */
  errors: { field: string; message: string }[];
}

// mirrors services/router/internal/attachments Attachment — one stored file.
export interface Attachment {
  id: string;
  name: string;
  /** Absolute path on the Router's machine — what the agent is handed. */
  path: string;
  size: number;
  /** A thumbnail exists (the file decoded as an image). */
  thumbnail: boolean;
}

/** Whose attachments: a session's, or a launchpad draft's before its session exists. */
export type AttachmentOwner = { session: string } | { draft: string };

// mirrors providers/provider/event.go PermissionRequest — one parked
// PreToolUse hook call awaiting an allow/deny decision (chat transport only,
// TrustLimited/TrustReadOnly). status starts "pending" and moves to
// "allowed"/"denied"/"expired", or "cancelled" when the agent stopped
// waiting (e.g. the turn was interrupted); GET /sessions/{id}/permission-requests
// returns only still-pending ones (services/session's PermissionRequests),
// which is what lets a still-open card survive a transcript refetch.
export interface PermissionRequest {
  id: string;
  tool: string;
  input?: unknown; // json.RawMessage
  status: "pending" | "allowed" | "denied" | "expired" | "cancelled";
  // The parked call's tool_use id — anchors the card under that call's row.
  tool_use_id?: string;
  // Set when the call belongs to a subagent: the spawning Agent tool_use id.
  parent_tool_use_id?: string;
  agent_id?: string;
  // The harness's human-readable reason, e.g. "Path is outside allowed
  // working directories".
  reason?: string;
}

// One entry of the Router's window-wide GET /permission-requests: a live
// session child's pending request, tagged with the session it belongs to.
// It never carries `input` (the Router drops it: the rail names only the tool).
export interface SessionPermissionRequest extends PermissionRequest {
  session_id: string;
}

// mirrors providers/provider/event.go CompactStatus — which phase of a
// native compaction pass this is. Phase "start" is the ongoing state; "done"
// carries success/error. Only claude-code's stream-json transport emits this
// today (providers/claudecode/wire.go's systemEvents).
export interface CompactStatus {
  phase: "start" | "done";
  success?: boolean;
  error?: string;
}

// mirrors pkg/contracts/conversation.go QueuedMessage: one message waiting
// in the session process's queue behind an in-flight turn — the user's own,
// or a linked session's (attribution set), which the user can't cancel.
export interface QueuedMessage {
  id: string;
  text: string;
  queued_at: string;
  attribution?: Attribution;
}

// mirrors pkg/contracts/conversation.go QueueChanged (payload of
// "session.queue_changed"): the whole remaining queue, plus the entry that
// just went out as the next turn (delivered) or failed to (failed + error).
export interface QueueChanged {
  queued: QueuedMessage[];
  delivered?: QueuedMessage;
  failed?: QueuedMessage;
  error?: string;
}

/** What POST /sessions/{id}/messages did with a send: ran it, or queued it behind the in-flight turn. */
export type SendResult = { status: "accepted" } | { status: "queued"; queued: QueuedMessage };

/** mirrors pkg/contracts/delegate.go DelegateCapabilities (docs/DELEGATES-DESIGN.md C1–C3). */
/** mirrors pkg/contracts/config.go DelegateFade. */
export type DelegateFade = "0m" | "10m" | "never";

/** mirrors pkg/contracts/config.go ExportFormat; "" means ask on first /export. */
export type ExportFormat = "" | "md" | "json";

export interface DelegateCapabilities {
  /** C1: its own durable transcript is on disk — only ever true on evidence. */
  transcript: boolean;
  /** C2a: could be continued as a new session forked from that transcript. */
  continuable: boolean;
  /** C2b: how a message can reach it. */
  steer: "none" | "relay" | "direct";
  /** C3a: mads can stop it alone. */
  stop: boolean;
  /** C3b: stopping its parent's turn stops it too. */
  stops_with_parent: boolean;
}

/** mirrors pkg/contracts/delegate.go DelegateState. No "idle": a finished delegate is finished. */
export type DelegateState = "running" | "completed" | "failed" | "stopped" | "orphaned";

/** mirrors pkg/contracts/delegate.go DelegateWaiting — what a waiting delegate's ended turn left running (at least one count is non-zero). */
export interface DelegateWaiting {
  /** Its direct child subagents still running or waiting. */
  subagents?: number;
  /** Its own background processes (a run_in_background command, a watch). */
  processes?: number;
}

/**
 * mirrors pkg/contracts/delegate.go Delegate — a harness-run subagent
 * (docs/DELEGATES-DESIGN.md), decided server-side by the session runner and
 * announced as the payload of "session.delegate_changed". Keyed by
 * harness_id within its session; tool_use_id is the spawning call and never
 * moves (a resumed delegate's lifecycle lines report another one).
 */
export interface Delegate {
  id: string;
  session_id: string;
  harness_id: string;
  tool_use_id?: string;
  depth?: number;
  /**
   * The harness id of the delegate that spawned this one, within the same
   * session. Absent: the session's own agent spawned it.
   */
  parent_harness_id?: string;
  /**
   * Set only on a record whose latest run ended (state "completed") while
   * work it owns still runs — its direct child subagents (running, or
   * waiting themselves) and its own background processes. It picks up again
   * when they report back, so it is live, not finished: see
   * isLiveDelegate. Absent otherwise.
   */
  waiting_on?: DelegateWaiting;
  type?: string;
  description?: string;
  backgrounded?: boolean;
  state: DelegateState;
  /** The harness's status word, or what mads concluded from ("roster", "process_exit", …). */
  reason?: string;
  /** State concluded by mads rather than reported by the harness. */
  inferred?: boolean;
  runs: number;
  started_at: string;
  ended_at?: string;
  /** The delegate's own durable transcript, found in the harness's store at run time. */
  transcript_path?: string;
  /** The separate worktree the harness ran it in, if any. */
  worktree_path?: string;
  /** The model its latest API call ran on — not necessarily the parent's. */
  model?: string;
  /** The git branch it worked on, as its harness recorded it. */
  branch?: string;
  /** Its latest API call's accounting: its context occupancy (context_tokens), and window when reported. */
  usage?: Usage;
  /** Matrix defaults corrected by run-time evidence; absent until resolved. */
  capabilities?: DelegateCapabilities;
  /** The latest ending's report — not a sum across runs. */
  total_tokens?: number;
  /** Totals across its runs (the harness counts each run from zero). */
  tool_uses?: number;
  duration_ms?: number;
  /** The totals of the runs before the latest: a running one's live total adds to these. */
  prior_tool_uses?: number;
  prior_duration_ms?: number;
  created_at: string;
  updated_at: string;
}

/**
 * mirrors pkg/contracts/delegate.go DelegateTranscript — a delegate's own
 * transcript as its harness keeps it. `available` false: the harness keeps
 * none, or it isn't there (yet, or any more).
 */
export interface DelegateTranscript {
  available: boolean;
  messages: TranscriptMessage[];
}

// mirrors providers/provider/event.go TaskStatus (payload of the "task"
// stream event) and pkg/contracts/conversation.go SubagentTask (payload of
// persisted "session.subagent_task" envelopes — identical shape, plus
// parent_tool_use_id for a nested spawn's lifecycle line, depth >= 2).
// Which fields are present depends on phase; absent means the wire line
// didn't carry the field.
export interface SubagentTask {
  phase: "started" | "progress" | "updated" | "notification";
  task_id: string;
  // The spawning Agent tool_use's ID — correlation key to the subagent's
  // own parent-tagged stream. Absent on "updated" lines.
  tool_use_id?: string;
  description?: string;
  subagent_type?: string;
  prompt?: string; // "started" only
  is_backgrounded?: boolean; // "started" only
  spawn_depth?: number; // "started" only; 1 = spawned by the main agent
  // Running counters ("progress") or final totals ("notification").
  total_tokens?: number;
  tool_uses?: number;
  duration_ms?: number;
  last_tool_name?: string; // "progress" only
  status?: string; // "updated" and "notification", e.g. "completed"
  summary?: string; // "notification" only — the subagent's final report
  output_file?: string; // "notification" only
  parent_tool_use_id?: string; // contracts payload only: nested spawn's tag
}

// mirrors providers/provider/event.go Event's subagent tagging fields —
// present on any stream event a subagent's sidechain produced. Absent (all
// three) means the main agent produced the event; consumers must route
// tagged events to the spawning tool call's own stream, never interleave
// them into the main transcript.
export interface SubagentTag {
  parent_tool_use_id?: string;
  subagent_type?: string;
  task_description?: string;
}

// mirrors providers/provider/event.go Event (normalized data-plane stream).
// Every variant may additionally carry the SubagentTag fields.
export type StreamEvent = SubagentTag &
  (
    | { kind: "text"; text: string }
    | { kind: "tool_use"; tool: ToolUse }
    | { kind: "turn_end"; usage?: Usage; interrupted?: boolean }
    | { kind: "error"; text: string }
    | { kind: "pty_output"; text: string }
    | { kind: "tool_result"; tool?: ToolUse; text?: string; is_error?: boolean }
    | { kind: "permission_request"; permission: PermissionRequest }
    | { kind: "compact"; compact: CompactStatus }
    // A spawned subagent task's lifecycle update (the harness's own
    // bookkeeping — spawn, progress counters, final status + summary).
    | { kind: "task"; task: SubagentTask }
    // Extended thinking: text set = a whole thinking block;
    // thinking_tokens alone = a live estimated-token progress tick for the
    // "Thinking…" indicator title.
    | { kind: "thinking"; text?: string; thinking_tokens?: number }
    // The running background processes that aren't subagents, whole, on
    // every change and first on connect; absent means none. Live-only.
    | { kind: "background"; background?: BackgroundTask[] }
    // A message reached the agent from outside mads (mirrors
    // pkg/contracts/transcript.go InboundStreamEvent). A delivered one that
    // lands while the agent is idle opens a turn of its own, which ends with
    // an ordinary turn_end; text is "" for a held one reported without its body.
    | { kind: "inbound"; text: string; inbound: InboundSource }
  );

// mirrors providers/provider/event.go BackgroundTask: one running background
// process (a run_in_background Bash call, a Monitor watch).
export interface BackgroundTask {
  task_id: string;
  // The call that started it.
  tool_use_id?: string;
  // Set when a subagent started it: that subagent's spawning call. Its
  // tool_use_id is then a call in the subagent's own stream.
  parent_tool_use_id?: string;
  description?: string;
  started_at: string;
}

// mirrors pkg/contracts/conversation.go SubagentEvent — the payload of a
// persisted "session.subagent_event" Envelope: one conversation event a
// subagent sidechain produced. The event log is the ONLY historical source
// for these (claude-code's transcript omits sidechains); fetch a subagent's
// stream with GET /events?session_id=…&types=session.subagent_event and
// filter by parent_tool_use_id.
export interface SubagentEvent {
  parent_tool_use_id: string;
  subagent_type?: string;
  task_description?: string;
  kind: "text" | "tool_use" | "tool_result" | "thinking";
  text?: string;
  tool?: ToolUse;
  is_error?: boolean;
}

// mirrors pkg/contracts/conversation.go ThinkingBlock — the payload of a
// "session.thinking" Envelope: one whole main-agent thinking block. No
// longer written; rows from before still decode.
export interface ThinkingBlock {
  text: string;
  thinking_tokens?: number;
}

// mirrors pkg/contracts/conversation.go ToolStatusChange — the payload of a
// persisted "session.tool_status_changed" Envelope: the runner's status
// synthesis (pkg/toolstatus) moved a tool call to a state no wire event
// carries ("interrupted" on a resultless turn end, "pending" while
// permission-parked, "in_progress" on allow). Merge by tool_use_id.
export interface ToolStatusChange {
  tool_use_id: string;
  status: ToolStatus;
  parent_tool_use_id?: string;
}

// mirrors pkg/contracts/session.go Session (fields this tab reads)

// New contract this task introduces on the frontend only (no Go type yet —
// flag for whoever implements GET /mentionables to reconcile).
export type MentionableKind = "skill_doc" | "session_summary" | "steering_file";

export interface Mentionable {
  id: string;
  kind: MentionableKind;
  label: string;
  detail?: string;
}

// mirrors pkg/contracts/registry.go Capability (subset used by / commands)
export interface CapabilitySummary {
  id: string;
  name: string;
  type: "skill" | "mcp";
  description?: string;
  healthy: boolean;
}

// mirrors pkg/contracts/task.go TaskStatus (W6.4). Dependency-waiting tasks
// keep status "blocked" in the schema — see ui/src/tasks/HANDOFF.md §2 for
// the client-side heuristic that renders this calmly ("Queued") vs. red
// ("needs human").
export type TaskStatus =
  | "ready"
  | "in_progress"
  | "blocked"
  | "needs_review"
  | "done"
  | "wont_do";

// mirrors pkg/contracts/task.go Task (fields this tab reads/writes).
// Handoffs are omitted — not read by this tab (HANDOFF.md §1a).
export interface Task {
  id: string;
  session_id: string;
  status: TaskStatus;
  dependencies?: string[];
  labels?: string[];
  required_capabilities?: string[];
  retry_count: number;
  created_at: string;
  updated_at: string;
  title: string;
  description?: string;
  acceptance_criteria?: string;
  scope?: string;
  draft?: boolean;
  source: string;
  dpa_id?: string;
  notes?: Note[];
}

// mirrors pkg/contracts/task.go NoteType/NoteStatus/Note
export type NoteType =
  | "blocker"
  | "decision"
  | "context"
  | "risk"
  | "follow_up"
  | "observation";
export type NoteStatus = "draft" | "confirmed";
export interface Note {
  id?: number;
  type: NoteType;
  content: string;
  source: string;
  status: NoteStatus;
  timestamp: string;
}

// mirrors pkg/contracts/proposal.go ProposalType/ProposalStatus/Proposal —
// synthesizer-authored suggestions awaiting review, rendered as cards in the
// Context Rail (spec §4).
export type ProposalType = "create_task" | "add_note" | "update_task";
export type ProposalStatus = "proposed" | "approved" | "dismissed";

export interface ProposedTask {
  title: string;
  description?: string;
  acceptance_criteria?: string;
  scope?: string;
}

export interface ProposedNote {
  type: NoteType;
  content: string;
}

// Non-empty fields replace the target task's on approval; empty fields leave it unchanged.
export interface ProposedTaskUpdate {
  title?: string;
  description?: string;
  acceptance_criteria?: string;
  scope?: string;
}

export interface Proposal {
  id: string;
  session_id: string;
  type: ProposalType;
  status: ProposalStatus;
  task_id?: string;
  task?: ProposedTask;
  note?: ProposedNote;
  update?: ProposedTaskUpdate;
  applied_task_id?: string;
  source: string;
  created_at: string;
  updated_at: string;
}

// mirrors pkg/contracts/session.go FileChange (Context Rail Changes tab)
// mirrors pkg/contracts/session.go FileChange. `change` is a plain string on
// the Go struct (comment-documented as added|modified|deleted); narrowed to
// a closed union here since the frontend only ever branches on those three.
export type ChangeKind = "added" | "modified" | "deleted";
export type ChangeOrigin = "tool_use" | "commit" | "observed";

export interface FileChange {
  id: number;
  session_id: string;
  task_id?: string;
  repo?: string;
  path: string;
  change: "added" | "modified" | "deleted";
  origin: string;
  attributed: boolean;
  actor?: string;
  timestamp: string;
}

// mirrors pkg/contracts/session.go SessionProvisioningPayload — one Start
// step that finished. Rows written before mode/skipped existed carry step
// alone (provider too on provider_ready).
export interface SessionProvisioningPayload {
  step: string;
  mode?: "in_place" | "worktree"; // "worktree" step only
  skipped?: boolean; // "hook" step only: no commit hook was installed
  provider?: string; // "provider_ready" step only
  /** "provider_ready" only, for a harness in the catalog: the binary this session's agent runs. */
  harness_path?: string;
  harness_version?: string;
}

/**
 * Payload of the global "harness.changed" event (pkg/contracts/harness.go):
 * the copy of a harness mads runs on this device was installed, removed,
 * updated in place, or switched to another copy.
 */
export interface HarnessChangedPayload {
  harness: string;
  adapter?: string;
  change: "installed" | "removed" | "updated" | "switched";
  path?: string;
  version?: string;
  channel?: string;
  prev_path?: string;
  prev_version?: string;
}

// mirrors pkg/contracts/session.go Commit
export type LinkedVia = "trailer" | "session_context" | "heuristic";

// mirrors services/router/internal/api/commits.go commitFile — Router-
// derived via `git show --name-status`, not stored by the Data Service.
export interface CommitFile {
  path: string;
  change: "added" | "modified" | "deleted";
}

export interface Commit {
  hash: string;
  session_id: string;
  task_id?: string;
  repo?: string;
  message: string;
  author?: string;
  linked_via?: LinkedVia;
  orphan?: boolean;
  timestamp: string;
  files?: CommitFile[]; // Router-derived, best-effort, absent when unresolvable
}

// --- Commit and Land (docs/SESSION-WORKTREES-DESIGN.md D5, D6) ---
// mirrors pkg/contracts/session_worktree.go

export type WorktreeFileKind = "added" | "modified" | "deleted";

/** One session file git still reports changed: a Commit dialog row. Path is relative to the session's folder. */
export interface WorktreeFile {
  path: string;
  kind: WorktreeFileKind;
}

export interface WorktreeCommit {
  hash: string;
  subject: string;
  undoable: boolean;
}

/** Why Land won't (or didn't) run. Reason is a LandRefusalReason; Detail is human text or git's own output. */
export interface LandRefusal {
  reason: string;
  detail?: string;
  files?: string[];
  /** Dirty only: those of files that aren't on the session's change list, so Commit can't take them. */
  outside?: string[];
}

/** GET /sessions/{id}/worktree — runs git per call, so fetched when a dialog opens, never per render. */
export interface WorktreeStatus {
  isolated: boolean;
  folder?: string;
  branch?: string;
  base?: string;
  files: WorktreeFile[];
  uncommitted_count: number;
  unlanded_count: number;
  last_commit?: WorktreeCommit;
  land_blocked?: LandRefusal;
  /** Router-added: other sessions working inside this folder (a linked session that joined it). Delete keeps the folder while any do. */
  shared_with?: WorktreeTenant[];
  /** Router-added: a pipeline run for this session is active. Delete keeps the folder then too. */
  pipeline_running?: boolean;
  /** Router-added, in-place sessions only: the session whose worktree this session works in. That session lands what's committed here. */
  owner_session?: WorktreeTenant;
}

export interface WorktreeTenant {
  id: string;
  name: string;
}

/** One repo's share of a session's Commit/Land counts (Session.repos). mirrors pkg/contracts/session.go SessionRepo */
export interface SessionRepo {
  /** The top of the repo's working tree: the session's worktree when isolated, else the checkout the work was done in. */
  root: string;
  branch?: string;
  isolated?: boolean;
  /** The repo of the session's own folder — the one the dock's one-click Commit and Land act on. */
  primary?: boolean;
  uncommitted_count?: number;
  unlanded_count?: number;
  outside_count?: number;
}

/**
 * One checkout of a repo and the branch it's on (docs/COMMIT-LAND-PUSH-DESIGN.md
 * D10) — branch facts several sessions share, kept by the Router per repo and
 * refreshed as git's ref files change. mirrors pkg/contracts/repostate.go
 */
export interface RepoWorktree {
  /** The top of this checkout. */
  path: string;
  /** The repo's main checkout; the others are linked worktrees. */
  main?: boolean;
  /** The repo's shared git dir — what repo.changed names. */
  git_dir: string;
  branch?: string;
  head?: string;
  /** No branch checked out: nothing to push. */
  detached?: boolean;
  /** Where the branch pushes; empty: no remote. */
  remote?: string;
  remote_branch?: string;
  /** The branch tracks a remote branch. */
  upstream?: boolean;
  /** The remote has no such branch yet. */
  new_branch?: boolean;
  /** Commits a push would publish, copies of commits already on the remote left out. As of the last fetch. */
  ahead: number;
  /** The remote branch's commits this branch lacks. As of the last fetch. */
  behind: number;
  /** A linked worktree on a branch: where Land puts its work (COMMIT-LAND-PUSH D12). */
  base?: string;
  /** How `base` was worked out. */
  base_source?: LandBaseSource | string;
  /** The commit the branch started from, when known. */
  fork?: string;
  /** Its commits `base` doesn't have yet, copies left out. */
  to_land?: number;
  computed_at: string;
}

/** GET /sessions/{id}/repos — every repo in the session's set, with its branch facts. */
export interface SessionRepoState {
  /** The checkout the session works in (CommitRequest.repo). */
  root: string;
  primary?: boolean;
  isolated?: boolean;
  /** An isolated session's base branch. */
  base?: string;
  worktree: RepoWorktree;
  /** Isolated: the user's checkout with the base — what a push after Land publishes. */
  base_worktree?: RepoWorktree;
}

/** session.git_state_updated's payload (docs/GIT-STATE-DESIGN.md). */
export type GitStatePart = "repos" | "changeset" | "counts";
export interface GitStateUpdatedPayload {
  session_id: string;
  /** What the finished recompute covered: none of these is "updating" any more as of `generation`. */
  parts: GitStatePart[];
  /** Monotonic per session (clock-based, so it survives a Router restart). */
  generation: number;
  /** The subset of `parts` whose result differs: refetch these. */
  changed: GitStatePart[];
  /**
   * Set only for a change set against another baseline than session start
   * ("base", "main"): the announcement covers that baseline's change set
   * alone. Absent: "changeset" means session start's.
   */
  baseline?: ChangeBaselineId;
}

/** repo.changed's payload: a repo's branches moved (a commit, merge, fetch or push, by anyone). Session-less. */
export interface RepoChangedPayload {
  /** The repo's main checkout. */
  repo: string;
  /** Its shared git dir: match against RepoWorktree.git_dir. */
  git_dir: string;
}

/** When a file the session didn't change was changed: during this session, or already uncommitted before it. */
export type CommitPlanSince = "session" | "before";

/** One uncommitted file in a repo. Path is relative to the repo's root. */
export interface CommitPlanFile {
  path: string;
  kind: WorktreeFileKind;
  /** The session's own tools changed it — the dialog checks these. */
  mine?: boolean;
  /** Not mine: the other session whose tools last changed it, when the ledger says. */
  by?: WorktreeTenant;
  /** Not mine: when it changed, when the session-start snapshot can tell. */
  since?: CommitPlanSince;
}

/** One repo's section of the Commit dialog. */
export interface CommitPlanRepo {
  /** The top of the repo's working tree — CommitRequest.repo. */
  root: string;
  branch?: string;
  isolated?: boolean;
  /** The session folder's own repo. */
  primary?: boolean;
  files: CommitPlanFile[];
}

/** A file the session changed outside every repo: it can't be committed where it is. Path is absolute. */
export interface CommitPlanOutside {
  path: string;
  kind: WorktreeFileKind | string;
}

/**
 * GET /sessions/{id}/commit-plan (docs/COMMIT-LAND-PUSH-DESIGN.md D2):
 * every uncommitted file in each of the session's repos, whoever changed
 * it, and its changed files outside every repo. Runs git per call, so
 * fetched when the Commit dialog opens, never per render.
 */
export interface CommitPlan {
  /** Repos with anything uncommitted, the folder's repo first. Never null. */
  repos: CommitPlanRepo[];
  /** Never null. */
  outside: CommitPlanOutside[];
  /**
   * Repo roots an `outside` file can move into (D4): the repos above, the
   * repos directly inside a session folder that isn't one, the workspace's
   * repos. Filled only when `outside` isn't empty; older Routers omit it.
   */
  move_targets?: string[];
}

/** POST /sessions/{id}/move — move a file the session changed outside every repo into one (D4). */
export interface MoveRequest {
  /** The file, absolute (CommitPlanOutside.path). */
  path: string;
  /** A root from CommitPlan.move_targets. */
  repo: string;
  /** A folder inside the repo, relative; empty is the repo's top. */
  dir?: string;
}

/** A successful move: where the file is now, absolute. */
export interface MoveResult {
  path: string;
}

export type MoveErrorCode =
  | "missing"
  | "not_session_file"
  | "in_repo"
  | "unknown_repo"
  | "outside_repo"
  | "exists"
  | "ignored"
  | "failed";

/** A refused move: `error` is one human sentence, shown as is in the folder picker. */
export interface MoveError {
  code: MoveErrorCode | string;
  error: string;
}

/** What a Push sends (D5): the branch the work is on (an isolated session's own, for a PR; else the checked-out one), or an isolated session's base after Land. */
export type PushTarget = "branch" | "base";

/** One commit a push would publish, or one coming in from the remote. */
export interface PushCommit {
  hash: string;
  subject: string;
}

/** Why a push, or its rebase, won't run. */
export interface PushRefusal {
  /** no_remote, detached, nothing_to_push, not_isolated; for a rebase: busy, pipeline, not_checked_out, mid_operation, overlap. */
  reason: string;
  detail?: string;
  /** overlap: the uncommitted files the incoming commits change. */
  files?: string[];
}

/**
 * GET /sessions/{id}/push — what the confirmation shows. It fetches the
 * remote first, so it takes a moment: ask when the dialog opens.
 */
export interface PushPreview {
  repo: string;
  target: PushTarget;
  /** Where the push runs. */
  dir: string;
  branch?: string;
  remote?: string;
  remote_branch?: string;
  /** The remote has no such branch yet: the push creates it and sets the upstream. */
  new_branch?: boolean;
  /** The tip the confirmation lists — PushRequest.expect. */
  head?: string;
  /** Newest first, at most 50; `ahead` counts them all. */
  commits: PushCommit[];
  ahead: number;
  /** The remote's commits this branch lacks; `incoming` lists them, newest first (at most 20). */
  behind: number;
  incoming: PushCommit[];
  /** The fetch failed: the counts are as of the last one, and the push will likely fail the same way. */
  fetch_error?: string;
  /** Push can't run at all. */
  blocked?: PushRefusal;
  /** "Rebase onto <remote> and push" can't run (meaningful when behind > 0). */
  rebase_blocked?: PushRefusal;
}

export interface PushRequest {
  /** As CommitRequest.repo. */
  repo?: string;
  target?: PushTarget;
  /** The user chose "Rebase onto <remote> and push". Never done otherwise. */
  rebase?: boolean;
  /** PushPreview.head: refused ("moved") if the branch moved since, so nothing unseen is published. */
  expect?: string;
}

/** POST /sessions/{id}/push — HTTP 200 for every outcome. Never a force push. */
export interface PushResult {
  /** conflicted: the rebase hit conflicts and was undone; nothing changed. */
  outcome: "pushed" | "refused" | "conflicted";
  branch?: string;
  remote?: string;
  remote_branch?: string;
  rebased?: boolean;
  head?: string;
  pushed?: number;
  /** Refused: a PushRefusal reason, or behind, moved, push_failed, rebase_failed, locked. */
  reason?: string;
  /** Human text, or git's output verbatim (push_failed, rebase_failed). */
  detail?: string;
  files?: string[];
}

/** GET /sessions/{id}/move/folders — a folder inside the repo (ends in "/"), and how many files of the asked-for kind it holds. */
export interface MoveFolder {
  path: string;
  matches?: number;
}

export interface CommitRequest {
  /** A repo root from the commit plan; empty is the folder's repo, or the session's only repo. */
  repo?: string;
  /** Relative to the repo's root; empty means every uncommitted session file there. Any file git reports changed may be named, the session's or not. */
  paths?: string[];
  /** Empty asks the Fast Model to draft one (only when Config.auto_commit_messages is on). */
  message?: string;
}

export interface CommitPath {
  path: string;
  status: "committed" | "already_committed" | "rejected";
  /** Rejected paths only: "outside_folder", "pipeline_task_file" (older Routers: "not_session_file"). */
  reason?: string;
}

export interface CommitResult {
  hash: string;
  message: string;
  drafted?: boolean;
  undoable: boolean;
  paths: CommitPath[];
}

export type CommitErrorCode =
  | "invalid_paths"
  | "nothing_to_commit"
  | "message_required"
  | "git_failed"
  | "no_folder"
  | "no_fast_model"
  | "draft_failed"
  | "locked"
  | "unknown_repo";

/** A refused POST /commit or /commit/draft: rendered in place, keeping the user's selection. */
export interface CommitError {
  code: CommitErrorCode | string;
  error: string;
  /** git's own output, verbatim (git_failed). */
  detail?: string;
  paths?: CommitPath[];
  selection?: string[];
}

export interface CommitDraft {
  message: string;
  /** The diff was cut to fit, so the draft saw only part of the change. */
  truncated?: boolean;
}

export interface UndoCommitResult {
  undone: boolean;
  hash: string;
  /** "not_tip", "not_session_commit", "merge_commit", "already_landed", "already_pushed", "mid_merge", "no_folder", "locked". */
  reason?: string;
  detail?: string;
}

/**
 * auto_resolved: bringing the base into the session's branch merged cleanly
 * only because mergiraf resolved files plain git would have conflicted on.
 * That merge is committed in the session's folder (merge_commit) and Land
 * stopped before the user's checkout; files names what mergiraf merged.
 */
export type LandOutcome = "landed" | "conflicted" | "refused" | "auto_resolved";

/** Land refusal reasons — gates checked before anything runs, then what step 1/2 can refuse with. */
export type LandRefusalReason =
  | "not_isolated"
  | "busy"
  | "pipeline"
  | "mid_merge"
  | "off_branch"
  | "dirty"
  | "base_not_checked_out"
  | "primary_mid_merge"
  | "nothing_to_land"
  | "merge_failed"
  | "base_moving"
  | "primary_dirty"
  | "primary_untracked"
  | "primary_refused"
  | "locked"
  /** No landing message: the user writes it (D12). */
  | "message_required";

/**
 * How a branch's base was worked out (D12): recorded (mads saw the agent
 * create the branch), confirmed (chosen in an earlier Land), reflog (the
 * branch's creation names it), default (the repo's default branch, a
 * guess), chosen (asked for in this request), session (an isolated
 * session's own base).
 */
export type LandBaseSource = "recorded" | "confirmed" | "reflog" | "default" | "chosen" | "session";

/** POST /sessions/{id}/land (D12): squash a branch's work into one commit on its base. */
export interface LandRequest {
  /** The worktree to land (SessionRepoState.root); empty is the session's own isolated worktree. */
  repo?: string;
  /** Overrides the inferred base; kept as confirmed for the branch's next Land. */
  base?: string;
  /** The landing commit's message, written by the user (a draft from draftLandMessage if they like). Required. */
  message: string;
}

/** GET /sessions/{id}/land — what the Land confirmation shows. */
export interface LandPreview {
  repo: string;
  branch?: string;
  base?: string;
  base_source?: LandBaseSource | string;
  fork?: string;
  /** Other local branches it could land into. */
  bases: string[];
  /** The branch's commits the base doesn't have yet, copies left out, newest first (at most 50). */
  commits: PushCommit[];
  /** All of them. */
  to_land: number;
  /** Why Land would be refused right now. */
  blocked?: LandRefusal;
}

/** POST /sessions/{id}/land — HTTP 200 for every outcome. */
export interface LandResult {
  outcome: LandOutcome;
  branch?: string;
  base?: string;
  merge_commit?: string;
  fast_forwarded?: boolean;
  files?: string[];
  /** LandRefusal.outside. */
  outside?: string[];
  reason?: string;
  detail?: string;
}

// Matches the fileDiff response shared by GET
// /sessions/{id}/commits/{hash}/diff (commit_diff.go) and GET
// /sessions/{id}/changes (working_diff.go, working-change diffs).
// `language` is a Monaco language id, guessed client-side from the path
// extension — fine to get wrong, it only affects syntax highlighting.
export interface FileDiff {
  path: string;
  language?: string;
  original: string;
  modified: string;
}

// --- Changes tab (docs/CHANGES-DESIGN.md) ---
// mirrors pkg/contracts/changes.go — GET /sessions/{id}/changeset?vs=…

export type ChangeBaselineId = "start" | "base" | "main";
export type ChangeTier = "source" | "tests" | "config" | "generated" | "scratch";
/** Tier display order. */
export const CHANGE_TIERS: ChangeTier[] = ["source", "tests", "config", "generated", "scratch"];

export interface ChangeBaseline {
  id: ChangeBaselineId;
  label: string;
  available: boolean;
  reason?: string;
}

export interface ChangedFile {
  /** Absolute — the key for diff, delete and open-in-editor. */
  path: string;
  /** Relative to the session folder, or absolute when outside it. */
  display: string;
  outside?: boolean;
  change: "added" | "modified" | "deleted";
  added: number;
  deleted: number;
  binary?: boolean;
  counts_unknown?: boolean;
  tier: ChangeTier;
  scratch_rule?: string;
  attributed: boolean;
  /** 1-based ChangeTurn.n values, ascending. */
  turns: number[];
  /** Session commit hashes containing the file, newest first. */
  commits: string[];
  uncommitted: boolean;
  last_changed: string;
}

/**
 * One user turn: the window from its prompt to the next. Only user prompts
 * open a turn; harness-started work after a background task finishes is
 * credited to the user turn that was running.
 */
export interface ChangeTurn {
  n: number;
  prompt: string;
  at: string;
  files: number;
}

export interface ChangeCommit {
  hash: string;
  message: string;
  timestamp: string;
  paths: string[];
}

export interface ChangeSet {
  baseline: ChangeBaselineId;
  baselines: ChangeBaseline[];
  git: boolean;
  files: ChangedFile[];
  turns: ChangeTurn[];
  commits: ChangeCommit[];
  totals: { files: number; added: number; deleted: number };
  notes?: string[];
  /** "" before the Router's first compute (docs/GIT-STATE-DESIGN.md). */
  computed_at: string;
  /**
   * A recompute is queued or running; the set may be the previous one.
   * Absent from a Router that computes per request (an older mesh peer).
   */
  updating?: boolean;
}

export interface DeleteScratchResult {
  deleted: string[];
  skipped: { path: string; reason: string }[];
}

// mirrors services/router/internal/api/tool_diff.go toolDiff — one mutating
// tool call's historically-accurate before/after content from the shadow
// store (GET /sessions/{id}/tool-diff?tool_use_id=…). A 404 on that route
// means "no capture recorded — keep the input-derived diff" and is surfaced
// as null by RouterClient.getToolDiff, never as an error.
export interface ToolDiff {
  path: string;
  original: string;
  modified: string;
  // The pre-image exceeded the ~10 MB capture guard — original is empty and
  // the UI must say so rather than render an empty-old-side lie.
  original_too_large?: boolean;
  // The after side was itself a too-large marker.
  modified_too_large?: boolean;
}

/**
 * TS mirrors of pkg/contracts/metrics.go, consumed by the Dashboard tab
 * (W6.9, MADS-UX §3.6). Generic Data Service contracts, not Dashboard-
 * private, so they live here alongside the rest of the router types.
 */

// mirrors pkg/contracts/metrics.go CostPoint. `day` is an ISO timestamp,
// UTC-truncated to midnight.
export interface CostPoint {
  day: string;
  model: string;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number;
}

// mirrors pkg/contracts/metrics.go CostBySession
export interface CostBySession {
  session_id: string;
  cost_usd: number;
}

// mirrors pkg/contracts/metrics.go CostByPipelineRun
export interface CostByPipelineRun {
  session_id: string;
  run_seq: number;
  cost_usd: number;
}

// mirrors pkg/contracts/metrics.go CostMetrics — GET /metrics/cost's response
export interface CostMetrics {
  by_day: CostPoint[];
  by_session: CostBySession[];
  by_pipeline_run: CostByPipelineRun[];
}

// mirrors pkg/contracts/metrics.go AgentLeaderboardEntry
export interface AgentLeaderboardEntry {
  agent: string;
  usage_count: number;
  successes: number;
  failures: number;
  success_rate: number;
  retries: number;
}

// mirrors pkg/contracts/metrics.go TaskOutcomes — GET /metrics/tasks's response
export interface TaskOutcomes {
  counts: Partial<Record<TaskStatus, number>>;
  total: number;
  completion_rate: number;
}

// mirrors pkg/contracts/metrics.go CapabilityUsage
export interface CapabilityUsage {
  capability: string;
  type: CapabilityType;
  invocations: number;
}

// mirrors pkg/contracts/metrics.go PipelineRun — one reconstructed pipeline
// run. `outcome` matches the Go comment's closed set.
export type PipelineRunOutcome =
  | "completed"
  | "incomplete"
  | "cancelled"
  | "failed"
  | "running"
  | "interrupted";

/**
 * One Interrupted task and where a run of the chosen template picks it up
 * (GET /sessions/{id}/pipeline/pickup; docs/PIPELINE-LEASES-DESIGN.md B2).
 * Interrupted: in_progress, moved there by the pipeline, held by no live
 * lease. A pipeline-only concept: never a task status.
 */
export interface PipelinePickupTask {
  task_id: string;
  /** resume: same template and version, continues at from_stage. restart: first stage, the worktree kept. */
  mode: "resume" | "restart";
  from_stage?: string;
  /** The run that last worked on it; absent when it left no usable record. */
  last_run_seq?: number;
  last_run_id?: string;
  /** The chosen template's current name and version. */
  template_name: string;
  template_version: number;
}

export interface PipelinePickup {
  /** The session's runs share one directory (current-directory isolation): pickup is less isolated. */
  shared_directory: boolean;
  tasks: PipelinePickupTask[];
}

export interface PipelineRun {
  session_id: string;
  run_seq: number;
  run_id?: string; // from pipeline.started; absent for runs from before it carried one
  started_at: string;
  ended_at?: string;
  outcome: PipelineRunOutcome;
  tasks_done: number;
  tasks_blocked: number;
  tasks_skipped: number;
  /** Excluded from the run, or stranded only by an exclusion; never makes it incomplete. */
  tasks_left_out?: number;
  cost_usd: number;
  agents?: string[];
}

// mirrors pkg/contracts/retro.go DPAStatus
export type DPAStatus = "accepted" | "rejected" | "edited";

// mirrors pkg/contracts/retro.go RemediationLayer
export type RemediationLayer =
  | "agent_config"
  | "tool_config"
  | "prompt_engineering"
  | "task_decomposition"
  | "dependency_structure"
  | "pipeline_template"
  | "human_process";

// mirrors pkg/contracts/retro.go DPA. ID is unique within its owning Retro
// only (minted "dpa_1", "dpa_2", ... server-side).
export interface DPA {
  id: string;
  problem: string;
  evidence: string;
  root_cause: string;
  remediation_layer: RemediationLayer;
  suggested_action: string;
  status: DPAStatus;
}

// mirrors pkg/contracts/retro.go Retro. `dpas` is present but can be an
// empty array (never null — Data Service always writes []DPA, never nil)
// before generation finishes; the review UI only ever renders this after
// GET /retros/{id} following retro.completed, so treat it as always
// populated at the point this UI reads it.
export interface Retro {
  id: string;
  session_ids: string[];
  user_observations?: string;
  dpas: DPA[];
  follow_up_session_id?: string;
  created_at: string;
  updated_at: string;
}

// mirrors pkg/contracts/config.go (W6.10 Settings). One global row — see
// services/data/internal/store/config.go.
export type SynthesisMode = "off" | "light" | "full";
export type AgentSelectionMode = "light" | "full";
export type ModelTier = "cheapest" | "balanced" | "best";
export type ThemeMode = "dark" | "light" | "system";
// mirrors contracts.StreamSpeed — the conversation's reveal pace. "medium"
// is retired: still accepted from an old config row, read as "fast".
export type StreamSpeed = "off" | "slow" | "fast" | "custom" | "medium";
// Generated from ui/src/tokens/palettes.yaml; pkg/contracts Palettes mirrors it.
export type { PaletteName };
// FastModelMode mirrors pkg/contracts/session.go: provider uses the default
// provider's hermetic Completer capability (zero-config), endpoint uses the
// explicit fast_model_base_url, off disables Fast Model features entirely.
export type FastModelMode = "provider" | "endpoint" | "off";

export interface FeatureFlags {
  multi_repo: boolean;
  linked_sessions: boolean;
  remote_registry: boolean;
  developer: boolean;
  /** Footprint's automation (T1/T2 cleanup, receipts, queued notes). Off by default; no Settings toggle yet. */
  footprint_auto_cleanup: boolean;
}

export interface Config {
  synthesis_mode: SynthesisMode;
  // SynthesisAutoApprove applies every synthesis proposal immediately on
  // creation instead of leaving it pending for review (power-user
  // preference, spec §4). Applies live — not in RestartRequiredFields.
  synthesis_auto_approve: boolean;
  agent_selection_mode: AgentSelectionMode;
  default_model_tier: ModelTier;
  cost_alert_cents?: number;
  // pipeline_stage_timeout_minutes bounds how long a single pipeline stage
  // (one agent invocation) may run before the engine kills it as stuck —
  // mirrors pkg/contracts/config.go's PipelineStageTimeoutMinutes. 0/absent
  // means the server-side default (30m), so this is intentionally typed
  // as a plain number, not optional: the server always returns a resolved
  // value, never a bare absence.
  pipeline_stage_timeout_minutes: number;
  // allow_sleep_during_pipelines mirrors pkg/contracts/config.go's
  // AllowSleepDuringPipelines. Negatively named so its zero value (false)
  // means "prevent sleep" for every stored config predating it; the
  // Settings checkbox binds to its negation. Read once at run launch.
  allow_sleep_during_pipelines: boolean;
  // auto_commit_messages mirrors pkg/contracts/config.go's
  // AutoCommitMessages — Settings' "Write commit messages for me": the
  // dock's Commit skips the dialog and the Fast Model drafts the message.
  // Optional: configs saved before it read as off.
  auto_commit_messages?: boolean;
  // hide_delegates_in_session_list mirrors pkg/contracts/config.go's
  // HideDelegatesInSessionList — the inverse of Settings' "Expose subagents
  // in session list". Optional and negatively named: absent shows them.
  hide_delegates_in_session_list?: boolean;
  // delegate_fade mirrors pkg/contracts/config.go's DelegateFade — Settings'
  // "Fade out subagent cards after inactivity". Absent means "10m".
  delegate_fade?: DelegateFade;
  // export_format mirrors pkg/contracts/config.go's ExportFormat — what
  // /export downloads without asking. Absent or "" asks on first use.
  export_format?: ExportFormat;

  // hidden_providers/hidden_models mirror pkg/contracts/config.go: what the
  // Launchpad's model picker leaves out (Settings' Providers card).
  // hidden_models is keyed by provider name. Absent hides nothing.
  hidden_providers?: string[];
  hidden_models?: Record<string, string[]>;

  default_workspace?: string;
  default_provider?: string;
  default_trust: SessionTrust;
  /** Launchpad "Save as my defaults" — below a workspace's own defaults, above the builtins. */
  default_dir?: string;
  /** Only applies while the session's provider is default_provider. */
  default_model?: string;
  /** Persona id, or "auto". */
  default_agent?: string;
  default_isolation?: string;
  default_template?: string;
  fast_model?: string;
  fast_model_base_url?: string;
  fast_model_api_key_env?: string;
  fast_model_mode?: FastModelMode;

  display_mode: string;
  keybindings: string;
  theme: ThemeMode;
  palette: PaletteName;
  stream_speed: StreamSpeed;
  /** Words per minute for stream_speed "custom" (contracts.MinStreamWPM–MaxStreamWPM); absent → the default pace. */
  stream_wpm?: number;
  editor_command?: string;
  /** Animation off in the UI regardless of the OS; absent/false follows prefers-reduced-motion. Never changes stream_speed. */
  reduce_motion?: boolean;

  concurrency_limit: number;
  synthesis_debounce_ms: number;
  log_retention_days: number;
  feature_flags: FeatureFlags;

  onboarding_complete: boolean;
  update_feed_url?: string;
  /** Check for updates automatically; absent means on. */
  update_auto_check?: boolean;
  /** Download a found update in the background; absent means on. */
  update_auto_download?: boolean;
  /** Notifications on this device; absent means on. */
  notifications_enabled?: boolean;

  // active_profile_id/credential_bindings mirror pkg/contracts/config.go
  // (profiles-v2). credential_bindings holds NAMES only — never values.
  active_profile_id?: string;
  credential_bindings?: string[];

  // env_mode/env_passthrough mirror pkg/contracts/config.go's EnvMode —
  // trust governs what a spawned agent can DO, env_mode governs what it can
  // SEE. env_passthrough holds parent env var NAMES only, consulted only
  // when env_mode is "isolated".
  env_mode?: EnvMode;
  env_passthrough?: string[];

  // platform is the Router host's Go runtime.GOOS ("linux", "darwin", …),
  // stamped onto every Config response by the Router — response-only, never
  // stored (PUT /config drops it). The host is what matters (it runs the
  // pipeline), so never substitute the renderer's navigator.
  platform?: string;

  // fallback_dir is the absolute folder a session starts in when nothing
  // picked one (no session dir, no workspace primary repo, no default_dir):
  // the Router's own launch cwd, which every Session Service child inherits.
  // Response-only like platform — PUT /config drops it, and profile
  // snapshots exclude it. Absent when the Router couldn't read its cwd.
  fallback_dir?: string;
}

export type EnvMode = "inherit" | "isolated";

// FastModelStatus mirrors services/router/internal/api/config.go's
// fastModelStatusResponse: the live effective mode plus, in provider mode,
// whether the resolved default provider actually supports background
// completions (provider.Completer) — the signal the Settings panel needs to
// show the "your provider doesn't support background completions" line.
export interface FastModelStatus {
  mode: FastModelMode;
  provider_name?: string;
  provider_completer: boolean;
  // Every registered provider's Fast Model support, so Settings can speak
  // to a provider picked in an unsaved draft. Absent from older Routers.
  providers?: FastModelProviderStatus[];
}

// mirrors config.go's fastModelProviderStatus: whether the provider
// implements provider.Completer and, if it declares one, what each call
// leaves behind (provider.CompleteFootprint). No footprint means the
// provider takes no stance, not that it leaves nothing.
export interface FastModelProviderStatus {
  name: string;
  completer: boolean;
  footprint?: FastModelFootprint;
}

export interface FastModelFootprint {
  leaves_session: boolean;
  cleanup?: string;
  unasked_tools?: string[];
  note?: string;
}

// mirrors pkg/contracts/profile.go ProfileSnapshot — a sparse, per-field
// capture of Config, keyed by Config's own JSON field names. Present only
// for fields captured at save time.
export type ProfileSnapshot = Record<string, unknown>;

// mirrors pkg/contracts/profile.go Profile
export interface Profile {
  id: string;
  name: string;
  description?: string;
  snapshot: ProfileSnapshot;
  system?: boolean;
  created_at: string;
  updated_at: string;
}

// mirrors providers/provider/matrix.go Behavior/Support/Level (§11 capability
// matrix) — left as plain strings rather than closed unions since the Go
// side is the single source of truth (provider.Behaviors()) and the UI
// renders whatever rows the Router hands back, not a hardcoded list.
export type ProviderBehavior = string;
export type ProviderSupport = "native" | "emulated" | "unsupported";
export type BehaviorLevel = "required" | "expected" | "optional";

// mirrors services/router/internal/api/reads.go providerInfo
export interface ProviderInfo {
  name: string;
  matrix: Record<ProviderBehavior, ProviderSupport>;
  /** Absent when the provider doesn't implement IntentEnforcer — no stance taken on any intent. */
  intents?: IntentMatrix;
  /** Whether its binary is on this machine (preflight.ProviderInstalled); absent from an older Router reads installed. */
  installed?: boolean;
  /** Why not, when installed is false, e.g. "kiro-cli not found on PATH or in known install locations". */
  not_installed_detail?: string;
}

// mirrors services/router/internal/api/reads.go behaviorInfo
export interface BehaviorInfo {
  behavior: ProviderBehavior;
  level: BehaviorLevel;
}

// GET /credentials/env-candidates — the import picklist plus the allowlist
// that produced it (prefixes as "AWS_*"), so an empty picklist can say what
// was looked for.
export interface EnvCandidates {
  candidates: string[];
  looked_for: string[];
}

// GET /imports/conversations — what POST would import (conversations mads
// doesn't already have): counts by provider and by folder, never the
// conversations themselves. looked_for names the places read, so an empty
// result can say what was looked at.
export interface ConversationImportScan {
  providers: { provider: string; count: number }[];
  /** exists=false: the folder is gone; the conversation is still imported and re-rooted when it first wakes. */
  folders: { dir: string; count: number; exists: boolean }[];
  total: number;
  already_imported: number;
  looked_for: string[];
}

// POST /imports/conversations
export interface ConversationImportResult {
  imported: number;
  skipped_existing: number;
}

// mirrors pkg/preflight/preflight.go Check
export interface PreflightCheck {
  name: string;
  healthy: boolean;
  warning?: boolean;
  detail?: string;
  fix_hint?: string;
  not_installed?: boolean;
  install_url?: string;
  install_command?: string;
  /** A tool mads works without (mergiraf): absent is a warning with install guidance, never a failure. */
  optional?: boolean;
  /** What the optional tool is for, in plain words. */
  purpose?: string;
  /** The version and path found, when present. */
  version?: string;
  path?: string;
}

/**
 * GET /harnesses — the device's harness inventory (pkg/harnessinv,
 * docs/HARNESS-DETECTION-DESIGN.md D3): every installed copy of every
 * known agent harness, and the one mads drives.
 */
export interface HarnessInventory {
  scanned_at: string;
  harnesses: Harness[];
}

export interface Harness {
  id: string;
  display_name: string;
  /** The provider mads drives this harness through; absent for one mads can only detect. */
  adapter?: string;
  bin: string;
  copies: HarnessCopy[];
  /** The path mads runs; absent when no usable copy was found. */
  chosen?: string;
  chosen_by?: "pin" | "path" | "location";
  /** The user's pin on this device, set even when it no longer resolves. */
  pin?: string;
  config_home?: string;
  config_found: boolean;
  auth?: HarnessAuthMarker[];
  notices?: HarnessNotice[];
  /** How the chosen copy is updated: a command (an explicit Update), or a note. */
  update?: {
    argv?: string[];
    manual?: string;
    /** Which of HarnessLatest.tracks this copy follows; absent for the newest release. */
    track?: string;
    /** The update deletes the version it replaces, even while sessions run it (Homebrew). */
    removes_old?: boolean;
  };
}

/** GET /harnesses/updates: the newest released version per harness id. */
export interface HarnessLatest {
  version?: string;
  checked_at?: string;
  error?: string;
  source?: string;
  /** Newest versions on tracks behind the newest release: Homebrew, a stable channel. */
  tracks?: Record<string, HarnessLatest>;
}

/**
 * POST /harnesses/{id}/update and its long-poll GET ?action=&after=: the
 * update as a host action bound to whoever started it.
 */
export interface HarnessUpdateAction {
  id: string;
  version: number;
  ended: boolean;
  job: HarnessUpdateJob;
  /** Why it was cancelled, when it was. */
  reason?: string;
}

/** One explicit update of the chosen copy. */
export interface HarnessUpdateJob {
  harness: string;
  argv: string[];
  state: "running" | "succeeded" | "failed";
  started_at: string;
  finished_at?: string;
  from_version?: string;
  to_version?: string;
  output?: string;
  error?: string;
}

export interface HarnessCopy {
  path: string;
  realpath: string;
  also_at?: string[];
  /** How it was found: on PATH, at a known install location, a reported-only copy, or the pin. */
  source: "path" | "location" | "copy" | "pin" | "bin_dir";
  /** A reported-only copy's role, e.g. "claude-desktop" (its own sign-in) or "codex-daemon". */
  role?: string;
  /** Install channel, e.g. "claude-native", "codex-standalone", "goose-desktop". */
  channel?: string;
  /** A desktop GUI app's executable: never run, never chosen. */
  desktop_app?: boolean;
  size: number;
  mod_time: string;
  version?: string;
  version_output?: string;
  version_error?: string;
  /** Why mads won't run this copy at all (e.g. hermes without its dependency install). */
  unusable?: string;
  chosen?: boolean;
}

export interface HarnessAuthMarker {
  file: string;
  /** "signed_in" or "configured". */
  means: string;
  found: boolean;
  note?: string;
}

export interface HarnessNotice {
  code:
    | "versions_differ"
    | "pin_missing"
    | "only_desktop_app"
    | "config_without_binary"
    | "version_untried"
    | "version_failing"
    | string;
  text: string;
}

// Body for POST /agents/generate — moved here from useAgentGeneration.ts so
// client.ts can reference it.
export interface GenerateAgentBody {
  description?: string;
  title?: string;
  session_id?: string;
  task_id?: string;
}

// Response body for POST /capabilities/:id/diagnose — moved here from
// DiagnosePanel.tsx so client.ts can reference it.
export interface DiagnoseResult {
  healthy: boolean;
  reason?: string;
  suggestions: string[];
}

// mirrors pkg/buildinfo Info (services/router/internal/api/version.go)
export interface VersionInfo {
  /** The lowest Electron shell API these services work with (pkg/shellapi); absent from an older Router. */
  shell_api?: number;
  /** "v0.4.0", "v0.4.0-3-g561a23b", "…-dirty" (active work), or "unstamped". */
  version: string;
  commit?: string;
  commit_time?: string;
  /** Built with uncommitted edits to tracked files (active work). */
  dirty: boolean;
  /** The version came from scripts/version.sh. */
  stamped: boolean;
}

/** A device's mads version against this one's (pkg/buildinfo Compare). Only "different" warns. */
export type VersionCompare = "same" | "different" | "peer_active_work" | "local_active_work" | "unknown";

// mirrors the Router's updateCheck (services/router/internal/api/update.go),
// POST /update/check and GET /update/status's `check`. Detail carries a
// human-readable reason when the manifest couldn't be reached or checked,
// never an HTTP error (§14.3's "never a hard error" contract).
export interface UpdateCheckResult {
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  notes?: string;
  detail?: string;
  /** This Router is a dev, unstamped or dirty build; updates are for releases. */
  dev_build?: boolean;
  /** The manifest lists an app package for this platform (decision 18). */
  app_update_available?: boolean;
  app_release_url?: string;
  checked_at?: string;
}

export type UpdateStagePhase = "idle" | "downloading" | "staged" | "failed";

export interface UpdateStage {
  phase: UpdateStagePhase;
  /** While downloading: the services or the app package. */
  part?: "services" | "app";
  version?: string;
  done: number;
  total: number;
  detail?: string;
}

/** mirrors pkg/upctl Busy: what keeps a when-idle switch waiting. */
export interface UpdateBusy {
  turns: number;
  pipeline_tasks: number;
}

export type UpdateSwitchPhase = "waiting_idle" | "countdown" | "switching" | "done" | "rolled_back" | "failed";

/** mirrors pkg/upctl SwitchState, as `mads up` reports it. */
export interface UpdateSwitchState {
  phase: UpdateSwitchPhase;
  to: string;
  from?: string;
  mode?: UpdateMode;
  busy?: UpdateBusy;
  detail?: string;
  /** Peers that didn't answer a hello once the new services were up (a warning, never a rollback). */
  warnings?: string[];
  at: string;
  /** The paired device that asked for this update (decision 25); absent for this device's own user. */
  by?: UpdateBy;
  requested_at?: string;
  /**
   * In phase "countdown": the window counts down countdown_seconds and answers
   * with answerUpdateCountdown; `mads up` goes ahead at deadline regardless.
   */
  deadline?: string;
  countdown_seconds?: number;
  /** In a done or rolled_back phase: the Update Service has written its milestone event. */
  recorded?: boolean;
}

/** mirrors pkg/upctl By: the paired device an update was asked for by. */
export interface UpdateBy {
  device: string;
  name?: string;
}

export type UpdateMode = "when_idle" | "now";

/** mirrors pkg/upctl Request. */
export interface UpdateRequest {
  name: string;
  mode: UpdateMode;
  requested_at: string;
  by?: UpdateBy;
}

/** What the shell should do about the app package (services/update app.go). */
export type UpdateAppAction = "" | "download" | "install" | "relaunch";

/** GET /update/status's `app`; null without a shell (headless, or a dev run). */
export interface UpdateAppStatus {
  /** appimage, deb or mac (none never appears). */
  kind: string;
  /**
   * "services" for an app from before the update bridge (rc.3 and earlier):
   * it can't install itself, so the Update Service replaces its file
   * (POST /update/app/install). Absent: the shell installs itself.
   */
  installer?: "services";
  current_version?: string;
  /** The running shell's API, and what the release being staged requires. */
  shell_api?: number;
  shell_api_required?: number;
  needs_newer_app?: boolean;
  target_version?: string;
  staged_version?: string;
  staged_path?: string;
  action: UpdateAppAction;
  /** The app can't be updated from here (a failed download, or no package); detail says why. */
  failed?: boolean;
  detail?: string;
  release_url?: string;
}

/** GET /update/status. */
export interface UpdateStatus {
  current_version: string;
  manifest_url: string;
  check: UpdateCheckResult | null;
  stage: UpdateStage;
  supervisor: { present: boolean; version?: string; switch: UpdateSwitchState | null };
  pending_request: UpdateRequest | null;
  busy: UpdateBusy;
  /** Absent from an older Update Service. */
  app?: UpdateAppStatus | null;
  /** The last verified check, kept across restarts; null until one has verified. Absent from an older Update Service. */
  newest_known?: UpdateNewestKnown | null;
  /** This is a release build and the newest known release is newer than it (dev builds are never behind). Absent from an older Update Service. */
  newest_newer?: boolean;
}

export interface UpdateNewestKnown {
  version: string;
  checked_at: string;
  manifest_url: string;
  notes?: string;
}

/**
 * POST /sessions/{id}/model's response (contracts.SetSessionModelResponse).
 * The model is persisted on `session` whatever happens to the live agent, so
 * a later restart always picks up the choice.
 *
 * `queued` is about the process running right now: false means it was cycled
 * onto the new model immediately, true means a turn was in flight and the
 * switch is parked until that turn ends — a model change never interrupts an
 * agent mid-turn. The UI says which of the two happened instead of claiming
 * the switch always took effect.
 */
export type SetSessionModelResponse = {
  session: Session;
  queued: boolean;
  /** Set when the new model doesn't take the session's effort level: the Router cleared it (back to the harness default) and names the level dropped. */
  effort_cleared?: string;
};

/**
 * POST /sessions/{id}/effort's response (contracts.SetSessionEffortResponse).
 * The level is persisted on `session`; `queued` means what it does for a
 * model switch — it applies when the in-flight turn ends.
 */
export type SetSessionEffortResponse = {
  session: Session;
  queued: boolean;
};

/**
 * A session.trust_changed payload (contracts.TrustChange): POST
 * /sessions/{id}/trust moved the level from → to. `restarted` is true when a
 * live agent was bounced onto it; false means it applies at the next start
 * (nothing was running, or the bounce failed — `restart_error` says why).
 * Levels are plain strings here on purpose: the log outlives any one
 * version's SessionTrust union, and an unknown level still has to render.
 */
export type TrustChange = {
  from: string;
  to: string;
  restarted: boolean;
  restart_error?: string;
};

// ---------------------------------------------------------------------------
// Footprint (docs/FOOTPRINT-DESIGN.md) — mirrors pkg/contracts/footprint.go.
// ---------------------------------------------------------------------------

export type FootprintSafety = "safe" | "review" | "keep" | "checkout";
export type FootprintVerdictKind = "in_main" | "equivalent" | "kept" | "diverged" | "not_in_main" | "unknown";
export type FootprintCheckId = "ancestor" | "landed" | "patch_id" | "squash" | "merge_tree" | "contained";
export type FootprintOwnerKind = "session" | "task" | "subagent" | "unknown" | "none";
export type FootprintReason =
  | "uncommitted"
  | "locked"
  | "live_session"
  | "live_process"
  | "unlanded"
  | "kept_by_review"
  | "diverged"
  | "too_new"
  | "shallow";
export type FootprintCleanupMode = "remove" | "clear_artifacts" | "clear_rebuildables";
/** Host of a branch in the History tree: a branch name, "" (central) or "@before_rewrite". */
export type FootprintHost = string;
export const FOOTPRINT_HOST_CENTRAL = "";
export const FOOTPRINT_HOST_BEFORE_REWRITE = "@before_rewrite";

export interface FootprintTotal {
  bytes: number;
  items: number;
  folders: number;
}

export interface FootprintTotals {
  safe: FootprintTotal;
  review: FootprintTotal;
  keep: FootprintTotal;
  checkout: FootprintTotal;
}

export interface Footprint {
  repos: FootprintRepo[];
  totals: FootprintTotals;
  scanned_at: string;
  scanning: boolean;
  notes?: string[];
}

export interface FootprintCentral {
  ref: string;
  local: string;
  source: "origin_head" | "guessed" | "local_only";
  ahead: number;
  behind: number;
  fetched_at?: string;
  fetch_error?: string;
  /** Ref's tip when scanned. */
  sha?: string;
}

export interface FootprintSpan {
  start: string;
  end: string;
}

export interface FootprintRepoHistory {
  main_start: string;
  before_rewrite?: FootprintSpan;
}

export interface FootprintRepo {
  path: string;
  name: string;
  central: FootprintCentral;
  checked_out?: string;
  items: FootprintItem[];
  history: FootprintRepoHistory;
  /** A shallow clone: verdicts beyond ancestry are unreliable, so nothing there is safe unless in main. */
  shallow?: boolean;
  error?: string;
}

export interface FootprintFolder {
  path: string;
  primary?: boolean;
  /** -1 while not yet measured. */
  bytes: number;
  rebuildable_bytes: number;
  /** Newest write in the folder outside .git and node_modules (RFC 3339). */
  last_write_at?: string;
  dirty: number;
  locked?: boolean;
  missing?: boolean;
}

export interface FootprintOwner {
  kind: FootprintOwnerKind;
  session_id?: string;
  session_name?: string;
  active?: boolean;
  /** The owning session was deleted; the touch ledger still names it. */
  deleted?: boolean;
  /** How mads knows who made it; absent when it doesn't. */
  traced_by?: "hint" | "ledger" | "commit" | "harness_name";
}

export interface FootprintCheck {
  id: FootprintCheckId;
  status: "pass" | "fail" | "na";
  detail?: string;
}

export interface FootprintVerdict {
  kind: FootprintVerdictKind;
  checks: FootprintCheck[];
  kept_by?: string;
  kept_by_end?: string;
  ahead: number;
  conflicts?: string[];
}

export interface FootprintArtifact {
  path: string;
  kind: "log" | "test_output";
  bytes: number;
}

export interface FootprintHistory {
  host: FootprintHost;
  fork_at: string;
  rejoin_at?: string;
  fast_forward?: boolean;
  same_as?: string;
}

export interface FootprintItem {
  id: string;
  branch: string;
  tip: string;
  tip_at: string;
  /** When the branch last moved (newest reflog entry, else worktree admin dir mtime, else tip time); the 24h age guard measures from here. */
  moved_at: string;
  subject: string;
  folder?: FootprintFolder;
  owner: FootprintOwner;
  verdict: FootprintVerdict;
  /** A branch nobody committed to (its reflog has only the creation entry). */
  bookmark?: boolean;
  safety: FootprintSafety;
  reasons?: FootprintReason[];
  artifacts?: FootprintArtifact[];
  history: FootprintHistory;
}

export interface FootprintCompare {
  a: string;
  b: string;
  only_a: number;
  only_b: number;
  shared: number;
  merge_base?: string;
  part_at?: string;
}

export interface FootprintCleanupRequest {
  mode: FootprintCleanupMode;
  items: string[];
  confirm_review?: boolean;
  /** Also remove a folder whose only blocker is uncommitted files: they are deleted for good (the tip is still archived). */
  discard_uncommitted?: boolean;
  /** Item id → fingerprint of the uncommitted state the user was shown (FootprintBag.uncommitted); only a matching folder is discarded. */
  uncommitted_fingerprints?: Record<string, string>;
}

export interface FootprintCleanupStep {
  id: string;
  repo: string;
  branch: string;
  folder?: string;
  paths?: string[];
  bytes: number;
  archive_ref?: string;
  safety: FootprintSafety;
  /** Uncommitted files this step deletes for good (not archived). */
  discards_uncommitted?: number;
}

export interface FootprintSkip {
  id: string;
  reason: string;
}

export interface FootprintDependent {
  keeper: string;
  count: number;
}

export interface FootprintCleanupPlan {
  mode: FootprintCleanupMode;
  actions: FootprintCleanupStep[];
  skipped: FootprintSkip[];
  bytes: number;
  folders: number;
  branches: number;
  discards: number;
  dependents?: FootprintDependent[];
  /** Uncommitted files that will be deleted for good (only with discard_uncommitted). */
  discards_uncommitted?: number;
  repos: number;
}

export interface FootprintCleanupResult {
  done: FootprintCleanupStep[];
  skipped: FootprintSkip[];
  bytes: number;
}

export interface FootprintArchived {
  repo: string;
  branch: string;
  ref: string;
  tip: string;
  subject: string;
  archived_at: string;
  expires_at: string;
}

// GET /footprint/plan — mirrors pkg/contracts/footprint_plan.go.

/** t1 clear rebuildables; t2 remove (in main); card = Needs you; absent = nothing shown or done. */
export type FootprintTier = "t1" | "t2" | "card" | "absent";
export type FootprintCardKind = "in_main" | "still_going" | "nobody_claims";
/** The T3 job's answer; "" (absent) until checked. */
export type FootprintCardAnswer = "yes" | "mostly" | "partly" | "no";

export interface FootprintAsk {
  available: boolean;
  /** Shown under the disabled button; absent when available. */
  reason?: string;
}

export interface FootprintCard {
  kind: FootprintCardKind;
  /** True until the T3 job answers (always for in_main today). */
  needs_check: boolean;
  answer?: FootprintCardAnswer;
  evidence?: string;
  primary: "clean_up" | "keep";
  ask: FootprintAsk;
  /** A nobody_claims card whose work is already in main (no session made it). */
  in_main?: boolean;
  /** Ask the session's progress; absent when never asked. */
  ask_state?: FootprintAskState;
}

export type FootprintAskStatus = "waiting" | "replied" | "unclear" | "no_reply" | "failed";
export type FootprintReplyAnswer = "ship" | "drop" | "keep";

/** Mirrors contracts.FootprintAskState. */
export interface FootprintAskState {
  status: FootprintAskStatus;
  session_id: string;
  asked_at: string;
  /** Set when status is "replied". */
  reply_answer?: FootprintReplyAnswer;
  reply_text?: string;
  /** Why, for "failed". */
  reason?: string;
}

/** One row of the overview's Cleaned up (GET /footprint/receipts); mirrors contracts.FootprintReceipt. */
export interface FootprintReceipt {
  /** Row id; POST /footprint/receipts/undo names it. */
  id?: number;
  repo: string;
  bag_key: string;
  name: string;
  /** The owning session, when there was one (it may since have been deleted). */
  session_id?: string;
  /** Groups the row ("From <session>"); empty for build caches. */
  session_name: string;
  found_in_main_at?: string;
  untouched_days?: number;
  kind: "removed" | "cleared_rebuildables";
  bytes: number;
  cleaned_at: string;
  /** The archived tips Undo restores; empty for cleared_rebuildables. */
  archive_refs: string[];
  /** Zero time ("0001-…") when there is nothing to undo. */
  undoable_until: string;
  /** When Undo restored the work; absent while it stands. */
  undone_at?: string;
}

/** Why POST /footprint/receipts/undo refused (409). */
export type FootprintUndoReason =
  | "nothing_to_undo"
  | "already_undone"
  | "expired"
  | "name_taken"
  | "archive_gone"
  | "repo_unknown";

/** POST /footprint/receipts/undo: restored, or refused with a reason (resolves for a refusal too). */
export type FootprintUndoResult =
  | { undone: true; receipt: FootprintReceipt; restored: string[] }
  | { undone: false; reason: FootprintUndoReason; error: string; branches?: string[] };

/** One piece of work (never called a bag in the UI), or "t1:<folder>" for a folder's rebuildables. */
export interface FootprintBag {
  /** Root branch name, or "t1:<folder path>". With repo, a Keep's bag_key. */
  key: string;
  repo: string;
  /** What the work does, in a user's words; written by the T3 job, absent until named. */
  name?: string;
  /** Item IDs, root first. Checkout items are never members. */
  members: string[];
  owner: FootprintOwner;
  bytes: number;
  /** Member branch → tip sha: the Keep key. */
  tips: Record<string, string>;
  /** Zero time ("0001-…") when unknown. */
  untouched_since: string;
  tier: FootprintTier;
  /** "remove" (t2), "clear_rebuildables" (t1), or absent. */
  action?: FootprintCleanupMode;
  card?: FootprintCard;
  absent_reason?: string;
  warnings?: string[];
  /** Member item id → fingerprint of its folder's uncommitted state when the plan was built. */
  uncommitted?: Record<string, string>;
}

export interface FootprintPlan {
  bags: FootprintBag[];
  scanned_at: string;
  notes?: string[];
}
/** Where a session lives in mesh mode (contracts.SessionHost). */
export interface SessionHost {
  name: string;
  self: boolean;
  peer_id?: string;
  /** False when the peer couldn't be read just now: its rows are last-known. */
  reachable: boolean;
}

/**
 * A peer's live state as the Router sees it (contracts.PeerReachability).
 * "unpaired": no device key is pinned for it here, so it is never dialled.
 */
export type PeerReachability = "unknown" | "connected" | "unreachable" | "denied" | "version_mismatch" | "unpaired" | "no_shared_network";

/** GET /peers row: a device this node views, plus its live state. */
export interface PeerStatus {
  id: string;
  name: string;
  /** Its pinned device key (absent on a row from before pairing): its sigil's pattern. */
  fingerprint?: string;
  /** What it reports about itself, as its hello last said. */
  remote?: PeerRemote;
  dns_name?: string;
  mesh_url: string;
  hidden?: boolean;
  created_at: string;
  updated_at: string;
  reachability: PeerReachability;
  reason?: string;
  rtt_ms?: number;
  mads_commit?: string;
  /** The device's stamped mads version, from its last hello; absent from an older one. */
  mads_version?: string;
  version_compare?: VersionCompare;
  access?: string[];
  checked_at?: string;
}

