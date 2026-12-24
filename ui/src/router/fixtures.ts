import type { RouterClient, SessionEventSource } from "./client";
import { EVENTS_BATCH_LIMIT } from "./eventPages";
import { isLiveDelegate } from "./delegateLive";
import type {
  GitStateRevalidate,
  RequestOptions,
  SessionReposAnswer,
} from "./client";
import {
  abortError,
  checkLinkSessionIds,
  CommitRefusedError,
  MoveRefusedError,
  RouterValidationError,
  SignInRefusedError,
} from "./client";
import { FakeEventSource } from "./testFakeEventSource";
import type {
  Footprint,
  FootprintArchived,
  FootprintCleanupPlan,
  FootprintCleanupRequest,
  FootprintCleanupResult,
  FootprintCompare,
  FootprintBag,
  FootprintPlan,
  FootprintReceipt,
  FootprintUndoResult,
  GitStatePart,
  GitStateUpdatedPayload,
  Attachment,
  HeldUpdate,
  HeldUpdates,
  Delegate,
  DelegateTranscript,
  DelegateState,
  AttachmentOwner,
  SendResult,
  Agent,
  CapabilitySuggestion,
  AgentLeaderboardEntry,
  BehaviorInfo,
  Capability,
  CapabilitySummary,
  CapabilityUsage,
  Commit,
  CommitDraft,
  CommitError,
  CommitPlan,
  CommitRequest,
  MoveError,
  MoveFolder,
  MoveRequest,
  MoveResult,
  PushPreview,
  LandPreview,
  LandRequest,
  RepoWorktree,
  SessionRepoState,
  PushRequest,
  PushResult,
  PushTarget,
  CommitResult,
  Config,
  CostMetrics,
  DiagnoseResult,
  ConversationImportResult,
  ConversationImportScan,
  EnvCandidates,
  Envelope,
  FastModelStatus,
  FileChange,
  FileDiff,
  ChangeBaselineId,
  ChangeSet,
  ChangedFile,
  DeleteScratchResult,
  GenerateAgentBody,
  Link,
  LinkRequest,
  LandResult,
  Mentionable,
  Model,
  ModelCatalog,
  Note,
  NoteType,
  PermissionRequest,
  QueuedMessage,
  SessionPermissionRequest,
  PipelinePickup,
  PipelineRun,
  PreflightCheck,
  HarnessInventory,
  Harness,
  HarnessLatest,
  HarnessUpdateAction,
  HarnessUpdateJob,
  Profile,
  Proposal,
  Provider,
  ProviderInfo,
  RegistryEntry,
  Retro,
  Session,
  SessionAuth,
  SignIn,
  SignInForwardRequest,
  SessionDefaults,
  DirCompletion,
  SessionReport,
  SessionTrust,
  SetSessionEffortResponse,
  SetSessionModelResponse,
  StreamEvent,
  Task,
  TaskOutcomes,
  TaskStatus,
  Template,
  TemplateValidationResult,
  ToolDiff,
  TranscriptMessage,
  TranscriptPage,
  UndoCommitResult,
  UpdateCheckResult,
  UpdateMode,
  UpdateStatus,
  VersionInfo,
  Workspace,
  WorktreeStatus,
  CreateSessionPayload,
  SessionValidation,
} from "./types";
import { PRESET_GRANTS } from "./types";

export const fixtureLinks: Link[] = [];

/** Settles as `p`, or rejects with an AbortError once `signal` aborts — as fetch does. */
function abortable<T>(p: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return p;
  if (signal.aborted) return Promise.reject(abortError());
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(abortError());
    signal.addEventListener("abort", onAbort, { once: true });
    p.then(resolve, reject).finally(() =>
      signal.removeEventListener("abort", onAbort),
    );
  });
}

export const fixtureSessions: Record<string, Session> = {
  "session-active": {
    id: "session-active",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Add retry backoff to the ingest worker",
    activity: "active",
    workspace: "mads",
    provider: "claudecode",
    model: "claude-sonnet-5",
    agent: "autonomous-executor",
    worktree_branch: "mads/tsk_retry-backoff",
  },
  "session-inactive": {
    id: "session-inactive",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Investigate flaky metrics query test",
    activity: "inactive",
    workspace: "mads",
    provider: "claudecode",
    model: "claude-sonnet-5",
    agent: "investigator",
    worktree_branch: "mads/tsk_flaky-metrics",
    summary:
      "## Accomplished\n\nReproduced the flake locally by pinning the test clock; " +
      "traced it to a race between the query view refresh and the event log " +
      "writer.\n\n## Decisions\n\nAdd a `FOR UPDATE` fence around the refresh " +
      "rather than serializing writers globally.\n\n## Remaining\n\nWrite a " +
      "regression test that exercises the race under `-race`.",
  },
  // Files tab demo sessions (W6.5) — see fixtureFileChanges/fixtureCommits
  // below for their change/commit data.
  "session-files-clean": {
    id: "session-files-clean",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Add retry backoff to the ingest worker",
    activity: "inactive",
    workspace: "mads",
    worktree_branch: "mads/tsk_retry-backoff",
    worktree_dir: "/home/drew/.mads/worktrees/ses_x/tsk_retry-backoff",
  },
  "session-files-observed": {
    id: "session-files-observed",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Investigate flaky metrics query test",
    activity: "inactive",
    workspace: "mads",
    worktree_branch: "mads/tsk_flaky-metrics",
    worktree_dir: "/home/drew/.mads/worktrees/ses_x/tsk_flaky-metrics",
  },
  "session-files-conflict": {
    id: "session-files-conflict",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Rename Session.Trust to Session.TrustLevel",
    activity: "inactive",
    workspace: "mads",
    worktree_branch: "mads/tsk_contract-rename",
    worktree_dir: "/home/drew/.mads/worktrees/ses_x/tsk_contract-rename",
  },
  // Double-empty-state fixture: no file changes, no commits (ui/src/files/
  // HANDOFF.md §7).
  "session-files-empty": {
    id: "session-files-empty",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Nothing recorded yet",
    activity: "inactive",
    workspace: "mads",
  },
  // Pipeline-only fixture: commits recorded, no observed working changes —
  // the case this task's root cause was about (ui/src/files/HANDOFF.md §7/§10).
  "session-files-commits-only": {
    id: "session-files-commits-only",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Pipeline-only maintenance run",
    activity: "inactive",
    workspace: "mads",
  },
  // Retro surface (W6.7) — a retro-generated follow-up session, so the
  // picker's "Retro-generated" kind filter has a fixture to match on.
  "session-retro-generated": {
    id: "session-retro-generated",
    created_at: "2026-07-14T00:00:00Z",
    updated_at: "2026-07-14T00:00:00Z",
    last_turn_at: "2026-07-14T00:00:00Z",
    name: "Follow-up: retry backoff DPAs",
    activity: "inactive",
    workspace: "mads",
    tags: ["retro"],
    retro_id: "retro-1",
  },
};

export const fixtureTranscripts: Record<string, TranscriptMessage[]> = {
  "session-active": [
    { role: "user", text: "Add retry backoff to the ingest worker, please." },
    {
      role: "agent",
      text:
        "Sure — I'll look at `services/data/internal` for the ingest path " +
        "and add exponential backoff around the retry loop.",
    },
    {
      role: "tool",
      tool: {
        name: "Read",
        path: "services/data/internal/ingest.go",
        input: { file_path: "services/data/internal/ingest.go" },
      },
    },
    {
      role: "tool",
      tool: {
        name: "Edit",
        path: "services/data/internal/ingest.go",
        input: {
          file_path: "services/data/internal/ingest.go",
          old_string: "time.Sleep(retryDelay)",
          new_string: "time.Sleep(backoff.Next())",
        },
      },
    },
    {
      role: "agent",
      text:
        "Done — retries now back off exponentially with jitter, capped at " +
        "30s. Ran `go test ./services/data/...` and it's green.",
    },
  ],
  "session-inactive": [
    { role: "user", text: "The metrics query test flakes about 1 in 20 runs." },
    {
      role: "agent",
      text: "I'll reproduce it under `-race` with a pinned clock first.",
    },
  ],
};

export const fixtureMentionables: Mentionable[] = [
  {
    id: "skill:code-review",
    kind: "skill_doc",
    label: "code-review",
    detail: "Review the current diff for correctness bugs",
  },
  {
    id: "skill:deep-research",
    kind: "skill_doc",
    label: "deep-research",
    detail: "Multi-source, fact-checked research report",
  },
  {
    id: "session:session-inactive",
    kind: "session_summary",
    label: "Investigate flaky metrics query test",
    detail: "session summary",
  },
  {
    id: "steering:go-style",
    kind: "steering_file",
    label: "go-style.md",
    detail: "workspace steering file",
  },
];

export const fixtureCapabilities: CapabilitySummary[] = [
  {
    id: "cap-code-review",
    name: "code-review",
    type: "skill",
    description: "Review the current diff for bugs and cleanups",
    healthy: true,
  },
  {
    id: "cap-verify",
    name: "verify",
    type: "skill",
    description: "Exercise a change end-to-end and observe behavior",
    healthy: true,
  },
  {
    id: "cap-github",
    name: "github",
    type: "mcp",
    description: "Issue/PR read + comment access",
    healthy: false,
  },
  {
    id: "cap-security-review",
    name: "security-review",
    type: "skill",
    description: "Adversarial review for OWASP-class issues",
    healthy: false,
  },
];

// Full Capability shape (Library editor / CapabilityPickerField registry) —
// same names as fixtureCapabilities above, which is the CapabilitySummary
// subset used by the / command palette.
export const fixtureCapabilityRegistry: Capability[] = fixtureCapabilities.map(
  (c) => ({
    id: c.id,
    name: c.name,
    description: c.description,
    type: c.type,
    config:
      c.type === "mcp" ? { command: c.name } : { path: `skills/${c.name}` },
    health: { healthy: c.healthy },
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  }),
);

export const fixtureWorkspaces: Workspace[] = [
  {
    id: "ws-mads",
    name: "mads",
    description: "The mads monorepo",
    defaults: {},
    capabilities: ["code-review"],
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  },
];

// Retro surface (W6.7) fixture — three DPAs deliberately span 3 different
// remediation_layer values and both accepted/rejected statuses, so a single
// fixture exercises DPACard's kind-agnostic rendering and gives the
// chip-toggle test a pre-rejected DPA to flip back to accepted, not just an
// accepted-to-rejected path.
export const fixtureRetro: Retro = {
  id: "retro-1",
  session_ids: ["session-active", "session-inactive"],
  user_observations:
    "Retries kept looping without backoff; flaky test masked a real race.",
  dpas: [
    {
      id: "dpa_1",
      problem: "Ingest worker retried without backoff, hammering the queue.",
      evidence: "session-active transcript, tool_use Edit at ingest.go:42",
      root_cause: "No backoff policy configured on the retry loop.",
      remediation_layer: "tool_config",
      suggested_action:
        "Default all retry loops to exponential backoff with jitter.",
      status: "accepted",
    },
    {
      id: "dpa_2",
      problem: "Flaky test masked a real refresh/writer race.",
      evidence: "session-inactive transcript, pinned-clock repro",
      root_cause: "No FOR UPDATE fence around the metrics view refresh.",
      remediation_layer: "prompt_engineering",
      suggested_action:
        "Steer investigator agents to add a regression test under -race before closing.",
      status: "rejected",
    },
    {
      id: "dpa_3",
      problem: "No workspace convention for retry policies.",
      evidence: "Both DPAs above stem from ad hoc retry code.",
      root_cause:
        "Missing workspace-level steering file for retry/backoff conventions.",
      remediation_layer: "human_process",
      suggested_action:
        "Add a retry-policy steering file and reference it from agent prompts.",
      status: "accepted",
    },
  ],
  created_at: "2026-07-14T12:00:00Z",
  updated_at: "2026-07-14T12:05:00Z",
};

export const fixtureRetroList: Retro[] = [fixtureRetro];

// mirrors pkg/contracts/task.go, covering every case a reviewer needs to see
// without a real backend (ui/src/tasks/HANDOFF.md §3): a plain ready task, an
// in_progress task, a dependency-queued blocked task (dep not done — renders
// calm), a needs-human blocked task (no deps — renders red), a needs_review
// task, a done task, one draft task with a draft note, and a small 2-task
// dependency cycle (for graph cycle-highlighting review).
export const fixtureTasks: Task[] = [
  {
    id: "tsk_ready",
    session_id: "session-active",
    status: "ready",
    labels: ["backend"],
    retry_count: 0,
    created_at: "2026-07-01T10:00:00Z",
    updated_at: "2026-07-01T10:00:00Z",
    title: "Add retry backoff to the ingest worker",
    description: "Exponential backoff with jitter, capped at 30s.",
    source: "user",
  },
  {
    id: "tsk_in_progress",
    session_id: "session-active",
    status: "in_progress",
    retry_count: 0,
    created_at: "2026-07-01T10:05:00Z",
    updated_at: "2026-07-01T10:05:00Z",
    title: "Write regression test for the retry race",
    source: "user",
  },
  {
    id: "tsk_dep_not_done",
    session_id: "session-active",
    status: "ready",
    retry_count: 0,
    created_at: "2026-07-01T09:00:00Z",
    updated_at: "2026-07-01T09:00:00Z",
    title: "Design the retry policy",
    source: "user",
  },
  {
    id: "tsk_queued",
    session_id: "session-active",
    status: "blocked",
    dependencies: ["tsk_dep_not_done"],
    retry_count: 0,
    created_at: "2026-07-01T10:10:00Z",
    updated_at: "2026-07-01T10:10:00Z",
    title: "Roll retry backoff out to the export worker",
    description: "Waiting on the ingest worker's policy to be finalized.",
    source: "user",
  },
  {
    id: "tsk_needs_human",
    session_id: "session-active",
    status: "blocked",
    retry_count: 2,
    created_at: "2026-07-01T09:30:00Z",
    updated_at: "2026-07-01T09:45:00Z",
    title: "Rotate the staging database credentials",
    description:
      "Blocked: needs a human to approve the credential rotation window.",
    source: "user",
  },
  {
    id: "tsk_needs_review",
    session_id: "session-active",
    status: "needs_review",
    retry_count: 0,
    created_at: "2026-07-01T08:00:00Z",
    updated_at: "2026-07-01T11:00:00Z",
    title: "Add exponential backoff config to the ingest worker",
    source: "user",
  },
  {
    id: "tsk_done",
    session_id: "session-active",
    status: "done",
    retry_count: 0,
    created_at: "2026-06-30T12:00:00Z",
    updated_at: "2026-06-30T18:00:00Z",
    title: "Add retry metrics dashboard",
    source: "user",
  },
  {
    id: "tsk_draft",
    session_id: "session-active",
    status: "ready",
    retry_count: 0,
    created_at: "2026-07-01T11:30:00Z",
    updated_at: "2026-07-01T11:30:00Z",
    title: "Add circuit breaker around the ingest retry loop",
    draft: true,
    source: "synthesizer",
    notes: [
      {
        id: 1,
        type: "risk",
        content:
          "Might mask a persistent upstream outage if the breaker never resets.",
        source: "synthesizer",
        status: "draft",
        timestamp: "2026-07-01T11:30:00Z",
      },
    ],
  },
  {
    id: "tsk_cycle_a",
    session_id: "session-active",
    status: "blocked",
    dependencies: ["tsk_cycle_b"],
    retry_count: 0,
    created_at: "2026-07-01T12:00:00Z",
    updated_at: "2026-07-01T12:00:00Z",
    title: "Cycle A",
    source: "user",
  },
  {
    id: "tsk_cycle_b",
    session_id: "session-active",
    status: "blocked",
    dependencies: ["tsk_cycle_a"],
    retry_count: 0,
    created_at: "2026-07-01T12:00:00Z",
    updated_at: "2026-07-01T12:00:00Z",
    title: "Cycle B",
    source: "user",
  },
  // Files tab commit-chip fixtures (ui/src/files/HANDOFF.md §6) — matches
  // fixtureCommits' task_ids below, so the Files tab's task-title lookup
  // has something real to resolve.
  {
    id: "tsk_retry-backoff",
    session_id: "session-files-clean",
    status: "done",
    retry_count: 0,
    created_at: "2026-07-14T09:00:00Z",
    updated_at: "2026-07-14T10:06:00Z",
    title: "Ingest worker resilience",
    source: "user",
  },
  {
    id: "tsk_flaky-metrics",
    session_id: "session-files-observed",
    status: "in_progress",
    retry_count: 0,
    created_at: "2026-07-14T10:30:00Z",
    updated_at: "2026-07-14T11:08:00Z",
    title: "Investigate flaky metrics filtering",
    source: "user",
  },
  {
    id: "tsk_contract-rename",
    session_id: "session-files-conflict",
    status: "needs_review",
    retry_count: 0,
    created_at: "2026-07-14T11:45:00Z",
    updated_at: "2026-07-14T12:01:00Z",
    title: "Rename Session.Trust contract field",
    source: "user",
  },
];

// Synthesis proposal cards (Context Rail) — one of each ProposalType, all
// "proposed" (spec §4's default pending-review state).
export const fixtureProposals: Proposal[] = [
  {
    id: "prop_new_task",
    session_id: "session-active",
    type: "create_task",
    status: "proposed",
    task: {
      title: "Add a metrics counter for retry exhaustion",
      description:
        "The ingest worker gives up silently after max retries — nothing pages on it.",
    },
    source: "synthesizer",
    created_at: "2026-07-14T12:00:00Z",
    updated_at: "2026-07-14T12:00:00Z",
  },
  {
    id: "prop_note",
    session_id: "session-active",
    type: "add_note",
    status: "proposed",
    task_id: "tsk_in_progress",
    note: {
      type: "risk",
      content:
        "The retry race repro relies on a pinned test clock — flaky under -race.",
    },
    source: "synthesizer",
    created_at: "2026-07-14T12:01:00Z",
    updated_at: "2026-07-14T12:01:00Z",
  },
  {
    id: "prop_update",
    session_id: "session-active",
    type: "update_task",
    status: "proposed",
    task_id: "tsk_ready",
    update: {
      acceptance_criteria:
        "Backoff caps at 30s; jitter is +/-20%; covered by a race-detector test.",
    },
    source: "synthesizer",
    created_at: "2026-07-14T12:02:00Z",
    updated_at: "2026-07-14T12:02:00Z",
  },
];

// Tasks tab / Context Rail change rows (W6.4) — folded into the record below.
const taskTabFileChanges: FileChange[] = [
  {
    id: 1,
    session_id: "session-active",
    task_id: "tsk_ready",
    path: "services/data/internal/ingest.go",
    change: "modified",
    origin: "tool_use",
    attributed: true,
    actor: "autonomous-executor",
    timestamp: "2026-07-01T10:15:00Z",
  },
  {
    id: 2,
    session_id: "session-active",
    path: "services/data/internal/ingest_test.go",
    change: "added",
    origin: "tool_use",
    attributed: true,
    actor: "autonomous-executor",
    timestamp: "2026-07-01T10:16:00Z",
  },
];

/**
 * Dispatch-capable stream source for component tests (ui/src/tasks/HANDOFF.md
 * §3) — also backs the Conversation tab's streamSession.
 */
export class FakeSessionEventSource implements SessionEventSource {
  private listeners = new Map<
    string,
    Set<(ev: MessageEvent<string>) => void>
  >();

  addEventListener(
    type: string,
    listener: (ev: MessageEvent<string>) => void,
  ): void {
    const set = this.listeners.get(type) ?? new Set();
    set.add(listener);
    this.listeners.set(type, set);
  }

  removeEventListener(
    type: string,
    listener: (ev: MessageEvent<string>) => void,
  ): void {
    this.listeners.get(type)?.delete(listener);
  }

  close(): void {
    this.closed = true;
  }

  /** Test-only: simulate one normalized StreamEvent (providers/provider/event.go), SSE-encoded with event: <kind>. */
  emit(event: StreamEvent): void {
    const data = { data: JSON.stringify(event) } as MessageEvent<string>;
    this.listeners.get(event.kind)?.forEach((listener) => listener(data));
  }

  /** Test-only: one SSE event with its data verbatim (`event: <type>`, `data: <data>`). */
  emitRaw(type: string, data: string, id?: string): void {
    const ev = { data, lastEventId: id ?? "" } as MessageEvent<string>;
    this.listeners.get(type)?.forEach((listener) => listener(ev));
  }

  /** Test-only: one `/output?v=2` frame (`event: <kind>`, `id:` when given). */
  emitFrame(
    kind: string,
    data: Record<string, unknown> = {},
    id?: string,
  ): void {
    const ev = {
      data: JSON.stringify({ kind, ...data }),
      lastEventId: id ?? "",
    } as MessageEvent<string>;
    this.listeners.get(kind)?.forEach((listener) => listener(ev));
  }

  closed = false;

  /** Test-only: simulate the browser's native EventSource reconnecting after
   * a mid-stream drop — a plain (non-StreamEvent) "open" DOM event, distinct
   * from `emit`'s provider-frame shape above. */
  emitOpen(): void {
    const ev = {} as MessageEvent<string>;
    this.listeners.get("open")?.forEach((listener) => listener(ev));
  }
}

// Files tab fixtures (W6.5) — three session ids a demo/test can pick between,
// per ui/src/files/HANDOFF.md §8: a clean-changes session, an
// unattributed-observation session, and a conflicted-merge session. Every
// AttributionKind (ui/src/files/attribution.ts) has at least one fixture row
// across the two sessions below, per HANDOFF §4.
export const fixtureFileChanges: Record<string, FileChange[]> = {
  "session-active": taskTabFileChanges,
  "session-files-clean": [
    {
      id: 1,
      session_id: "session-files-clean",
      path: "services/data/internal/ingest.go",
      change: "modified",
      origin: "tool_use",
      attributed: true,
      actor: "autonomous-executor",
      timestamp: "2026-07-14T10:02:00Z",
    },
    {
      id: 2,
      session_id: "session-files-clean",
      path: "services/data/internal/ingest_test.go",
      change: "added",
      origin: "tool_use",
      attributed: true,
      actor: "autonomous-executor",
      timestamp: "2026-07-14T10:03:00Z",
    },
    {
      id: 3,
      session_id: "session-files-clean",
      path: "services/data/internal/legacy_retry.go",
      change: "deleted",
      origin: "commit",
      attributed: true,
      actor: "autonomous-executor",
      timestamp: "2026-07-14T10:05:00Z",
    },
  ],
  "session-files-observed": [
    {
      id: 4,
      session_id: "session-files-observed",
      path: "services/router/internal/api/events.go",
      change: "modified",
      origin: "tool_use",
      attributed: true,
      actor: "investigator",
      timestamp: "2026-07-14T11:00:00Z",
    },
    {
      id: 5,
      session_id: "session-files-observed",
      path: "ui/src/App.module.css",
      change: "modified",
      origin: "observed",
      attributed: false,
      timestamp: "2026-07-14T11:04:00Z",
    },
  ],
  "session-files-conflict": [
    {
      id: 6,
      session_id: "session-files-conflict",
      path: "pkg/contracts/session.go",
      change: "modified",
      origin: "tool_use",
      attributed: true,
      actor: "autonomous-executor",
      timestamp: "2026-07-14T12:00:00Z",
    },
  ],
};

export const fixtureCommits: Record<string, Commit[]> = {
  "session-files-clean": [
    {
      hash: "a1b2c3d",
      session_id: "session-files-clean",
      task_id: "tsk_retry-backoff",
      message:
        "ingest: add retry backoff with jitter\n\nTask: tsk_retry-backoff",
      author: "autonomous-executor",
      linked_via: "trailer",
      timestamp: "2026-07-14T10:06:00Z",
      files: [
        { path: "services/data/internal/backoff.go", change: "added" },
        { path: "services/data/internal/backoff_test.go", change: "added" },
        { path: "docs/RETRY-BACKOFF.md", change: "modified" },
      ],
    },
  ],
  "session-files-observed": [
    {
      hash: "e4f5a6b",
      session_id: "session-files-observed",
      task_id: "tsk_flaky-metrics",
      message: "router: filter control events by session_id",
      author: "investigator",
      linked_via: "session_context",
      timestamp: "2026-07-14T11:05:00Z",
    },
    {
      hash: "c7d8e9f",
      session_id: "session-files-observed",
      task_id: "tsk_flaky-metrics",
      message: "router: candidate fix for overlapping file touches",
      author: "investigator",
      linked_via: "heuristic",
      timestamp: "2026-07-14T11:08:00Z",
    },
    {
      hash: "b0c1d2e",
      session_id: "session-files-observed",
      message: "chore: bump go.sum",
      author: "drew",
      orphan: true,
      timestamp: "2026-07-14T11:10:00Z",
    },
  ],
  "session-files-conflict": [
    {
      hash: "f1a2b3c",
      session_id: "session-files-conflict",
      task_id: "tsk_contract-rename",
      message:
        "contracts: rename Session.Trust to Session.TrustLevel\n\nTask: tsk_contract-rename",
      author: "autonomous-executor",
      linked_via: "trailer",
      timestamp: "2026-07-14T12:01:00Z",
    },
  ],
  "session-files-commits-only": [
    {
      hash: "d1e2f3a",
      session_id: "session-files-commits-only",
      task_id: "tsk_contract-rename",
      message: "chore: pipeline-only maintenance commit",
      author: "autonomous-executor",
      linked_via: "session_context",
      timestamp: "2026-07-14T13:00:00Z",
    },
  ],
};

export const fixtureFileDiffs: Record<string, FileDiff> = {
  "services/data/internal/ingest.go": {
    path: "services/data/internal/ingest.go",
    language: "go",
    original: "func ingest() {\n\ttime.Sleep(retryDelay)\n}\n",
    modified: "func ingest() {\n\ttime.Sleep(backoff.Next())\n}\n",
  },
};

// Keyed by `${hash}:${path}` — a commit's file diffs, distinct from
// fixtureFileDiffs (working-change diffs, keyed by path alone).
export const fixtureCommitFileDiffs: Record<string, FileDiff> = {
  "a1b2c3d:services/data/internal/backoff.go": {
    path: "services/data/internal/backoff.go",
    language: "go",
    original: "",
    modified: "func backoff() time.Duration {\n\treturn baseDelay\n}\n",
  },
};

// Changes tab / rail (docs/CHANGES-DESIGN.md) — what getChangeSet serves.
// Paths double as fixtureFileDiffs / fixtureCommitFileDiffs keys so the
// diff pane resolves; the real server sends absolute paths.
function changedFile(
  f: Partial<ChangedFile> & Pick<ChangedFile, "path" | "tier">,
): ChangedFile {
  return {
    display: f.path,
    change: "modified",
    added: 0,
    deleted: 0,
    attributed: true,
    turns: [],
    commits: [],
    uncommitted: true,
    last_changed: "2026-07-14T10:00:00Z",
    ...f,
  };
}

function changeSetOf(
  files: ChangedFile[],
  rest: Partial<Omit<ChangeSet, "files" | "totals">> = {},
): ChangeSet {
  return {
    baseline: "start",
    baselines: [
      { id: "start", label: "Session start", available: true },
      {
        id: "base",
        label: "Base branch",
        available: false,
        reason: "not a worktree session",
      },
      {
        id: "main",
        label: "main",
        available: false,
        reason: "same as session start",
      },
    ],
    git: true,
    turns: [],
    commits: [],
    computed_at: "2026-07-14T10:10:00Z",
    ...rest,
    files,
    totals: {
      files: files.length,
      added: files.reduce((n, f) => n + f.added, 0),
      deleted: files.reduce((n, f) => n + f.deleted, 0),
    },
  };
}

export const fixtureChangeSets: Record<string, ChangeSet> = {
  "session-active": changeSetOf(
    [
      changedFile({
        path: "services/data/internal/ingest.go",
        tier: "source",
        added: 12,
        deleted: 3,
        turns: [1],
      }),
      changedFile({
        path: "services/data/internal/ingest_test.go",
        tier: "tests",
        change: "added",
        added: 40,
        turns: [2],
      }),
    ],
    {
      turns: [
        {
          n: 1,
          prompt: "Add retry backoff to the ingest worker",
          at: "2026-07-01T10:14:00Z",
          files: 1,
        },
        {
          n: 2,
          prompt: "Now cover it with a test",
          at: "2026-07-01T10:15:30Z",
          files: 1,
        },
      ],
    },
  ),
  "session-files-clean": changeSetOf(
    [
      changedFile({
        path: "services/data/internal/ingest.go",
        tier: "source",
        added: 1,
        deleted: 1,
        turns: [1],
      }),
      changedFile({
        path: "services/data/internal/backoff.go",
        tier: "source",
        change: "added",
        added: 3,
        turns: [1],
        commits: ["a1b2c3d"],
        uncommitted: false,
      }),
      changedFile({
        path: "services/data/internal/ingest_test.go",
        tier: "tests",
        change: "added",
        added: 22,
        turns: [2],
      }),
      changedFile({
        path: "services/data/internal/legacy_retry.go",
        tier: "source",
        change: "deleted",
        deleted: 30,
        turns: [2],
      }),
      changedFile({
        path: "out.json",
        tier: "scratch",
        change: "added",
        added: 80,
        turns: [2],
        scratch_rule: "never referenced",
      }),
    ],
    {
      turns: [
        {
          n: 1,
          prompt: "Add retry backoff with jitter to ingest",
          at: "2026-07-14T10:01:00Z",
          files: 2,
        },
        {
          n: 2,
          prompt: "Drop the legacy retry and test the new one",
          at: "2026-07-14T10:04:00Z",
          files: 3,
        },
      ],
      commits: [
        {
          hash: "a1b2c3d",
          message: "ingest: add retry backoff with jitter",
          timestamp: "2026-07-14T10:06:00Z",
          paths: ["services/data/internal/backoff.go"],
        },
      ],
    },
  ),
};

/** The empty answer for a session with no changes yet. */
export function emptyChangeSet(vs: ChangeBaselineId = "start"): ChangeSet {
  return changeSetOf([], { baseline: vs, git: false });
}

// An isolated session (docs/SESSION-WORKTREES-DESIGN.md D1) with work in
// both states: files to commit and commits to land. Kept out of
// fixtureSessions so lists that count those stay as they were.
export const fixtureIsolatedSession: Session = {
  id: "session-isolated",
  created_at: "2026-10-05T00:00:00Z",
  updated_at: "2026-10-05T00:00:00Z",
  last_turn_at: "2026-10-05T00:00:00Z",
  name: "Fix the deploy script on Ubuntu runners",
  activity: "active",
  workspace: "mads",
  provider: "claudecode",
  model: "claude-sonnet-5",
  isolation: "worktree",
  dir: "/home/user/repo/mads",
  worktree_dir: "/home/user/.mads/session-worktrees/session-isolated",
  worktree_branch: "mads/session/session-isolated",
  worktree_base: "main",
  cwd: "/home/user/.mads/session-worktrees/session-isolated",
  uncommitted_count: 4,
  unlanded_count: 3,
};

export const fixtureWorktreeStatus: WorktreeStatus = {
  isolated: true,
  folder: "/home/user/.mads/session-worktrees/session-isolated",
  branch: "mads/session/session-isolated",
  base: "main",
  files: [
    { path: "scripts/deploy.sh", kind: "modified" },
    { path: "scripts/lib/runner_detect.sh", kind: "added" },
    { path: ".github/workflows/deploy.yml", kind: "modified" },
    { path: "scripts/old_detect.sh", kind: "deleted" },
  ],
  uncommitted_count: 4,
  unlanded_count: 3,
};

/** What the fixture Router's Push would send: two commits on the isolated session's branch, nothing coming in. */
export const fixturePushPreview: PushPreview = {
  repo: "/home/user/.mads/session-worktrees/session-isolated",
  target: "branch",
  dir: "/home/user/.mads/session-worktrees/session-isolated",
  branch: "mads/session/session-isolated",
  remote: "origin",
  remote_branch: "mads/session/session-isolated",
  head: "c0ffee1234",
  commits: [
    {
      hash: "c0ffee1234",
      subject: "deploy: detect Ubuntu 24.04 runners by codename",
    },
    { hash: "b0a7ed5678", subject: "deploy: add runner_detect.sh" },
  ],
  ahead: 2,
  behind: 0,
  incoming: [],
};

// emitRepoChanged's seqs: above any a test seeds, and rising (the bus drops a repeated seq).
let repoChangedSeq = 1_000_000_000;
// emitGitStateUpdated's generations: rising, as the Router's are.
let gitStateGeneration = 1_000;

/** The isolated session's Land confirmation: three commits onto main, its own base. */
export const fixtureLandPreview: LandPreview = {
  repo: "/home/user/.mads/session-worktrees/session-isolated",
  branch: "mads/session/session-isolated",
  base: "main",
  base_source: "session",
  bases: ["main", "release"],
  commits: [
    {
      hash: "c0ffee1234",
      subject: "deploy: detect Ubuntu 24.04 runners by codename",
    },
    { hash: "b0a7ed5678", subject: "deploy: add runner_detect.sh" },
    { hash: "a11ce90123", subject: "deploy: drop old_detect.sh" },
  ],
  to_land: 3,
};

/** A checkout's branch facts for fixtures: on main at origin, nothing to push. */
export function fixtureRepoWorktree(
  over: Partial<RepoWorktree> & { path: string },
): RepoWorktree {
  return {
    git_dir: `${over.path}/.git`,
    branch: "main",
    remote: "origin",
    remote_branch: over.branch ?? "main",
    upstream: true,
    ahead: 0,
    behind: 0,
    computed_at: "2026-11-15T00:00:00Z",
    ...over,
  };
}

/** The isolated session's repo: its worktree on its own branch, and the user's checkout on its base. */
export const fixtureIsolatedRepoState: SessionRepoState = {
  root: "/home/user/.mads/session-worktrees/session-isolated",
  primary: true,
  isolated: true,
  base: "main",
  worktree: fixtureRepoWorktree({
    path: "/home/user/.mads/session-worktrees/session-isolated",
    git_dir: "/home/user/repo/mads/.git",
    branch: "mads/session/session-isolated",
    upstream: false,
    new_branch: true,
  }),
  base_worktree: fixtureRepoWorktree({
    path: "/home/user/repo/mads",
    main: true,
    git_dir: "/home/user/repo/mads/.git",
  }),
};

/** A session's repo set as the fixture Router derives it from the record (FakeRouterClient.sessionRepos unset). */
export function fixtureReposFor(session: Session): SessionRepoState[] {
  if (
    session.worktree_dir &&
    session.worktree_branch &&
    session.worktree_base
  ) {
    const main = session.dir ?? "/home/user/repo/mads";
    return [
      {
        ...structuredClone(fixtureIsolatedRepoState),
        root: session.worktree_dir,
        base: session.worktree_base,
        worktree: fixtureRepoWorktree({
          path: session.worktree_dir,
          git_dir: `${main}/.git`,
          branch: session.worktree_branch,
          upstream: false,
          new_branch: true,
        }),
        base_worktree: fixtureRepoWorktree({
          path: main,
          main: true,
          git_dir: `${main}/.git`,
          branch: session.worktree_base,
        }),
      },
    ];
  }
  const dir = session.cwd ?? session.dir;
  return dir
    ? [
        {
          root: dir,
          primary: true,
          worktree: fixtureRepoWorktree({ path: dir, main: true }),
        },
      ]
    : [];
}

/**
 * The /usage card's three cases (docs/mockups/session-commands.html,
 * section 1; the same sessions pkg/contracts/testdata/session_report_*.json
 * pins): a claude-code subscription login — plan limits, no cost — a
 * claude-code API key — cost, no limits — and goose on a local model, where
 * billing is unknown and neither appears.
 */
export const fixtureSessionReportPlan: SessionReport = {
  session_id: "session-active",
  health: {
    state: "working",
    since: "2026-10-12T11:57:46Z",
    process_started_at: "2026-10-12T10:28:00Z",
    last_event_at: "2026-10-12T11:59:57Z",
    harness: "claude-code",
    version: "2.1.290",
    preflight_ok: true,
  },
  context: { used: 142_300, window: 200_000, can_compact: true },
  tokens: {
    input: 228_000,
    output: 48_600,
    cache_read: 982_000,
    cache_write: 31_000,
    turns: 37,
    delegates: { input: 41_000, output: 6_100, cache_read: 120_000 },
  },
  billing: { mode: "plan" },
  limits: [
    {
      id: "five_hour",
      label: "5-hour",
      used_pct: 62,
      resets_at: "2026-10-12T14:10:00Z",
      scope: "account",
    },
    {
      id: "seven_day",
      label: "Weekly",
      used_pct: 31,
      resets_at: "2026-10-15T09:00:00Z",
      scope: "account",
    },
  ],
};

export const fixtureSessionReportApiKey: SessionReport = {
  session_id: "session-api-key",
  health: {
    state: "idle",
    since: "2026-10-12T11:59:20Z",
    process_started_at: "2026-10-12T11:42:00Z",
    last_event_at: "2026-10-12T11:59:20Z",
    harness: "claude-code",
    version: "2.1.290",
    preflight_ok: true,
  },
  context: { used: 44_000, window: 200_000, can_compact: true },
  tokens: { input: 69_000, output: 12_200, cache_read: 241_000, turns: 9 },
  billing: { mode: "usage" },
  cost: { usd: 0.91, basis: "list_price" },
};

export const fixtureSessionReportLocal: SessionReport = {
  session_id: "session-local",
  health: {
    state: "idle",
    since: "2026-10-12T11:54:00Z",
    process_started_at: "2026-10-12T11:38:00Z",
    last_event_at: "2026-10-12T11:54:00Z",
    harness: "goose",
    version: "1.31.0",
    preflight_ok: true,
  },
  context: { used: 18_100, window: 131_072, can_compact: false },
  tokens: { input: 212_000, output: 9_400, turns: 8 },
  billing: { mode: "unknown" },
};

export const fixtureSessionReports: Record<string, SessionReport> = {
  [fixtureSessionReportPlan.session_id]: fixtureSessionReportPlan,
  [fixtureSessionReportApiKey.session_id]: fixtureSessionReportApiKey,
  [fixtureSessionReportLocal.session_id]: fixtureSessionReportLocal,
};

/**
 * In-memory RouterClient for dev-mode demo mounting and component tests.
 * Every test outside client.test.ts should inject this rather than mocking
 * fetch — see ui/src/conversation/HANDOFF.md §3.
 */
/** An empty, finished Footprint scan. */
export function emptyFootprint(): Footprint {
  const z = () => ({ bytes: 0, items: 0, folders: 0 });
  return {
    repos: [],
    totals: { safe: z(), review: z(), keep: z(), checkout: z() },
    scanned_at: "2026-11-09T07:00:00.000Z",
    scanning: false,
  };
}

export class FakeRouterClient implements RouterClient {
  private sessions: Map<string, Session>;
  private tasks: Map<string, Task>;
  private links: Map<string, Link>;
  /** Delegate records listDelegates serves — tests push into it directly. */
  readonly delegates: Delegate[] = [];
  /** Delegate transcripts getDelegateTranscript serves, by "sessionId/harnessId"; absent reads unavailable. */
  readonly delegateTranscripts = new Map<string, DelegateTranscript>();
  private proposals: Map<string, Proposal>;
  private nextTaskSeq = 1000;
  private nextNoteSeq = 1000;
  private nextLinkSeq = 1000;
  /** Every data-plane stream source this client has handed out via streamSession, in creation order — tests grab the latest and call `.emit(...)` on it. */
  readonly sessionEventSources: FakeSessionEventSource[] = [];
  /** When true, setSessionModel answers queued: true — the "a turn was in flight, the switch lands at turn end" branch. */
  queueModelSwitches = false;
  /** When true, setSessionEffort answers queued: true, like queueModelSwitches. */
  queueEffortChanges = false;
  /** When true, setSessionModel clears a set effort and reports it in effort_cleared — "the new model doesn't take that level". */
  modelSwitchClearsEffort = false;
  /** Per-session live transport mode, mutated by switchTransport and read back by getTransportMode — mirrors the real child's runner-held mode being the single source of truth (no live child = no entry = defaults "chat"). */
  private readonly transportModes = new Map<string, "chat" | "terminal">();

  constructor(
    sessions: Record<string, Session> = fixtureSessions,
    readonly transcripts = fixtureTranscripts,
    private readonly mentionables = fixtureMentionables,
    private readonly capabilities = fixtureCapabilities,
    tasks: Task[] = fixtureTasks,
    private readonly fileChanges = fixtureFileChanges,
    private readonly commits = fixtureCommits,
    private readonly fileDiffs = fixtureFileDiffs,
    private readonly commitFileDiffs = fixtureCommitFileDiffs,
    private readonly sessionDefaults: SessionDefaults = fixtureSessionDefaults,
    links: Link[] = fixtureLinks,
    proposals: Proposal[] = fixtureProposals,
  ) {
    this.sessions = new Map(
      Object.entries(sessions).map(([id, s]) => [id, structuredClone(s)]),
    );
    this.tasks = new Map(tasks.map((t) => [t.id, structuredClone(t)]));
    this.links = new Map(links.map((l) => [l.id, structuredClone(l)]));
    this.proposals = new Map(proposals.map((p) => [p.id, structuredClone(p)]));
  }

  async getSession(id: string): Promise<Session> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    return session;
  }

  /** Every getTranscriptPage call, in order. */
  readonly transcriptPageCalls: {
    sessionId: string;
    before?: string;
    limit: number;
  }[] = [];

  async getTranscriptPage(
    sessionId: string,
    page: { before?: string; limit: number },
  ): Promise<TranscriptPage> {
    this.transcriptPageCalls.push({ sessionId, ...page });
    const all = this.transcripts[sessionId] ?? [];
    let end = all.length;
    if (page.before !== undefined) {
      end = all.findIndex((m) => m.key === page.before);
      if (end < 0)
        throw new Error(`fixture transcript: unknown key ${page.before}`);
    }
    const start = Math.max(0, end - page.limit);
    return { rows: all.slice(start, end), has_more: start > 0 };
  }

  streamSession(): SessionEventSource {
    const source = new FakeSessionEventSource();
    this.sessionEventSources.push(source);
    return source;
  }

  /** Every streamToolOutput source, with the call it was opened for. */
  readonly toolOutputSources: {
    source: FakeSessionEventSource;
    sessionId: string;
    toolUseId: string;
  }[] = [];

  streamToolOutput(sessionId: string, toolUseId: string): SessionEventSource {
    const source = new FakeSessionEventSource();
    this.toolOutputSources.push({ source, sessionId, toolUseId });
    return source;
  }

  /** Every streamSessionV2 source, with the cursor it was opened with. */
  readonly v2Sources: { source: FakeSessionEventSource; after?: string }[] = [];

  streamSessionV2(_sessionId: string, after?: string): SessionEventSource {
    const source = new FakeSessionEventSource();
    this.v2Sources.push({ source, after });
    return source;
  }

  async sendMessage(): Promise<SendResult> {
    return { status: "accepted" };
  }

  /** Every upload, in order — tests read it to see what a composer staged. */
  readonly uploadedAttachments: {
    owner: AttachmentOwner;
    attachment: Attachment;
  }[] = [];
  readonly deletedAttachments: string[] = [];

  async uploadAttachment(
    owner: AttachmentOwner,
    file: Blob,
    name: string,
  ): Promise<Attachment> {
    const id = `att_${this.uploadedAttachments.length + 1}`;
    const dir = "session" in owner ? owner.session : `drafts/${owner.draft}`;
    const attachment: Attachment = {
      id,
      name,
      path: `/home/me/.mads/attachments/${dir}/${id}/${name}`,
      size: file.size,
      thumbnail: file.type.startsWith("image/"),
    };
    this.uploadedAttachments.push({ owner, attachment });
    return attachment;
  }

  async deleteAttachment(
    _owner: AttachmentOwner,
    attachmentId: string,
  ): Promise<void> {
    this.deletedAttachments.push(attachmentId);
  }

  exportSessionUrl(sessionId: string, format: "md" | "json"): string {
    return `fixture://sessions/${sessionId}/export?format=${format}`;
  }

  attachmentUrl(
    owner: AttachmentOwner,
    attachmentId: string,
    variant?: "thumbnail",
  ): string {
    const who =
      "session" in owner
        ? `sessions/${owner.session}`
        : `attachment-drafts/${owner.draft}`;
    return `fixture://${who}/attachments/${attachmentId}${variant ? `/${variant}` : ""}`;
  }

  async getQueue(): Promise<QueuedMessage[]> {
    return [];
  }

  async cancelQueuedMessage(): Promise<void> {}

  async interrupt(): Promise<void> {}

  async compactSession(): Promise<void> {}

  /** What getSessionAuth serves, by session id — tests set entries directly; absent answers 404, as a Router without auth does. */
  readonly sessionAuth = new Map<string, SessionAuth>();
  /** Accounts passed to markSignedIn, in call order. */
  readonly signedIn: string[] = [];

  async getSessionAuth(sessionId: string): Promise<SessionAuth> {
    const auth = this.sessionAuth.get(sessionId);
    if (!auth) throw new Error("router request failed: 404 not found");
    return structuredClone(auth);
  }

  async markSignedIn(account: string): Promise<void> {
    this.signedIn.push(account);
    for (const [id, auth] of this.sessionAuth) {
      if (auth.account === account)
        this.sessionAuth.set(id, { ...auth, signed_out: false });
    }
  }

  /**
   * Headless sign-ins: startSignIn answers `signInStart` (or throws
   * `signInStartError`); tests move it along with updateSignIn, which wakes
   * a getSignIn waiting past its version (the Router's long-poll).
   */
  signInStart?: SignIn;
  signInStartError?: Error;
  pasteSignInError?: Error;
  signInForwardError?: Error;
  readonly signInStarts: string[] = [];
  readonly signInPastes: { id: string; code: string }[] = [];
  readonly signInCancels: string[] = [];
  readonly signInForwards: SignInForwardRequest[] = [];
  private readonly signIns = new Map<string, SignIn>();
  private signInWaiters: (() => void)[] = [];

  updateSignIn(next: SignIn): void {
    this.signIns.set(next.id, structuredClone(next));
    const waiters = this.signInWaiters;
    this.signInWaiters = [];
    for (const w of waiters) w();
  }

  async startSignIn(sessionId: string): Promise<SignIn> {
    this.signInStarts.push(sessionId);
    if (this.signInStartError) throw this.signInStartError;
    if (!this.signInStart)
      throw new Error("router request failed: 404 not found");
    this.signIns.set(this.signInStart.id, structuredClone(this.signInStart));
    return structuredClone(this.signInStart);
  }

  async getSignIn(
    _sessionId: string,
    signInId: string,
    after: number,
    signal?: AbortSignal,
  ): Promise<SignIn> {
    for (;;) {
      if (signal?.aborted) throw abortError();
      const cur = this.signIns.get(signInId);
      if (!cur)
        throw new SignInRefusedError(
          404,
          "sign_in_not_found",
          "no such sign-in",
        );
      if (cur.version > after) return structuredClone(cur);
      await new Promise<void>((resolve) => {
        this.signInWaiters.push(resolve);
        signal?.addEventListener("abort", () => resolve(), { once: true });
      });
    }
  }

  async pasteSignInCode(
    _sessionId: string,
    signInId: string,
    code: string,
  ): Promise<void> {
    if (this.pasteSignInError) throw this.pasteSignInError;
    this.signInPastes.push({ id: signInId, code });
  }

  async cancelSignIn(_sessionId: string, signInId: string): Promise<void> {
    this.signInCancels.push(signInId);
  }

  async openSignInForward(req: SignInForwardRequest): Promise<void> {
    this.signInForwards.push(req);
    if (this.signInForwardError) throw this.signInForwardError;
  }

  /**
   * The link mailbox's held updates, by recipient session id — tests set
   * entries directly. Discard and restore move entries between the lists
   * (by id, across every session); deliver empties both, as a deferred
   * drain does.
   */
  readonly heldUpdates = new Map<string, HeldUpdates>();
  /** Every deliverHeldUpdates call's session id, in call order. */
  readonly deliveredHeld: string[] = [];

  async getHeldUpdates(sessionId: string): Promise<HeldUpdates> {
    return structuredClone(
      this.heldUpdates.get(sessionId) ?? { held: [], discarded: [] },
    );
  }

  private moveHeld(ids: number[], discard: boolean): number {
    let changed = 0;
    for (const [id, h] of this.heldUpdates) {
      const [from, to] = discard
        ? [h.held, h.discarded]
        : [h.discarded, h.held];
      const moved = from.filter((u) => ids.includes(u.id));
      if (moved.length === 0) continue;
      changed += moved.length;
      const byAge = (a: HeldUpdate, b: HeldUpdate) =>
        a.created_at.localeCompare(b.created_at) || a.id - b.id;
      const rest = from.filter((u) => !ids.includes(u.id));
      const next = [...to, ...moved].sort(byAge);
      this.heldUpdates.set(
        id,
        discard
          ? { held: rest, discarded: next }
          : { held: next, discarded: rest },
      );
    }
    return changed;
  }

  async discardHeldUpdates(ids: number[]): Promise<number> {
    return this.moveHeld(ids, true);
  }

  async restoreHeldUpdates(ids: number[]): Promise<number> {
    return this.moveHeld(ids, false);
  }

  async deliverHeldUpdates(sessionId: string): Promise<number> {
    this.deliveredHeld.push(sessionId);
    const n = this.heldUpdates.get(sessionId)?.held.length ?? 0;
    this.heldUpdates.delete(sessionId);
    return n;
  }

  /** Reports getSessionReport serves, by session id — tests set entries directly. */
  readonly sessionReports = new Map<string, SessionReport>(
    Object.entries(fixtureSessionReports),
  );

  async getSessionReport(sessionId: string): Promise<SessionReport> {
    const report = this.sessionReports.get(sessionId);
    if (report) return structuredClone(report);
    // A session with no scripted report has its health alone, the shape a
    // session that never finished a turn reports.
    const session = await this.getSession(sessionId);
    return {
      session_id: sessionId,
      health: {
        state: session.activity === "active" ? "idle" : "sleeping",
        harness: session.provider ?? "",
      },
      billing: { mode: "unknown" },
    };
  }

  async bounce(): Promise<void> {}

  // Fixture-backed no-ops, same convention as sendMessage/interrupt/bounce
  // above — tests override via vi.spyOn when they need to exercise the
  // switching flow (ui/src/conversation/HANDOFF.md). Does record the mode
  // into transportModes though, so a plain (non-spied) switch followed by
  // a remount/getTransportMode read sees it stuck, the same as the real
  // Router/session-service round trip.
  async switchTransport(
    sessionId: string,
    mode: "chat" | "terminal",
  ): Promise<{ mode: string; ref: string }> {
    this.transportModes.set(sessionId, mode);
    return { mode, ref: "fake-ref" };
  }

  async getTransportMode(
    sessionId: string,
  ): Promise<{ mode: "chat" | "terminal" }> {
    return { mode: this.transportModes.get(sessionId) ?? "chat" };
  }

  /** Per-session pending permission requests — mutated by resolvePermissionRequest and seedPermissionRequest below, mirroring the real Runner's in-memory registry (services/session/internal/runner/permissions.go). */
  private readonly permissionRequests = new Map<string, PermissionRequest[]>();

  async getPermissionRequests(sessionId: string): Promise<PermissionRequest[]> {
    return this.permissionRequests.get(sessionId) ?? [];
  }

  async listPermissionRequests(): Promise<SessionPermissionRequest[]> {
    return [...this.permissionRequests].flatMap(([session_id, list]) =>
      list
        .filter((p) => p.status === "pending")
        .map((p) => ({ ...p, session_id })),
    );
  }

  async resolvePermissionRequest(
    sessionId: string,
    requestId: string,
  ): Promise<void> {
    const list = this.permissionRequests.get(sessionId);
    if (!list) return;
    this.permissionRequests.set(
      sessionId,
      list.filter((p) => p.id !== requestId),
    );
  }

  /** Test hook: seeds a pending request as if the hub had broadcast one, so a component test can assert the card renders without a real hook round trip. */
  seedPermissionRequest(sessionId: string, req: PermissionRequest): void {
    const list = this.permissionRequests.get(sessionId) ?? [];
    list.push(req);
    this.permissionRequests.set(sessionId, list);
  }

  async terminalWrite(): Promise<void> {}

  async terminalResize(): Promise<void> {}

  async closeSession(sessionId: string): Promise<void> {
    const session = this.sessions.get(sessionId);
    if (!session) throw new Error(`fixture session not found: ${sessionId}`);
    session.activity = "inactive";
  }

  async resumeSession(sessionId: string): Promise<{ addr: string }> {
    const session = this.sessions.get(sessionId);
    if (!session) throw new Error(`fixture session not found: ${sessionId}`);
    session.activity = "active";
    return { addr: "localhost:0" };
  }

  async renameSession(id: string, name: string): Promise<Session> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    session.name = name;
    session.name_source = "user";
    return session;
  }

  async setSessionAside(id: string, aside: boolean): Promise<Session> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    const kept = (session.tags ?? []).filter((tag) => tag !== "aside");
    const wasAside = kept.length !== (session.tags ?? []).length;
    session.tags = aside ? [...kept, "aside"] : kept;
    // Mirrors store.Sessions.SetAside: coming back ranks the session on top
    // (and clearing a tag that wasn't there writes nothing).
    if (!aside && wasAside) session.rail_rank = Date.now();
    return session;
  }

  async setSessionRailRank(id: string, rank: number): Promise<Session> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    session.rail_rank = rank;
    return session;
  }

  async setSessionTrust(id: string, trust: SessionTrust): Promise<Session> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    session.trust = trust;
    return session;
  }

  /**
   * Mirrors the real endpoint: the record always takes the new model, and
   * `queued` reflects whether a turn was in flight. Tests drive that with
   * `queueModelSwitches` rather than a live turn, since the fake has no
   * provider process to be busy.
   */
  async setSessionModel(
    id: string,
    model: string,
  ): Promise<SetSessionModelResponse> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    session.model = model;
    if (this.modelSwitchClearsEffort && session.effort) {
      const effort_cleared = session.effort;
      delete session.effort;
      return { session, queued: this.queueModelSwitches, effort_cleared };
    }
    return { session, queued: this.queueModelSwitches };
  }

  /** Mirrors POST /sessions/{id}/effort: "" clears back to the harness default. */
  async setSessionEffort(id: string, effort: string): Promise<SetSessionEffortResponse> {
    const session = this.sessions.get(id);
    if (!session) throw new Error(`fixture session not found: ${id}`);
    if (effort) session.effort = effort;
    else delete session.effort;
    return { session, queued: this.queueEffortChanges };
  }

  async deleteSession(id: string): Promise<void> {
    if (!this.sessions.has(id))
      throw new Error(`fixture session not found: ${id}`);
    this.sessions.delete(id);
  }

  async getMentionables(query: string): Promise<Mentionable[]> {
    const q = query.toLowerCase();
    if (!q) return this.mentionables;
    return this.mentionables.filter(
      (m) =>
        m.label.toLowerCase().includes(q) ||
        m.detail?.toLowerCase().includes(q),
    );
  }

  async getSkillCapabilities(): Promise<CapabilitySummary[]> {
    return this.capabilities;
  }

  async listTasks(sessionId: string, status?: TaskStatus): Promise<Task[]> {
    return [...this.tasks.values()].filter(
      (t) => t.session_id === sessionId && (!status || t.status === status),
    );
  }

  async getTask(id: string): Promise<Task> {
    const t = this.tasks.get(id);
    if (!t) throw new Error(`fixture task not found: ${id}`);
    return structuredClone(t);
  }

  async createTask(task: Partial<Task>): Promise<Task> {
    if (!task.title || !task.session_id) {
      throw new RouterValidationError(
        [
          !task.title && { field: "title", message: "required" },
          !task.session_id && { field: "session_id", message: "required" },
        ].filter((e): e is { field: string; message: string } => Boolean(e)),
      );
    }
    const now = new Date().toISOString();
    const created: Task = {
      status: "ready",
      retry_count: 0,
      source: "user",
      created_at: now,
      updated_at: now,
      ...task,
      id: `tsk_${this.nextTaskSeq++}`,
    } as Task;
    this.tasks.set(created.id, created);
    return structuredClone(created);
  }

  async updateTask(task: Task): Promise<Task> {
    if (!this.tasks.has(task.id))
      throw new Error(`fixture task not found: ${task.id}`);
    const updated = { ...task, updated_at: new Date().toISOString() };
    this.tasks.set(task.id, updated);
    return structuredClone(updated);
  }

  async confirmTask(id: string): Promise<void> {
    const t = this.tasks.get(id);
    if (!t) throw new Error(`fixture task not found: ${id}`);
    t.draft = false;
  }

  async discardTask(id: string): Promise<void> {
    this.tasks.delete(id);
  }

  async importTasks(tasks: Partial<Task>[]): Promise<Task[]> {
    return Promise.all(tasks.map((t) => this.createTask(t)));
  }

  /** Tests set this to control what the next suggestTaskCapabilities call returns; defaults to none suggested. */
  suggestedCapabilities: string[] = [];

  async suggestTaskCapabilities(): Promise<string[]> {
    return this.suggestedCapabilities;
  }

  async taskCycles(sessionId: string): Promise<string[][]> {
    const bySession = [...this.tasks.values()].filter(
      (t) => t.session_id === sessionId,
    );
    const ids = new Set(bySession.map((t) => t.id));
    const cycles: string[][] = [];
    const visited = new Set<string>();
    for (const t of bySession) {
      if (visited.has(t.id)) continue;
      const path: string[] = [];
      let cur: Task | undefined = t;
      const onPath = new Map<string, number>();
      while (cur && !visited.has(cur.id)) {
        onPath.set(cur.id, path.length);
        path.push(cur.id);
        const depID: string | undefined = cur.dependencies?.find((d) =>
          ids.has(d),
        );
        const next: Task | undefined = depID
          ? this.tasks.get(depID)
          : undefined;
        cur = next;
        if (next && onPath.has(next.id)) {
          cycles.push(path.slice(onPath.get(next.id)));
          break;
        }
      }
      path.forEach((id) => visited.add(id));
    }
    return cycles;
  }

  async addNote(
    taskId: string,
    note: { type: NoteType; content: string },
  ): Promise<Note> {
    const t = this.tasks.get(taskId);
    if (!t) throw new Error(`fixture task not found: ${taskId}`);
    const n: Note = {
      id: this.nextNoteSeq++,
      type: note.type,
      content: note.content,
      source: "user",
      status: "confirmed",
      timestamp: new Date().toISOString(),
    };
    t.notes = [...(t.notes ?? []), n];
    return n;
  }

  async confirmNote(taskId: string, noteId: number): Promise<void> {
    const t = this.tasks.get(taskId);
    const n = t?.notes?.find((n) => n.id === noteId);
    if (n) n.status = "confirmed";
  }

  async discardNote(taskId: string, noteId: number): Promise<void> {
    const t = this.tasks.get(taskId);
    if (t) t.notes = t.notes?.filter((n) => n.id !== noteId);
  }

  async getSessionChanges(sessionId: string): Promise<FileChange[]> {
    return (this.fileChanges[sessionId] ?? []).filter(
      (c) => c.session_id === sessionId,
    );
  }

  // --- Synthesis proposals (spec §4) ---
  async listProposals(sessionId: string): Promise<Proposal[]> {
    return [...this.proposals.values()]
      .filter((p) => p.session_id === sessionId)
      .map((p) => structuredClone(p));
  }

  async approveProposal(id: string): Promise<Proposal> {
    const p = this.proposals.get(id);
    if (!p) throw new Error(`fixture proposal not found: ${id}`);
    const now = new Date().toISOString();
    if (p.type === "create_task" && p.task) {
      const created = await this.createTask({
        session_id: p.session_id,
        title: p.task.title,
        description: p.task.description,
        acceptance_criteria: p.task.acceptance_criteria,
        scope: p.task.scope,
        source: "synthesizer",
      });
      p.applied_task_id = created.id;
    } else if (p.type === "add_note" && p.note && p.task_id) {
      await this.addNote(p.task_id, p.note);
    } else if (p.type === "update_task" && p.update && p.task_id) {
      const t = this.tasks.get(p.task_id);
      if (t) {
        Object.assign(t, {
          ...(p.update.title && { title: p.update.title }),
          ...(p.update.description && { description: p.update.description }),
          ...(p.update.acceptance_criteria && {
            acceptance_criteria: p.update.acceptance_criteria,
          }),
          ...(p.update.scope && { scope: p.update.scope }),
          updated_at: now,
        });
      }
    }
    p.status = "approved";
    p.updated_at = now;
    return structuredClone(p);
  }

  async dismissProposal(id: string): Promise<Proposal> {
    const p = this.proposals.get(id);
    if (!p) throw new Error(`fixture proposal not found: ${id}`);
    p.status = "dismissed";
    p.updated_at = new Date().toISOString();
    return structuredClone(p);
  }

  async getFileChanges(
    sessionId: string,
    taskId?: string,
  ): Promise<FileChange[]> {
    const changes = this.fileChanges[sessionId] ?? [];
    return taskId ? changes.filter((c) => c.task_id === taskId) : changes;
  }

  async getCommits(sessionId: string): Promise<Commit[]> {
    return this.commits[sessionId] ?? [];
  }

  /** Every getFileDiff call — tests assert the baseline the Changes tab asked for. */
  readonly fileDiffCalls: {
    sessionId: string;
    path: string;
    vs?: ChangeBaselineId;
  }[] = [];

  async getFileDiff(
    sessionId: string,
    path: string,
    _taskId?: string,
    vs?: ChangeBaselineId,
  ): Promise<FileDiff> {
    this.fileDiffCalls.push({ sessionId, path, vs });
    const diff = this.fileDiffs[path];
    if (!diff) throw new Error(`fixture diff not found: ${path}`);
    return diff;
  }

  // --- Footprint (docs/FOOTPRINT-DESIGN.md): a snapshot a test can replace, plus every call ---
  /** What getFootprint serves; defaults to an empty, finished scan. */
  footprint: Footprint = emptyFootprint();
  /** What getFootprintPlan serves; defaults to no work. */
  footprintPlan: FootprintPlan = {
    bags: [],
    scanned_at: "2026-12-20T00:00:00Z",
  };
  /** What listFootprintReceipts serves; defaults to none. */
  footprintReceipts: FootprintReceipt[] = [];
  readonly footprintKeepCalls: {
    repo: string;
    bagKey: string;
    keep: boolean;
  }[] = [];
  readonly footprintAskCalls: { repo: string; bagKey: string }[] = [];
  /** Makes askFootprintSession reject (e.g. the 501 until the backend lands). */
  footprintAskError?: Error;
  readonly footprintReceiptCalls: (string | undefined)[] = [];
  readonly footprintUndoCalls: number[] = [];
  /** Makes undoFootprintReceipt refuse (or, with an Error, throw); undefined lets it succeed. */
  footprintUndoOutcome?:
    Extract<FootprintUndoResult, { undone: false }> | Error;
  /** Cards a Keep took out of the plan, so Undo can put them back. */
  private readonly keptCards = new Map<string, FootprintBag>();
  readonly footprintRefreshCalls: boolean[] = [];
  readonly footprintCompareCalls: { repo: string; a: string; b: string }[] = [];
  compareOutcome?: (
    repo: string,
    a: string,
    b: string,
  ) => Promise<FootprintCompare>;
  readonly footprintCleanupCalls: {
    plan: boolean;
    req: FootprintCleanupRequest;
  }[] = [];
  footprintPlanOutcome?: FootprintCleanupPlan;
  footprintCleanupOutcome?: FootprintCleanupResult;
  footprintArchive: FootprintArchived[] = [];
  readonly footprintRestoreCalls: { repo: string; ref: string }[] = [];

  async getFootprint(): Promise<Footprint> {
    return structuredClone(this.footprint);
  }

  async getFootprintPlan(): Promise<FootprintPlan> {
    return structuredClone(this.footprintPlan);
  }

  async keepFootprintWork(repo: string, bagKey: string): Promise<void> {
    this.footprintKeepCalls.push({ repo, bagKey, keep: true });
    const bag = this.footprintPlan.bags.find(
      (b) => b.repo === repo && b.key === bagKey,
    );
    if (!bag || bag.tier !== "card") return;
    this.keptCards.set(`${repo}\u0000${bagKey}`, structuredClone(bag));
    bag.tier = "absent";
    bag.absent_reason = "kept by you";
    delete bag.card;
  }

  async unkeepFootprintWork(repo: string, bagKey: string): Promise<void> {
    this.footprintKeepCalls.push({ repo, bagKey, keep: false });
    const before = this.keptCards.get(`${repo}\u0000${bagKey}`);
    const i = this.footprintPlan.bags.findIndex(
      (b) => b.repo === repo && b.key === bagKey,
    );
    if (before && i >= 0) this.footprintPlan.bags[i] = before;
  }

  async askFootprintSession(repo: string, bagKey: string): Promise<void> {
    this.footprintAskCalls.push({ repo, bagKey });
    if (this.footprintAskError) throw this.footprintAskError;
    const bag = this.footprintPlan.bags.find(
      (b) => b.repo === repo && b.key === bagKey,
    );
    if (bag?.card) {
      bag.card.ask_state = {
        status: "waiting",
        session_id: bag.owner.session_id ?? "",
        asked_at: new Date().toISOString(),
      };
    }
  }

  async listFootprintReceipts(since?: string): Promise<FootprintReceipt[]> {
    this.footprintReceiptCalls.push(since);
    return structuredClone(this.footprintReceipts);
  }

  async undoFootprintReceipt(id: number): Promise<FootprintUndoResult> {
    this.footprintUndoCalls.push(id);
    if (this.footprintUndoOutcome instanceof Error)
      throw this.footprintUndoOutcome;
    if (this.footprintUndoOutcome) return this.footprintUndoOutcome;
    const r = this.footprintReceipts.find((x) => x.id === id);
    if (!r)
      return {
        undone: false,
        reason: "nothing_to_undo",
        error: "no such receipt",
      };
    r.undone_at = new Date().toISOString();
    return {
      undone: true,
      receipt: structuredClone(r),
      restored: r.archive_refs.map((a) => a.split("/").pop() ?? a),
    };
  }

  async refreshFootprint(fetch: boolean): Promise<void> {
    this.footprintRefreshCalls.push(fetch);
  }

  async compareFootprint(
    repo: string,
    a: string,
    b: string,
  ): Promise<FootprintCompare> {
    this.footprintCompareCalls.push({ repo, a, b });
    if (this.compareOutcome) return this.compareOutcome(repo, a, b);
    return { a, b, only_a: 0, only_b: 0, shared: 0 };
  }

  async planFootprintCleanup(
    req: FootprintCleanupRequest,
  ): Promise<FootprintCleanupPlan> {
    this.footprintCleanupCalls.push({ plan: true, req });
    if (this.footprintPlanOutcome)
      return structuredClone(this.footprintPlanOutcome);
    return {
      mode: req.mode,
      actions: [],
      skipped: [],
      bytes: 0,
      folders: 0,
      branches: 0,
      discards: 0,
      repos: 0,
    };
  }

  async cleanupFootprint(
    req: FootprintCleanupRequest,
  ): Promise<FootprintCleanupResult> {
    this.footprintCleanupCalls.push({ plan: false, req });
    if (this.footprintCleanupOutcome)
      return structuredClone(this.footprintCleanupOutcome);
    return { done: [], skipped: [], bytes: 0 };
  }

  async listFootprintArchive(): Promise<FootprintArchived[]> {
    return structuredClone(this.footprintArchive);
  }

  async restoreFootprintArchive(
    repo: string,
    ref: string,
  ): Promise<{ branch: string }> {
    this.footprintRestoreCalls.push({ repo, ref });
    const hit = this.footprintArchive.find(
      (a) => a.repo === repo && a.ref === ref,
    );
    return { branch: hit?.branch ?? ref.split("/").pop() ?? ref };
  }

  // --- Changes tab / rail: change sets a test can replace, plus every call ---
  /** What getChangeSet serves, by session id; absent reads as an empty set. */
  readonly changeSets = new Map<string, ChangeSet>(
    Object.entries(fixtureChangeSets).map(([id, cs]) => [
      id,
      structuredClone(cs),
    ]),
  );
  readonly changeSetCalls: { sessionId: string; vs?: ChangeBaselineId }[] = [];
  /** The signal each getChangeSet call carried, in call order. */
  readonly changeSetSignals: (AbortSignal | undefined)[] = [];
  /** A function lets a test fail or hold back a fetch. An abort rejects the call with an AbortError either way. */
  changeSetOutcome?: (
    sessionId: string,
    vs?: ChangeBaselineId,
  ) => Promise<ChangeSet>;
  readonly deleteScratchCalls: { sessionId: string; paths: string[] }[] = [];
  /** Undefined deletes every requested path that is scratch in changeSets. */
  deleteScratchOutcome?: DeleteScratchResult;

  async getChangeSet(
    sessionId: string,
    vs?: ChangeBaselineId,
    opts: RequestOptions = {},
  ): Promise<ChangeSet> {
    this.changeSetCalls.push({ sessionId, vs });
    this.changeSetSignals.push(opts.signal);
    if (this.changeSetOutcome)
      return abortable(this.changeSetOutcome(sessionId, vs), opts.signal);
    const cs = this.changeSets.get(sessionId);
    // As the Router serves it (docs/GIT-STATE-DESIGN.md): with updating,
    // false unless the fixture says otherwise.
    return abortable(
      Promise.resolve(
        cs
          ? {
              updating: false,
              ...structuredClone(cs),
              baseline: vs ?? cs.baseline,
            }
          : { ...emptyChangeSet(vs), updating: false },
      ),
      opts.signal,
    );
  }

  async deleteScratch(
    sessionId: string,
    paths: string[],
  ): Promise<DeleteScratchResult> {
    this.deleteScratchCalls.push({ sessionId, paths });
    if (this.deleteScratchOutcome)
      return structuredClone(this.deleteScratchOutcome);
    const cs = this.changeSets.get(sessionId);
    const result: DeleteScratchResult = { deleted: [], skipped: [] };
    for (const p of paths) {
      const f = cs?.files.find((x) => x.path === p);
      if (f?.tier === "scratch") result.deleted.push(p);
      else result.skipped.push({ path: p, reason: "not a scratch file" });
    }
    if (cs) cs.files = cs.files.filter((f) => !result.deleted.includes(f.path));
    return result;
  }

  async getCommitFileDiff(
    _sessionId: string,
    hash: string,
    path: string,
  ): Promise<FileDiff> {
    const diff = this.commitFileDiffs[`${hash}:${path}`];
    if (!diff)
      throw new Error(`no fixture diff for commit ${hash} path ${path}`);
    return diff;
  }

  // --- Commit and Land: canned answers a test can swap, plus every call ---
  worktreeStatus: WorktreeStatus = structuredClone(fixtureWorktreeStatus);
  /**
   * The Commit dialog's plan. Unset, it is worktreeStatus as one primary
   * repo whose files are all the session's own — the single-repo case every
   * flow before COMMIT-LAND-PUSH D2 assumed.
   */
  commitPlan?: CommitPlan;
  readonly commitPlanCalls: string[] = [];
  /**
   * A CommitError makes commitSession throw it as CommitRefusedError;
   * undefined commits whatever was asked. A function answers per request
   * (one repo committing, another refusing).
   */
  commitOutcome?:
    | CommitResult
    | CommitError
    | ((req: CommitRequest) => CommitResult | CommitError | undefined);
  readonly commitCalls: { sessionId: string; req: CommitRequest }[] = [];
  undoOutcome?: UndoCommitResult;
  readonly undoCalls: { sessionId: string; hash: string; repo?: string }[] = [];
  draftOutcome: CommitDraft | CommitError = {
    message: "deploy: detect Ubuntu 24.04 runners by codename",
  };
  readonly draftCalls: {
    sessionId: string;
    paths?: string[];
    repo?: string;
  }[] = [];
  /** A function answers per request, and lets a test hold the answer back (Landing… stays up until it resolves). */
  landOutcome:
    LandResult | ((req: LandRequest) => LandResult | Promise<LandResult>) = {
    outcome: "landed",
    branch: "mads/session/session-isolated",
    base: "main",
    merge_commit: "7be2d31aa0",
    fast_forwarded: true,
  };
  readonly landCalls: string[] = [];
  /** Every landSession request, with its session (landCalls keeps the bare ids older tests read). */
  readonly landRequests: { sessionId: string; req: LandRequest }[] = [];
  /** What getLandPreview answers; a function answers per request (a changed base reloads it). */
  landPreview:
    LandPreview | ((opts: { repo?: string; base?: string }) => LandPreview) =
    structuredClone(fixtureLandPreview);
  readonly landPreviewCalls: {
    sessionId: string;
    repo?: string;
    base?: string;
  }[] = [];
  landDraftOutcome: CommitDraft | CommitError = {
    message: "deploy: detect Ubuntu runners by codename",
  };
  readonly landDraftCalls: {
    sessionId: string;
    repo?: string;
    base?: string;
  }[] = [];

  async getWorktreeStatus(
    _sessionId: string,
    _repo?: string,
  ): Promise<WorktreeStatus> {
    return structuredClone(this.worktreeStatus);
  }

  async getCommitPlan(
    sessionId: string,
    opts: RequestOptions = {},
  ): Promise<CommitPlan> {
    if (opts.signal?.aborted) throw abortError();
    this.commitPlanCalls.push(sessionId);
    const plan = structuredClone(this.commitPlan ?? this.planFromStatus());
    // The Router lists move targets only when there's something to move;
    // unset, a file can move into any of the plan's repos.
    if (plan.outside.length > 0)
      plan.move_targets ??= plan.repos.map((r) => r.root);
    else delete plan.move_targets;
    return plan;
  }

  // --- Move into a repo (COMMIT-LAND-PUSH D4) ---
  /** A MoveError makes moveFile throw it as MoveRefusedError; a function answers per request. Unset, the move happens. */
  moveOutcome?: MoveError | ((req: MoveRequest) => MoveError | undefined);
  readonly moveCalls: { sessionId: string; req: MoveRequest }[] = [];
  /** What getMoveFolders answers, for any repo. */
  moveFolders: MoveFolder[] = [
    { path: "docs/mockups/", matches: 3 },
    { path: "docs/" },
    { path: "scripts/" },
    { path: "ui/" },
    { path: "ui/src/" },
  ];
  readonly moveFolderCalls: {
    sessionId: string;
    repo: string;
    ext?: string;
  }[] = [];

  /**
   * Moves the file the way the Router records it: gone from the plan's
   * outside, and in the target repo's files as the session's own (the
   * repo joins the plan if it had nothing uncommitted).
   */
  async moveFile(sessionId: string, req: MoveRequest): Promise<MoveResult> {
    this.moveCalls.push({ sessionId, req });
    const out =
      typeof this.moveOutcome === "function"
        ? this.moveOutcome(req)
        : this.moveOutcome;
    if (out) throw new MoveRefusedError(out, out.code === "failed" ? 500 : 409);
    const plan = (this.commitPlan ??= this.planFromStatus());
    const entry = plan.outside.find((f) => f.path === req.path);
    if (!entry)
      throw new MoveRefusedError(
        { code: "missing", error: "That file isn't there any more." },
        404,
      );
    plan.outside = plan.outside.filter((f) => f !== entry);
    const name = req.path.slice(req.path.lastIndexOf("/") + 1);
    const rel = `${(req.dir ?? "").replace(/^\/+|\/+$/g, "")}/${name}`.replace(
      /^\//,
      "",
    );
    let repo = plan.repos.find((r) => r.root === req.repo);
    if (!repo) {
      repo = { root: req.repo, files: [] };
      plan.repos.push(repo);
    }
    repo.files.push({ path: rel, kind: "added", mine: true });
    return { path: `${req.repo}/${rel}` };
  }

  // --- Push (COMMIT-LAND-PUSH D5) ---
  /** What getPushPreview answers; a function answers per request (a second call after "moved"). */
  pushPreview:
    | PushPreview
    | ((opts: { repo?: string; target?: PushTarget }) => PushPreview) =
    structuredClone(fixturePushPreview);
  readonly pushPreviewCalls: {
    sessionId: string;
    repo?: string;
    target?: PushTarget;
  }[] = [];
  /** Unset, the push goes through: every commit the preview listed, and the pushed checkout's `ahead` drops to 0. */
  pushOutcome?: PushResult | ((req: PushRequest) => PushResult);
  readonly pushCalls: { sessionId: string; req: PushRequest }[] = [];

  async getPushPreview(
    sessionId: string,
    {
      signal,
      ...opts
    }: { repo?: string; target?: PushTarget } & RequestOptions = {},
  ): Promise<PushPreview> {
    if (signal?.aborted) throw abortError();
    this.pushPreviewCalls.push({ sessionId, ...opts });
    return structuredClone(
      typeof this.pushPreview === "function"
        ? this.pushPreview(opts)
        : this.pushPreview,
    );
  }

  async pushSession(sessionId: string, req: PushRequest): Promise<PushResult> {
    this.pushCalls.push({ sessionId, req });
    const out =
      typeof this.pushOutcome === "function"
        ? this.pushOutcome(req)
        : this.pushOutcome;
    if (out) return structuredClone(out);
    const preview =
      typeof this.pushPreview === "function"
        ? this.pushPreview(req)
        : this.pushPreview;
    const repos = this.sessionRepos[sessionId];
    const pushed =
      repos?.find((r) => (req.repo ? r.root === req.repo : r.primary)) ??
      repos?.[0];
    if (pushed) {
      const wt = req.target === "base" ? pushed.base_worktree : pushed.worktree;
      if (wt) wt.ahead = 0;
    }
    return {
      outcome: "pushed",
      branch: preview.branch,
      remote: preview.remote,
      remote_branch: preview.remote_branch,
      head: preview.head,
      rebased: req.rebase || undefined,
      pushed: preview.ahead,
    };
  }

  // --- Repo state (COMMIT-LAND-PUSH D10) ---
  /**
   * GET /sessions/{id}/repos, by session. Unset for a session, it's derived
   * from the record: an isolated session's worktree and its base checkout,
   * else its folder's checkout on main — nothing to push either way.
   */
  sessionRepos: Record<string, SessionRepoState[]> = {};
  readonly sessionReposCalls: string[] = [];
  /** The signal each getSessionRepos call carried, in call order. */
  readonly sessionReposSignals: (AbortSignal | undefined)[] = [];

  async getSessionRepos(
    sessionId: string,
    opts: RequestOptions = {},
  ): Promise<SessionRepoState[]> {
    if (opts.signal?.aborted) throw abortError();
    this.sessionReposCalls.push(sessionId);
    this.sessionReposSignals.push(opts.signal);
    const set = this.sessionRepos[sessionId];
    if (set) return structuredClone(set);
    const session = this.sessions.get(sessionId);
    return session ? fixtureReposFor(session) : [];
  }

  /** Sessions whose GET /repos says X-Mads-Updating: 1. */
  readonly sessionReposUpdating = new Set<string>();
  /** Sessions whose GET /repos omits the git state headers (an older Router). */
  readonly sessionReposLegacy = new Set<string>();

  async getSessionReposState(
    sessionId: string,
    opts: RequestOptions = {},
  ): Promise<SessionReposAnswer> {
    // Through getSessionRepos, so a test's spy on it sees every read.
    const repos = await this.getSessionRepos(sessionId, opts);
    if (this.sessionReposLegacy.has(sessionId))
      return { repos, updating: false, gitState: false };
    return {
      repos,
      updating: this.sessionReposUpdating.has(sessionId),
      computedAt: new Date().toISOString(),
      gitState: true,
    };
  }

  async getRepoState(path: string): Promise<RepoWorktree> {
    for (const set of Object.values(this.sessionRepos)) {
      for (const r of set) {
        for (const wt of [r.worktree, r.base_worktree])
          if (wt?.path === path) return structuredClone(wt);
      }
    }
    throw new Error(`fixture repo state not found: ${path}`);
  }

  /**
   * Test hook: delivers a session-less repo.changed on the stubbed event
   * bus (tests stub EventSource with FakeEventSource), as the Router does
   * once a repo's ref files settle.
   */
  static emitRepoChanged(
    gitDir: string,
    repo = gitDir.replace(/\/\.git\/?$/, ""),
    seq = ++repoChangedSeq,
  ): void {
    const data = JSON.stringify({
      seq,
      type: "repo.changed",
      actor: "system",
      timestamp: new Date().toISOString(),
      payload: { repo, git_dir: gitDir },
    });
    for (const source of FakeEventSource.instances) {
      if (!source.closed && source.url.includes("repo.changed"))
        source.emit("repo.changed", data);
    }
  }

  /**
   * The Router's session.git_state_updated (docs/GIT-STATE-DESIGN.md) to
   * every open stream subscribed to it: a recompute of `parts` finished,
   * `changed` (default: all of them) differing from before.
   */
  static emitGitStateUpdated(
    sessionId: string,
    parts: GitStatePart[],
    opts: {
      changed?: GitStatePart[];
      generation?: number;
      seq?: number;
      baseline?: ChangeBaselineId;
    } = {},
  ): void {
    const payload: GitStateUpdatedPayload = {
      session_id: sessionId,
      parts,
      generation: opts.generation ?? ++gitStateGeneration,
      changed: opts.changed ?? parts,
      ...(opts.baseline ? { baseline: opts.baseline } : {}),
    };
    const data = JSON.stringify({
      seq: opts.seq ?? ++repoChangedSeq,
      type: "session.git_state_updated",
      actor: "router",
      session_id: sessionId,
      timestamp: new Date().toISOString(),
      payload,
    });
    for (const source of FakeEventSource.instances) {
      if (!source.closed && source.url.includes("session.git_state_updated"))
        source.emit("session.git_state_updated", data);
    }
  }

  async getMoveFolders(
    sessionId: string,
    repo: string,
    ext?: string,
  ): Promise<MoveFolder[]> {
    this.moveFolderCalls.push(
      ext ? { sessionId, repo, ext } : { sessionId, repo },
    );
    return structuredClone(this.moveFolders);
  }

  private planFromStatus(): CommitPlan {
    const st = this.worktreeStatus;
    if (!st.folder || st.files.length === 0) return { repos: [], outside: [] };
    return {
      repos: [
        {
          root: st.folder,
          branch: st.branch,
          isolated: st.isolated || undefined,
          primary: true,
          files: st.files.map((f) => ({ ...f, mine: true })),
        },
      ],
      outside: [],
    };
  }

  readonly refreshWorktreeCountsCalls: string[] = [];
  /** A function lets a test hold back or fail a refresh. An abort rejects the call with an AbortError either way. */
  refreshWorktreeCountsOutcome?: (sessionId: string) => Promise<void>;
  async refreshWorktreeCounts(
    sessionId: string,
    opts: RequestOptions = {},
  ): Promise<void> {
    this.refreshWorktreeCountsCalls.push(sessionId);
    if (this.refreshWorktreeCountsOutcome) {
      return abortable(
        this.refreshWorktreeCountsOutcome(sessionId),
        opts.signal,
      );
    }
    if (opts.signal?.aborted) throw abortError();
  }

  readonly revalidateGitStateCalls: {
    sessionId: string;
    req: GitStateRevalidate;
  }[] = [];
  /** A function lets a test hold back a revalidate's answer (or announce before it). */
  revalidateGitStateOutcome?: (
    sessionId: string,
    req: GitStateRevalidate,
  ) => Promise<void>;
  async revalidateGitState(
    sessionId: string,
    req: GitStateRevalidate,
    opts: RequestOptions = {},
  ): Promise<void> {
    this.revalidateGitStateCalls.push({ sessionId, req });
    if (this.revalidateGitStateOutcome)
      return abortable(
        this.revalidateGitStateOutcome(sessionId, req),
        opts.signal,
      );
    if (opts.signal?.aborted) throw abortError();
  }

  async commitSession(
    sessionId: string,
    req: CommitRequest,
  ): Promise<CommitResult> {
    this.commitCalls.push({ sessionId, req });
    const out =
      typeof this.commitOutcome === "function"
        ? this.commitOutcome(req)
        : this.commitOutcome;
    if (out && "code" in out)
      throw new CommitRefusedError(out, out.code === "git_failed" ? 422 : 400);
    if (out) return out;
    const plan = this.commitPlan ?? this.planFromStatus();
    const repo = req.repo
      ? plan.repos.find((r) => r.root === req.repo)
      : (plan.repos.find((r) => r.primary) ?? plan.repos[0]);
    if (req.repo && !repo) {
      throw new CommitRefusedError(
        {
          code: "unknown_repo",
          error: "That repo isn't one this session works in.",
        },
        400,
      );
    }
    const paths = req.paths?.length
      ? req.paths
      : (repo?.files.filter((f) => f.mine).map((f) => f.path) ??
        this.worktreeStatus.files.map((f) => f.path));
    return {
      hash: "a41c09e5d2",
      message: req.message || "drafted",
      drafted: !req.message,
      undoable: true,
      paths: paths.map((path) => ({ path, status: "committed" })),
    };
  }

  async undoCommit(
    sessionId: string,
    hash: string,
    repo?: string,
  ): Promise<UndoCommitResult> {
    this.undoCalls.push(repo ? { sessionId, hash, repo } : { sessionId, hash });
    return this.undoOutcome ?? { undone: true, hash };
  }

  async draftCommitMessage(
    sessionId: string,
    paths?: string[],
    repo?: string,
  ): Promise<CommitDraft> {
    this.draftCalls.push(
      repo ? { sessionId, paths, repo } : { sessionId, paths },
    );
    const out = this.draftOutcome;
    if ("code" in out) throw new CommitRefusedError(out, 409);
    return out;
  }

  async landSession(sessionId: string, req: LandRequest): Promise<LandResult> {
    this.landCalls.push(sessionId);
    this.landRequests.push({ sessionId, req });
    const out = this.landOutcome;
    return typeof out === "function" ? out(req) : out;
  }

  async getLandPreview(
    sessionId: string,
    { signal, ...opts }: { repo?: string; base?: string } & RequestOptions = {},
  ): Promise<LandPreview> {
    if (signal?.aborted) throw abortError();
    this.landPreviewCalls.push({ sessionId, ...opts });
    const out =
      typeof this.landPreview === "function"
        ? this.landPreview(opts)
        : this.landPreview;
    const preview = structuredClone(out);
    // A base asked for is the one the preview is about, as the Router answers.
    if (opts.base && typeof this.landPreview !== "function") {
      preview.base = opts.base;
      preview.base_source = "chosen";
    }
    return preview;
  }

  async draftLandMessage(
    sessionId: string,
    opts: { repo?: string; base?: string } = {},
  ): Promise<CommitDraft> {
    this.landDraftCalls.push({ sessionId, ...opts });
    const out = this.landDraftOutcome;
    if ("code" in out) throw new CommitRefusedError(out, 409);
    return out;
  }

  /** Seeded control-plane event log — empty by default so the Conversation tab's history-merge fetch (T17) is a no-op unless a test seeds envelopes via seedEvent. */
  private readonly eventLog: Envelope[] = [];

  /** Test hook: seeds one persisted envelope for getEvents to replay. */
  seedEvent(envelope: Envelope): void {
    this.eventLog.push(envelope);
  }

  async getEvents(filter: {
    sessionId: string;
    since?: number;
    types?: string[];
  }): Promise<Envelope[]> {
    // The real service's cap: at most one page, oldest first (getAllEvents pages).
    return this.eventLog
      .filter(
        (e) =>
          (!filter.sessionId || e.session_id === filter.sessionId) &&
          (filter.since === undefined || e.seq > filter.since) &&
          (!filter.types?.length || filter.types.includes(e.type)),
      )
      .sort((a, b) => a.seq - b.seq)
      .slice(0, EVENTS_BATCH_LIMIT);
  }

  /** Seeded tool-diff captures by tool_use_id — absent means the real route's 404 ("keep the input-derived diff"). */
  private readonly toolDiffs = new Map<string, ToolDiff>();

  /** Test hook: seeds a shadow-store capture for getToolDiff. */
  seedToolDiff(toolUseId: string, diff: ToolDiff): void {
    this.toolDiffs.set(toolUseId, diff);
  }

  async getToolDiff(
    _sessionId: string,
    toolUseId: string,
  ): Promise<ToolDiff | null> {
    return this.toolDiffs.get(toolUseId) ?? null;
  }

  // --- Sessions (session-agnostic) ---
  async listSessions(): Promise<Session[]> {
    return Array.from(this.sessions.values());
  }

  async createSession(): Promise<{ session: Session; addr: string }> {
    throw new Error("not fixtured: createSession");
  }

  // No server rules to run: echoes the payload as an accepted create.
  async validateSession(
    payload: CreateSessionPayload,
  ): Promise<SessionValidation> {
    return {
      dir: payload.dir ?? "",
      isolation: payload.isolation ?? "worktree",
      workspace: payload.workspace,
      errors: [],
    };
  }

  // --- Config ---
  async getConfig(): Promise<Config> {
    return fixtureConfig;
  }

  async updateConfig(): Promise<Config> {
    throw new Error("not fixtured: updateConfig");
  }

  async getFastModelStatus(): Promise<FastModelStatus> {
    return fixtureFastModelStatus;
  }

  // --- Profiles ---
  async listProfiles(): Promise<Profile[]> {
    return fixtureProfiles;
  }

  async createProfile(): Promise<Profile> {
    throw new Error("not fixtured: createProfile");
  }

  async updateProfile(): Promise<Profile> {
    throw new Error("not fixtured: updateProfile");
  }

  async deleteProfile(): Promise<void> {
    throw new Error("not fixtured: deleteProfile");
  }

  async activateProfile(): Promise<Config> {
    throw new Error("not fixtured: activateProfile");
  }

  // --- Credentials ---
  async listCredentials(): Promise<string[]> {
    throw new Error("not fixtured: listCredentials");
  }

  async createCredential(): Promise<{ name: string }> {
    throw new Error("not fixtured: createCredential");
  }

  async deleteCredential(): Promise<void> {
    throw new Error("not fixtured: deleteCredential");
  }

  async listCredentialEnvCandidates(): Promise<EnvCandidates> {
    throw new Error("not fixtured: listCredentialEnvCandidates");
  }

  async scanConversationImports(): Promise<ConversationImportScan> {
    return fixtureConversationImportScan;
  }

  async importConversations(): Promise<ConversationImportResult> {
    return {
      imported: fixtureConversationImportScan.total,
      skipped_existing: 0,
    };
  }

  async importCredentials(): Promise<{ imported: string[] }> {
    throw new Error("not fixtured: importCredentials");
  }

  // --- Preflight ---
  async getPreflightChecks(): Promise<PreflightCheck[]> {
    return fixturePreflightChecks;
  }

  // --- Harness inventory ---
  // Pins change the choice the way the Router does: a pinned copy is
  // chosen; clearing goes back to the copy on PATH.
  private harnessPins = new Map<string, string>();

  async getHarnesses(): Promise<HarnessInventory> {
    return applyHarnessPins(fixtureHarnessInventory, this.harnessPins);
  }

  async rescanHarnesses(): Promise<HarnessInventory> {
    return this.getHarnesses();
  }

  async pinHarness(id: string, path: string): Promise<HarnessInventory> {
    const h = fixtureHarnessInventory.harnesses.find((x) => x.id === id);
    if (!h) throw new Error(`unknown harness: "${id}"`);
    const copy = h.copies.find((c) => c.path === path);
    if (!copy || copy.desktop_app || copy.unusable)
      throw new Error(`not a usable copy of this harness: ${path}`);
    this.harnessPins.set(id, path);
    return this.getHarnesses();
  }

  async clearHarnessPin(id: string): Promise<HarnessInventory> {
    this.harnessPins.delete(id);
    return this.getHarnesses();
  }

  async getHarnessLatest(): Promise<Record<string, HarnessLatest>> {
    return fixtureHarnessLatest;
  }

  // An update "finishes" at once, landing on the latest version.
  private harnessJobs = new Map<string, HarnessUpdateAction>();

  async startHarnessUpdate(id: string): Promise<HarnessUpdateAction> {
    const h = fixtureHarnessInventory.harnesses.find((x) => x.id === id);
    if (!h?.update?.argv) throw new Error("no update command for this copy");
    const from = h.copies.find((c) => c.chosen)?.version;
    const job: HarnessUpdateJob = {
      harness: id,
      argv: h.update.argv,
      state: "running",
      started_at: new Date().toISOString(),
      from_version: from,
    };
    const action = { id: `act-${id}`, version: 1, ended: false, job };
    this.harnessJobs.set(id, {
      ...action,
      version: 2,
      ended: true,
      job: {
        ...job,
        state: "succeeded",
        to_version: fixtureHarnessLatest[id]?.version ?? from,
        output: "updated",
      },
    });
    return action;
  }

  async getHarnessUpdate(id: string): Promise<HarnessUpdateAction> {
    const j = this.harnessJobs.get(id);
    if (!j) throw new Error("no such action");
    return j;
  }

  // --- Update (W7.5 §14.3) ---
  async getVersion(): Promise<VersionInfo> {
    return fixtureVersionInfo;
  }

  async checkForUpdate(): Promise<UpdateCheckResult> {
    return fixtureUpdateCheckResult;
  }

  async getUpdateStatus(): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  async stageUpdate(): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  async applyUpdate(_mode: UpdateMode): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  async cancelUpdate(): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  async answerUpdateCountdown(_action: "proceed" | "cancel"): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  async installAppUpdate(): Promise<UpdateStatus> {
    return structuredClone(fixtureUpdateStatus);
  }

  // --- Providers / behaviors / models ---
  async listProviders(): Promise<ProviderInfo[]> {
    return fixtureProviders;
  }

  async listProviderNames(): Promise<Provider[]> {
    throw new Error("not fixtured: listProviderNames");
  }

  async listProviderBehaviors(): Promise<BehaviorInfo[]> {
    return fixtureProviderBehaviors;
  }

  async listModels(): Promise<Model[]> {
    throw new Error("not fixtured: listModels");
  }

  async listModelCatalog(): Promise<ModelCatalog> {
    throw new Error("not fixtured: listModelCatalog");
  }

  async refreshModelCatalog(): Promise<ModelCatalog> {
    throw new Error("not fixtured: refreshModelCatalog");
  }

  // --- Metrics ---
  async metricsCost(): Promise<CostMetrics> {
    throw new Error("not fixtured: metricsCost");
  }

  async metricsAgentLeaderboard(): Promise<AgentLeaderboardEntry[]> {
    throw new Error("not fixtured: metricsAgentLeaderboard");
  }

  async metricsTaskOutcomes(): Promise<TaskOutcomes> {
    throw new Error("not fixtured: metricsTaskOutcomes");
  }

  async metricsCapabilityUsage(): Promise<CapabilityUsage[]> {
    throw new Error("not fixtured: metricsCapabilityUsage");
  }

  async metricsPipelineRuns(_sessionId?: string): Promise<PipelineRun[]> {
    throw new Error("not fixtured: metricsPipelineRuns");
  }

  // --- Templates ---
  async listTemplates(): Promise<Template[]> {
    throw new Error("not fixtured: listTemplates");
  }

  async createTemplate(): Promise<Template> {
    throw new Error("not fixtured: createTemplate");
  }

  async updateTemplate(): Promise<Template> {
    throw new Error("not fixtured: updateTemplate");
  }

  async deleteTemplate(): Promise<void> {
    throw new Error("not fixtured: deleteTemplate");
  }

  async validateTemplate(): Promise<{ valid: boolean }> {
    throw new Error("not fixtured: validateTemplate");
  }

  async validateAllTemplates(): Promise<TemplateValidationResult[]> {
    throw new Error("not fixtured: validateAllTemplates");
  }

  // --- Workspaces ---
  async listWorkspaces(): Promise<Workspace[]> {
    return fixtureWorkspaces;
  }

  // --- Session defaults (Launchpad preview) ---
  async getSessionDefaults(): Promise<SessionDefaults> {
    return this.sessionDefaults;
  }

  async completeDirs(): Promise<DirCompletion[]> {
    return [];
  }

  async createWorkspace(): Promise<Workspace> {
    throw new Error("not fixtured: createWorkspace");
  }

  async updateWorkspace(): Promise<Workspace> {
    throw new Error("not fixtured: updateWorkspace");
  }

  async deleteWorkspace(): Promise<void> {
    throw new Error("not fixtured: deleteWorkspace");
  }

  // --- Agents (Library) ---
  async listAgents(): Promise<Agent[]> {
    throw new Error("not fixtured: listAgents");
  }

  async createAgent(): Promise<Agent> {
    throw new Error("not fixtured: createAgent");
  }

  async updateAgent(): Promise<Agent> {
    throw new Error("not fixtured: updateAgent");
  }

  async deleteAgent(): Promise<void> {
    throw new Error("not fixtured: deleteAgent");
  }

  async generateAgent(_body: GenerateAgentBody): Promise<{ job_id: string }> {
    throw new Error("not fixtured: generateAgent");
  }

  async describeAgent(): Promise<{ result: string }> {
    throw new Error("not fixtured: describeAgent");
  }

  async suggestAgentCapabilities(): Promise<CapabilitySuggestion> {
    throw new Error("not fixtured: suggestAgentCapabilities");
  }

  async refineAgent(): Promise<{ result: string }> {
    throw new Error("not fixtured: refineAgent");
  }

  // --- Capabilities (Library) ---
  async listCapabilities(): Promise<Capability[]> {
    return fixtureCapabilityRegistry;
  }

  async getCapability(): Promise<Capability> {
    throw new Error("not fixtured: getCapability");
  }

  async createCapability(): Promise<Capability> {
    throw new Error("not fixtured: createCapability");
  }

  async updateCapability(): Promise<Capability> {
    throw new Error("not fixtured: updateCapability");
  }

  async deleteCapability(): Promise<void> {
    throw new Error("not fixtured: deleteCapability");
  }

  async diagnoseCapability(): Promise<DiagnoseResult> {
    throw new Error("not fixtured: diagnoseCapability");
  }

  // --- Tasks (session-agnostic) ---
  async listAllTasks(status?: TaskStatus): Promise<Task[]> {
    return [...this.tasks.values()].filter(
      (t) => !status || t.status === status,
    );
  }

  // --- Retro ---
  async listRetros(): Promise<Retro[]> {
    return fixtureRetroList;
  }

  async getRetro(id: string): Promise<Retro> {
    if (id !== fixtureRetro.id)
      throw new Error(`fixture retro not found: ${id}`);
    return fixtureRetro;
  }

  async startRetro(): Promise<{ job_id: string; retro_id: string }> {
    throw new Error("not fixtured: startRetro");
  }

  async acceptDpa(): Promise<void> {
    throw new Error("not fixtured: acceptDpa");
  }

  async rejectDpa(): Promise<void> {
    throw new Error("not fixtured: rejectDpa");
  }

  async createRetroFollowUpSession(): Promise<{
    session: Session;
    addr: string;
    tasks: Task[];
  }> {
    throw new Error("not fixtured: createRetroFollowUpSession");
  }

  // --- Jobs ---
  async cancelJob(): Promise<void> {
    throw new Error("not fixtured: cancelJob");
  }

  // --- Pipeline ---
  async createPipelineRun(): Promise<{ run_id: string }> {
    throw new Error("not fixtured: createPipelineRun");
  }

  async cancelPipelineRun(): Promise<void> {
    throw new Error("not fixtured: cancelPipelineRun");
  }

  async pipelinePickup(): Promise<PipelinePickup> {
    return { shared_directory: false, tasks: [] };
  }

  async retryTask(): Promise<Task> {
    throw new Error("not fixtured: retryTask");
  }

  // --- Registry (Library, flag-gated — W7.6) ---
  async registryIndex(): Promise<RegistryEntry[]> {
    throw new Error("not fixtured: registryIndex");
  }

  async installRegistryItem(): Promise<{ job_id: string }> {
    throw new Error("not fixtured: installRegistryItem");
  }

  async updateRegistryItem(): Promise<{ job_id: string }> {
    throw new Error("not fixtured: updateRegistryItem");
  }

  async publishRegistryItems(): Promise<{ job_id: string }> {
    throw new Error("not fixtured: publishRegistryItems");
  }

  async getSessionDelegates(sessionId: string): Promise<Delegate[]> {
    return this.delegates
      .filter((d) => d.session_id === sessionId)
      .map((d) => structuredClone(d));
  }

  async listDelegates(state?: DelegateState): Promise<Delegate[]> {
    return this.delegates
      .filter((d) => !state || d.state === state)
      .map((d) => structuredClone(d));
  }

  async listDelegatesEndedAfter(endedAfter: string): Promise<Delegate[]> {
    const cutoff = Date.parse(endedAfter);
    return (
      this.delegates
        // Waiting ones are live, as the store's LiveOrEndedAfter serves them.
        .filter(
          (d) =>
            isLiveDelegate(d) ||
            (d.ended_at !== undefined && Date.parse(d.ended_at) >= cutoff),
        )
        .map((d) => structuredClone(d))
    );
  }

  async getDelegateTranscript(
    sessionId: string,
    harnessId: string,
  ): Promise<DelegateTranscript> {
    const t = this.delegateTranscripts.get(`${sessionId}/${harnessId}`);
    return t ? structuredClone(t) : { available: false, messages: [] };
  }

  async getSessionLinks(sessionId: string): Promise<Link[]> {
    return [...this.links.values()].filter(
      (l) =>
        l.granting_session_id === sessionId ||
        l.subject_session_id === sessionId,
    );
  }

  /** Every listLinks call's ids, in call order. */
  readonly listLinksCalls: string[][] = [];

  async listLinks(sessionIds: string[]): Promise<Link[]> {
    this.listLinksCalls.push([...sessionIds]);
    const ids = new Set(checkLinkSessionIds(sessionIds));
    // Each link once, in insertion order, like getSessionLinks.
    return [...this.links.values()].filter(
      (l) => ids.has(l.granting_session_id) || ids.has(l.subject_session_id),
    );
  }

  async createLink(req: LinkRequest): Promise<Link> {
    if (req.granting_session_id === req.subject_session_id) {
      throw new RouterValidationError([
        {
          field: "subject_session_id",
          message: "a session cannot link to itself",
        },
      ]);
    }
    const reverse = [...this.links.values()].find(
      (l) =>
        l.granting_session_id === req.subject_session_id &&
        l.subject_session_id === req.granting_session_id,
    );
    if (reverse) {
      throw new RouterValidationError([
        {
          field: "subject_session_id",
          message: "a link already exists in the opposite direction",
        },
      ]);
    }
    // Mirrors the Data Service's merge-on-create: a pair holds one link, so
    // re-creating it returns (or updates in place) the existing one.
    const existing = [...this.links.values()].find(
      (l) =>
        !l.implicit &&
        l.granting_session_id === req.granting_session_id &&
        l.subject_session_id === req.subject_session_id,
    );
    if (existing) return this.updateLink(existing.id, req);
    const now = new Date().toISOString();
    const link: Link = {
      id: `link-${this.nextLinkSeq++}`,
      granting_session_id: req.granting_session_id,
      subject_session_id: req.subject_session_id,
      grants: req.grants ?? (req.preset ? PRESET_GRANTS[req.preset] : []),
      cadence: req.cadence ?? "on_signal",
      created_at: now,
      updated_at: now,
    };
    this.links.set(link.id, link);
    return link;
  }

  async updateLink(id: string, req: LinkRequest): Promise<Link> {
    const cur = this.links.get(id);
    const grants = req.grants ?? (req.preset ? PRESET_GRANTS[req.preset] : []);
    if (grants.length === 0) {
      throw new RouterValidationError([
        { field: "grants", message: "must not be empty" },
      ]);
    }
    const now = new Date().toISOString();
    const link: Link = {
      id,
      granting_session_id: cur?.granting_session_id ?? req.granting_session_id,
      subject_session_id: cur?.subject_session_id ?? req.subject_session_id,
      created_at: cur?.created_at ?? now,
      orchestrate_status: cur?.orchestrate_status,
      ...cur,
      grants,
      cadence: req.cadence ?? cur?.cadence ?? "on_signal",
      updated_at: now,
    };
    this.links.set(id, link);
    return link;
  }

  async deleteLink(id: string): Promise<void> {
    this.links.delete(id);
  }
}

// Settings & first-run (W6.10) fixtures.
export const fixtureConfig: Config = {
  synthesis_mode: "light",
  synthesis_auto_approve: false,
  agent_selection_mode: "full",
  default_model_tier: "balanced",
  pipeline_stage_timeout_minutes: 30,
  allow_sleep_during_pipelines: false,
  default_trust: "limited",
  display_mode: "comfortable",
  keybindings: "default",
  theme: "dark",
  palette: "clay",
  stream_speed: "off",
  concurrency_limit: 3,
  synthesis_debounce_ms: 2000,
  log_retention_days: 30,
  feature_flags: {
    multi_repo: false,
    linked_sessions: false,
    remote_registry: false,
    developer: false,
    footprint_auto_cleanup: true,
  },
  onboarding_complete: true,
  platform: "linux",
  fallback_dir: "/home/dev/src/mads",
};

export const fixtureFastModelStatus: FastModelStatus = {
  mode: "provider",
  provider_name: "claude-code",
  provider_completer: true,
  providers: [{ name: "claude-code", completer: true }],
};

export const fixtureSessionDefaults: SessionDefaults = {
  provider: { value: "claudecode", source: "config" },
  model: { value: "claude-sonnet-5", source: "provider_default" },
  agent: {},
  isolation: { value: "worktree", source: "builtin" },
  trust: { value: "limited", source: "config" },
  dir: { value: "/home/user/repo/mads", source: "builtin" },
  dir_status: "git",
};

export const fixtureProfile: Profile = {
  id: "prf_focus",
  name: "focus-mode",
  description: "Fewer distractions, cheaper model tier",
  snapshot: { default_model_tier: "cheapest", concurrency_limit: 1 },
  created_at: "2026-07-14T00:00:00Z",
  updated_at: "2026-07-14T00:00:00Z",
};

export const fixtureProfiles: Profile[] = [fixtureProfile];

// Spans native/emulated/unsupported across the providers so ProvidersPanel's
// table has real styling variance to assert against.
export const fixtureProviders: ProviderInfo[] = [
  {
    name: "claude-code",
    matrix: {
      interactive: "native",
      interrupt: "native",
      one_shot: "native",
      resume: "native",
      transcript: "native",
      model_discovery: "emulated",
      cost_reporting: "native",
      acp: "native",
      pty: "unsupported",
      branching: "unsupported",
      cwd_reroot: "unsupported",
      compaction: "native",
      compaction_focus: "native",
      effort: "native",
    },
    intents: {
      deny_commands: "native",
      path_scope: "unsupported",
      read_only: "native",
      require_approval: "native",
    },
  },
  {
    name: "fake",
    matrix: {
      interactive: "native",
      interrupt: "native",
      one_shot: "native",
      resume: "unsupported",
      transcript: "emulated",
      model_discovery: "unsupported",
      cost_reporting: "emulated",
      acp: "unsupported",
      pty: "native",
      branching: "unsupported",
      cwd_reroot: "unsupported",
      effort: "unsupported",
    },
  },
  // The Antigravity CLI (agy) over ACP, as its design declares it
  // (docs/ANTIGRAVITY-ADAPTER-DESIGN.md §"Capability matrix"): every trust
  // level native, one-shot emulated (ACP has none), delegates and
  // background output unsupported until agy's wire carries them.
  {
    name: "antigravity",
    matrix: {
      interactive: "native",
      interrupt: "native",
      one_shot: "emulated",
      one_shot_stream: "emulated",
      one_shot_resume: "emulated",
      resume: "native",
      transcript: "native",
      model_discovery: "native",
      cost_reporting: "native",
      acp: "native",
      pty: "unsupported",
      trust_limited: "native",
      trust_read_only: "native",
      trust_auto_review: "native",
      ref_announce: "native",
      mcp_servers: "native",
      compaction: "native",
      compaction_focus: "native",
      stable_keys: "native",
      stored_thinking: "native",
      stored_tool_display: "native",
      branching: "native",
      cwd_reroot: "unsupported",
      delegate_lifecycle: "unsupported",
      delegate_transcript: "unsupported",
      delegate_steer: "unsupported",
      delegate_stop: "unsupported",
      background_output: "unsupported",
    },
    intents: {
      deny_commands: "native",
      path_scope: "native",
      read_only: "native",
      require_approval: "native",
    },
  },
];

/**
 * agy's model selector as session/new lists it: `<family>-<effort>` ids with
 * the effort in the display name (providers/agycli/testdata/captures/
 * mac-config.jsonl). Discovered at run time and plan-dependent — a fixture,
 * never a list the UI relies on.
 */
export const fixtureAntigravityModels: Model[] = [
  { id: "gemini-helium-high", name: "Gemini Helium (High)", default: true },
  { id: "gemini-helium-xhigh", name: "Gemini Helium (XHigh)" },
  { id: "gemini-helium-medium", name: "Gemini Helium (Medium)" },
  { id: "gemini-helium-low", name: "Gemini Helium (Low)" },
  { id: "gemini-4-hydrogen-high", name: "Gemini Hydrogen (High)" },
  { id: "gemini-4-hydrogen-xhigh", name: "Gemini Hydrogen (XHigh)" },
  { id: "gemini-4-hydrogen-medium", name: "Gemini Hydrogen (Medium)" },
  { id: "gemini-4-hydrogen-low", name: "Gemini Hydrogen (Low)" },
];

export const fixtureProviderBehaviors: BehaviorInfo[] = [
  { behavior: "interactive", level: "required" },
  { behavior: "interrupt", level: "required" },
  { behavior: "one_shot", level: "required" },
  { behavior: "resume", level: "expected" },
  { behavior: "transcript", level: "expected" },
  { behavior: "model_discovery", level: "expected" },
  { behavior: "cost_reporting", level: "expected" },
  { behavior: "acp", level: "expected" },
  { behavior: "pty", level: "expected" },
  { behavior: "branching", level: "optional" },
  { behavior: "cwd_reroot", level: "optional" },
];

// What the onboarding import step shows against fixtures: Claude Code history
// in two folders, one of which no longer exists.
export const fixtureConversationImportScan: ConversationImportScan = {
  providers: [{ provider: "claude-code", count: 5 }],
  folders: [
    { dir: "/home/dev/work/app", count: 3, exists: true },
    { dir: "/home/dev/old-experiment", count: 2, exists: false },
  ],
  total: 5,
  already_imported: 0,
  looked_for: ["/home/dev/.claude/projects", "/home/dev/.claude/sessions"],
};

/**
 * A device modelled on a real one: Claude Code with Claude Desktop's own
 * copy beside it, codex with its daemon's private copy, goose twice (an old
 * CLI on PATH and Goose Desktop's bundled CLI) plus the Desktop app itself,
 * Kiro and Hermes absent, Qwen Code detect-only, a leftover Copilot config.
 */
/** GET /harnesses/updates for the fixture device: goose and claude are behind, codex current. */
export const fixtureHarnessLatest: Record<string, HarnessLatest> = {
  "claude-code": {
    version: "2.1.334",
    checked_at: "2026-12-02T09:00:00Z",
    source: "npm @anthropic-ai/claude-code",
  },
  codex: {
    version: "0.172.0",
    checked_at: "2026-12-02T09:00:00Z",
    source: "npm @openai/codex",
  },
  goose: {
    version: "1.61.1",
    checked_at: "2026-12-02T09:00:00Z",
    source: "GitHub aaif-goose/goose",
  },
};

export const fixtureHarnessInventory: HarnessInventory = {
  scanned_at: "2026-12-01T22:00:00Z",
  harnesses: [
    {
      id: "claude-code",
      display_name: "Claude Code",
      adapter: "claude-code",
      bin: "claude",
      chosen: "/home/u/.local/bin/claude",
      chosen_by: "path",
      config_home: "/home/u/.claude",
      config_found: true,
      auth: [{ file: ".credentials.json", means: "signed_in", found: true }],
      update: { argv: ["/home/u/.local/bin/claude", "update"] },
      copies: [
        {
          path: "/home/u/.local/bin/claude",
          realpath: "/home/u/.local/share/claude/versions/2.1.322",
          source: "path",
          channel: "claude-native",
          size: 1,
          mod_time: "2026-11-30T10:00:00Z",
          version: "2.1.322",
          chosen: true,
        },
        {
          path: "/home/u/.config/Claude/claude-code/2.1.215/claude",
          realpath: "/home/u/.config/Claude/claude-code/2.1.215/claude",
          source: "copy",
          role: "claude-desktop",
          size: 1,
          mod_time: "2026-10-01T10:00:00Z",
          version: "2.1.215",
        },
      ],
    },
    {
      id: "codex",
      display_name: "Codex (ChatGPT)",
      adapter: "codex",
      bin: "codex",
      chosen: "/home/u/.local/bin/codex",
      chosen_by: "path",
      config_home: "/home/u/.codex",
      config_found: true,
      auth: [{ file: "auth.json", means: "signed_in", found: true }],
      copies: [
        {
          path: "/home/u/.local/bin/codex",
          realpath:
            "/home/u/.codex/packages/standalone/releases/0.172.0/bin/codex",
          source: "path",
          channel: "codex-standalone",
          size: 1,
          mod_time: "2026-11-30T10:00:00Z",
          version: "0.172.0",
          chosen: true,
        },
        {
          path: "/home/u/.codex/packages/app-server-daemon/current/bin/codex",
          realpath:
            "/home/u/.codex/packages/app-server-daemon/releases/0.173.0/bin/codex",
          source: "copy",
          role: "codex-daemon",
          channel: "codex-daemon",
          size: 1,
          mod_time: "2026-12-01T09:00:00Z",
          version: "0.173.0",
        },
      ],
    },
    {
      id: "goose",
      display_name: "goose",
      adapter: "goose",
      bin: "goose",
      chosen: "/home/u/.local/bin/goose",
      chosen_by: "path",
      config_home: "/home/u/.config/goose",
      config_found: true,
      auth: [{ file: "config.yaml", means: "configured", found: true }],
      copies: [
        {
          path: "/home/u/.local/bin/goose",
          realpath: "/home/u/.local/bin/goose",
          source: "path",
          channel: "goose-installer",
          size: 1,
          mod_time: "2026-06-01T10:00:00Z",
          version: "1.45.0",
          chosen: true,
        },
        {
          path: "/usr/bin/goose",
          realpath: "/usr/lib/goose/Goose",
          source: "path",
          channel: "goose-desktop",
          desktop_app: true,
          size: 1,
          mod_time: "2026-10-31T10:00:00Z",
        },
        {
          path: "/usr/lib/goose/resources/bin/goose",
          realpath: "/usr/lib/goose/resources/bin/goose",
          source: "location",
          channel: "goose-desktop",
          size: 1,
          mod_time: "2026-10-31T10:00:00Z",
          version: "1.57.1",
        },
      ],
      notices: [
        {
          code: "versions_differ",
          text: "2 copies at different versions (1.45.0, 1.57.1); mads uses /home/u/.local/bin/goose",
        },
      ],
      update: { argv: ["/home/u/.local/bin/goose", "update"] },
    },
    {
      id: "hermes",
      display_name: "Hermes Agent",
      adapter: "hermes",
      bin: "hermes-acp",
      copies: [],
      config_home: "/home/u/.hermes",
      config_found: false,
      auth: [{ file: "auth.json", means: "signed_in", found: false }],
    },
    {
      id: "kiro-cli",
      display_name: "Kiro CLI",
      adapter: "kiro-cli",
      bin: "kiro-cli",
      copies: [],
      config_home: "/home/u/.kiro",
      config_found: false,
    },
    {
      id: "qwen",
      display_name: "Qwen Code",
      bin: "qwen",
      chosen: "/home/u/.nvm/versions/node/v24.18.0/bin/qwen",
      chosen_by: "path",
      config_home: "/home/u/.qwen",
      config_found: true,
      copies: [
        { path: "/home/u/.nvm/versions/node/v24.18.0/bin/qwen", realpath: "/home/u/.nvm/versions/node/v24.18.0/lib/node_modules/@qwen-code/qwen-code/cli.js", source: "path", channel: "npm", size: 1, mod_time: "2026-11-20T10:00:00Z", version: "0.30.1", chosen: true },
      ],
    },
    {
      id: "copilot",
      display_name: "GitHub Copilot CLI",
      bin: "copilot",
      copies: [],
      config_home: "/home/u/.copilot",
      config_found: true,
      notices: [
        {
          code: "config_without_binary",
          text: "/home/u/.copilot exists but no copilot was found: uninstalled, or installed somewhere mads doesn't look",
        },
      ],
    },
  ],
};

/** The inventory with pins applied the way the Router applies them. */
export function applyHarnessPins(
  inv: HarnessInventory,
  pins: Map<string, string>,
): HarnessInventory {
  return {
    ...inv,
    harnesses: inv.harnesses.map((h): Harness => {
      const pin = pins.get(h.id);
      if (!pin) return h;
      return {
        ...h,
        pin,
        chosen: pin,
        chosen_by: "pin",
        copies: h.copies.map((c) => ({ ...c, chosen: c.path === pin })),
        notices: (h.notices ?? []).map((n) =>
          n.code === "versions_differ"
            ? {
                ...n,
                text: n.text.replace(/mads uses .*$/, `mads uses ${pin}`),
              }
            : n,
        ),
      };
    }),
  };
}

export const fixturePreflightChecks: PreflightCheck[] = [
  { name: "git", healthy: true, detail: "git version 2.43.0" },
  { name: "data_service", healthy: true },
  { name: "provider:claude-code", healthy: true, detail: "claude-code v2.1.3" },
  {
    name: "provider:goose",
    healthy: false,
    warning: true,
    detail: "goose v1.50.1 detected",
    fix_hint: "mads has only been proven against < 1.49.0, detected 1.50.1",
  },
  {
    name: "provider:kiro-cli",
    healthy: false,
    not_installed: true,
    detail: "kiro-cli not found on PATH or in known install locations",
    fix_hint: "install Kiro CLI and ensure `kiro-cli` is on PATH",
    install_url: "https://kiro.dev/docs/cli/",
    install_command: "curl -fsSL https://cli.kiro.dev/install | bash",
  },
  {
    name: "mergiraf",
    healthy: false,
    warning: true,
    optional: true,
    purpose:
      "Lets Land and pipelines merge code edits that touch the same file automatically.",
    detail:
      "not installed — merges use plain git, which stops on any two edits to the same lines or next to each other",
    fix_hint:
      "Optional. Install with `brew install mergiraf`, or download the release binary for your system from https://codeberg.org/mergiraf/mergiraf/releases and put it on your PATH.",
    install_url: "https://codeberg.org/mergiraf/mergiraf/releases",
    install_command: "brew install mergiraf",
  },
];

export const fixtureVersionInfo: VersionInfo = {
  version: "0.1.0-dev",
  dirty: false,
  stamped: true,
};

export const fixtureUpdateCheckResult: UpdateCheckResult = {
  current_version: "0.1.0-dev",
  update_available: false,
};

/** GET /update/status for a Router with nothing to update: no check yet, nothing staged, no mads up. */
export const fixtureUpdateStatus: UpdateStatus = {
  current_version: "0.1.0-dev",
  manifest_url:
    "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json",
  check: null,
  stage: { phase: "idle", done: 0, total: 0 },
  supervisor: { present: false, switch: null },
  pending_request: null,
  busy: { turns: 0, pipeline_tasks: 0 },
};
