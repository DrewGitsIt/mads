import { useCallback, useEffect, useRef, useState } from "react";
import { isGoneError } from "../state/selectionFollowsList";
import { refreshSessions } from "../../../router/sessionsStore";
import { useIsRemoteHost } from "../../../router/hostScope";
import { useSessionLive } from "../../../router/mesh";
import { Button } from "../../../components/Button/Button";
import { Toast } from "../../../components/Toast/Toast";
import { Banner } from "../../../components/Banner/Banner";
import { providerLabel } from "../../settings/providerBehaviors";
import { driftMessage } from "./harnessDrift";
import { useHarnessDrift } from "./useHarnessDrift";
import type { PipelineClient } from "../../../pipeline/client/pipelineClient";
import type { RouterClient } from "../../../router/client";
import { coalesce, type Coalescer } from "../../../router/coalesce";
import { eventsReady, subscribeToEvents } from "../../../router/events";
import {
  SESSION_SHELL_REFETCH_EVENT_TYPES,
  WORKSPACE_SESSION_EVENT_TYPES,
} from "../../../router/sessionEventTypes";
import type { Session } from "../../../router/types";
import {
  EMPTY_OPEN_TASK_BREAKDOWN,
  totalOpenTasks,
  type OpenTaskBreakdown,
  type SessionAgentState,
} from "../rail/railGroups";
import { SessionActionsMenu, shellMenuState } from "../actions/SessionActionsMenu";
import { SessionDeleteConfirmDialog } from "../actions/SessionDeleteConfirmDialog";
import { useShellDockState } from "../../../conversation/ShellDock/dockState";
import { useLiveShells } from "../../../conversation/ShellDock/useLiveShells";
import { requestShellToggle } from "../../../conversation/shellToggleSignal";
import { requestStreamReattach } from "../../../conversation/streamReattachSignal";
import type { ChangesFocus } from "../../../files/changesModel";
import { GitUpdatingIndicator } from "./GitUpdatingIndicator";
import { toWorkspaceTabId, WORKSPACE_TABS, type WorkspaceTabId } from "./tabRegistry";
import { RUN_EVENT_TYPES } from "./usePipelineRunning";
import { useLiveRunTaskCount } from "./useLiveRunTaskCount";
import { useDeviceFrame } from "./useDeviceFrame";
import styles from "./SessionWorkspace.module.css";

export interface SessionWorkspaceProps {
  sessionId: string;
  routerClient: RouterClient;
  pipelineClient: PipelineClient;
  /** This session's open work, computed once by the caller (SessionsSurface already runs useOpenTaskCounts) — not refetched here. Bucketed, not a bare count, because the delete dialog names the buckets. */
  openTaskBreakdown?: OpenTaskBreakdown;
  /** This session's live agent state (useSessionAgentState) — only the delete dialog reads it, and only to say what the turn in flight is doing. */
  agentState?: SessionAgentState;
  /** A string, not a WorkspaceTabId: an old deep link may still name the retired "pipeline" tab (it opens Tasks). */
  initialTab?: string;
  /**
   * Opens the Tasks tab on a run (a run_seq) or on Plan ("new") — the
   * palette's Run pipeline… and the Dashboard's View run. A new object each
   * time, so a repeat request re-applies even if this workspace is open.
   */
  openRun?: { run: number | "new" };
  /**
   * Sleep and wake this session. Not done here: both go through the one
   * controller the surface owns (useSessionSleep), which is what makes the
   * kebab's "Sleep now" ask about unlanded commits exactly as the rail's ✓
   * (Done + sleep) does. Before that, this shell called terminate itself and the
   * question went unasked from the one place you were most likely to have
   * commits waiting.
   */
  onSleep: (session: Session) => void;
  onWake: (session: Session) => void;
  /** Leave this session's workspace for the Launchpad — not a lifecycle action. */
  onClose: () => void;
  /**
   * This session is gone (deleted from its menu, or found missing): move to
   * its neighbour in the rail (SessionsSurface's selection-follows-list).
   * Falls back to onClose when not given.
   */
  onLeave?: () => void;
  /**
   * Delete this session, owned by the surface so the pane moves to the
   * neighbour before the request goes out. Without it, the workspace deletes
   * and then leaves (or closes) itself.
   */
  onDelete?: () => void;
  /** Set for a session just created from the Launchpad — forwarded into the Conversation tab's context only. */
  provisioning?: boolean;
  onProvisioningDone?: () => void;
  pendingFirstMessage?: string;
  onPendingFirstMessageHandled?: () => void;
  /** Open one of this session's delegates as a full-pane view (SessionsSurface owns the main pane). */
  onOpenDelegate?: (harnessId: string) => void;
}

/**
 * Thin per-session shell: back control, name, tab bar. (No activity chip:
 * the rail card's status line already says whether the session is working,
 * sleeping or done, in more useful words than "active".) Tabs
 * lazy-mount on first visit and stay mounted (hidden) after that so a
 * visited tab's own state (composer draft, graph toggle, scroll) survives
 * flipping between tabs — see tabRegistry.tsx for the tab definitions.
 */
export function SessionWorkspace({
  sessionId,
  routerClient,
  pipelineClient,
  openTaskBreakdown = EMPTY_OPEN_TASK_BREAKDOWN,
  agentState,
  initialTab: initialTabRequest,
  openRun,
  onSleep,
  onWake,
  onClose,
  onLeave,
  onDelete,
  provisioning,
  onProvisioningDone,
  pendingFirstMessage,
  onPendingFirstMessageHandled,
  onOpenDelegate,
}: SessionWorkspaceProps) {
  const [session, setSession] = useState<Session | null>(null);
  const initialTab = toWorkspaceTabId(initialTabRequest);
  const [activeTab, setActiveTab] = useState<WorkspaceTabId>(initialTab ?? "conversation");
  const [visited, setVisited] = useState<Set<WorkspaceTabId>>(
    () => new Set([initialTab ?? "conversation"]),
  );
  const [menuOpen, setMenuOpen] = useState(false);
  // The shell menu item reads "Open"/"Show"/"Hide" from these two: the host knows whether a shell lives, the dock store whether it is showing.
  const shellDock = useShellDockState(sessionId);
  const leaveRef = useRef(onLeave);
  leaveRef.current = onLeave;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const remoteHost = useIsRemoteHost();
  const frame = useDeviceFrame();
  const liveShells = useLiveShells();
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [actionError, setActionError] = useState<string>();
  const [running, setRunning] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const [editingName, setEditingName] = useState(false);
  const [draftName, setDraftName] = useState("");
  const [focusFilePath, setFocusFilePath] = useState<string>();
  const [focusCommitFile, setFocusCommitFile] = useState<{ hash: string; path: string }>();
  const [focusChanges, setFocusChanges] = useState<ChangesFocus>();
  const [focusTask, setFocusTask] = useState<{ id: string }>();
  const [focusRun, setFocusRun] = useState<{ run: number | "new" }>();
  const openTaskCount = totalOpenTasks(openTaskBreakdown);
  const runTaskCount = useLiveRunTaskCount(sessionId, pipelineClient, running);

  // The open session's record. Event-driven refetches are coalesced (a
  // reconnect can bring a burst, everything since the bus's cursor, and one
  // per event was a storm of GET /sessions/:id) and single-flight, so an older response can never be
  // the last word. A user action's refetch (after a bounce, a failed rename)
  // goes through now(): immediate, but still in turn with any fetch in flight.
  const sessionFetch = useRef<Coalescer | null>(null);
  const refetchSession = useCallback(() => {
    sessionFetch.current?.now();
  }, []);

  // One session-scoped subscription for everything this shell and its
  // Conversation tab need (session lifecycle, linked-session inject,
  // pipeline run status) instead of three — see
  // WORKSPACE_SESSION_EVENT_TYPES's own comment for why.
  useEffect(() => {
    let cancelled = false;
    const fetcher = coalesce(() =>
      routerClient.getSession(sessionId).then(
        (s) => {
          // A response for a session this shell no longer shows (sessionId
          // changed, or unmounted) is dropped.
          if (!cancelled) setSession(s);
        },
        (err: unknown) => {
          // Gone (deleted elsewhere, on another device, by the CLI): stop
          // reading it and move on. Anything else is a blip; the next
          // event retries.
          if (!cancelled && isGoneError(err)) (leaveRef.current ?? onCloseRef.current)();
        },
      ),
    );
    sessionFetch.current = fetcher;
    setRunning(false);
    // Set once a run event is heard: it outranks the run seed below.
    let heardRun = false;
    const unsubscribe = subscribeToEvents(
      { sessionId, types: WORKSPACE_SESSION_EVENT_TYPES },
      (envelope) => {
        if ((RUN_EVENT_TYPES as string[]).includes(envelope.type)) {
          heardRun = true;
          setRunning(envelope.type === "pipeline.started");
        } else if ((SESSION_SHELL_REFETCH_EVENT_TYPES as string[]).includes(envelope.type)) {
          fetcher.request();
        }
        // Anything else in WORKSPACE_SESSION_EVENT_TYPES (task.*/stage.*/
        // file.changed/note.created) is there only for usePipelineRun's
        // shared subscription — this shell has nothing to do with it.
      },
    );
    // Both mount reads wait for the bus's ready barrier (router/events.ts
    // eventsReady), subscribed first: the bus never replays, so a read served
    // before it fixes its cursor could miss an event landing in between.
    // The record's read is the fetcher's; the run history seeds the
    // run-in-flight flag (pipeline.started is never replayed either), and
    // any run event heard first outranks it.
    const ready = eventsReady(sessionId);
    void ready.then(() => {
      if (!cancelled) fetcher.now();
    });
    void ready
      .then(() => (cancelled ? [] : routerClient.metricsPipelineRuns(sessionId)))
      .then((runs) => {
        if (!cancelled && !heardRun) setRunning(runs.some((r) => r.outcome === "running"));
      })
      .catch(() => {});
    return () => {
      cancelled = true;
      fetcher.cancel();
      if (sessionFetch.current === fetcher) sessionFetch.current = null;
      unsubscribe();
    };
  }, [routerClient, sessionId]);

  // BounceSession (supervisor.go) returns early with no respawn if
  // terminate fails (e.g. the child is busy past terminateGrace) — a
  // swallowed failure here leaves a dead agent with zero indication. On
  // success, force a stream reattach rather than relying on the cached
  // session.activity value: the record can still read "inactive" the
  // instant after a bounce, and a permanently silent transcript reads
  // identically to "nothing happened".
  // The harness this agent runs changed since it started (an update, a
  // pinned copy, a removal): say so, and offer the restart that picks it up.
  const { drift, provider: driftProvider } = useHarnessDrift(sessionId, routerClient, !remoteHost);
  const driftText = drift && driftProvider ? driftMessage(providerLabel(driftProvider), drift) : undefined;

  function restartAgent() {
    setMenuOpen(false);
    setRestarting(true);
    routerClient
      .bounce(sessionId)
      .then(() => {
        refetchSession();
        requestStreamReattach(sessionId);
      })
      .catch((err: unknown) => {
        setActionError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => setRestarting(false));
  }

  async function confirmDelete() {
    setConfirmingDelete(false);
    if (onDelete) {
      onDelete();
      return;
    }
    try {
      await routerClient.deleteSession(sessionId);
      // Mesh mode: a peer's session.deleted doesn't reach this window's bus.
      refreshSessions();
      // To its neighbour, not the Launchpad: starting a new session is a choice.
      (onLeave ?? onClose)();
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err));
    }
  }

  function selectTab(id: WorkspaceTabId) {
    setActiveTab(id);
    setVisited((prev) => (prev.has(id) ? prev : new Set(prev).add(id)));
  }

  // The Commit dialog's path links route here: surface the Changes tab
  // (mounting it if unvisited) and hand it the file to diff.
  function openFileDiff(path: string) {
    setFocusCommitFile(undefined);
    setFocusChanges(undefined);
    setFocusFilePath(path);
    selectTab("files");
  }

  // The Context Rail's Changes list: a file, or the rail's tier and turn.
  function openChanges(focus: ChangesFocus) {
    setFocusCommitFile(undefined);
    setFocusFilePath(undefined);
    setFocusChanges({ ...focus });
    selectTab("files");
  }

  // The auto-merged Land card's "See the changes": a file as the step-1
  // merge commit left it, against the session's branch before it.
  function openCommitFileDiff(hash: string, path: string) {
    setFocusFilePath(undefined);
    setFocusChanges(undefined);
    setFocusCommitFile({ hash, path });
    selectTab("files");
  }

  // The composer's "/task" toast link: surface the Tasks tab with the new
  // task's detail sheet open.
  function openTask(id: string) {
    setFocusTask({ id });
    selectTab("tasks");
  }

  // The palette's Run pipeline… and the Dashboard's View run: the Tasks tab
  // on that run (or Plan).
  useEffect(() => {
    if (!openRun) return;
    setFocusRun({ ...openRun });
    setActiveTab("tasks");
    setVisited((prev) => (prev.has("tasks") ? prev : new Set(prev).add("tasks")));
  }, [openRun]);

  function commitName() {
    setEditingName(false);
    const trimmed = draftName.trim();
    if (!session || !trimmed || trimmed === session.name) return;
    setSession({ ...session, name: trimmed }); // optimistic
    routerClient
      .renameSession(sessionId, trimmed)
      .then(setSession)
      .catch((err: unknown) => {
        setActionError(err instanceof Error ? err.message : String(err));
        refetchSession(); // revert to server truth on failure
      });
  }

  return (
    <div
      className={[styles.workspace, frame && styles.deviceFramed].filter(Boolean).join(" ")}
      style={frame?.style}
      data-device-frame={frame?.name}
    >
      <LiveUpdatesNote sessionId={sessionId} />
      <div className={styles.bar}>
        {/* Another device's session: its frame's name tab, under the bar. */}
        {frame && (
          <span className={styles.frameTab}>
            {frame.name}
            {!frame.reachable && " · not answering"}
          </span>
        )}
        <span className={styles.name}>
          {editingName && session ? (
            <input
              className={styles.nameInput}
              value={draftName}
              autoFocus
              aria-label="Session name"
              onChange={(e) => setDraftName(e.target.value)}
              onBlur={commitName}
              onKeyDown={(e) => {
                if (e.key === "Enter") commitName();
                if (e.key === "Escape") setEditingName(false);
              }}
            />
          ) : (
            <button
              type="button"
              className={styles.nameButton}
              title="Rename session"
              disabled={!session}
              onClick={() => {
                if (!session) return;
                setDraftName(session.name || "");
                setEditingName(true);
              }}
            >
              {session ? session.name || "Untitled session" : "Loading…"}
            </button>
          )}
        </span>
        <nav className={styles.tabs} role="tablist">
          {WORKSPACE_TABS.map((tab) => (
            <button
              key={tab.id}
              type="button"
              role="tab"
              id={`workspace-tab-${tab.id}`}
              aria-selected={tab.id === activeTab}
              aria-controls={`workspace-panel-${tab.id}`}
              aria-label={tab.label}
              className={styles.tab}
              onClick={() => selectTab(tab.id)}
            >
              {tab.label}
              {tab.id === "tasks" && running ? (
                // While a pipeline run is live the badge is the run: a
                // spinner and how many tasks it is working on right now
                // (its own, not someone's in-progress work it never
                // touches); just the spinner until that count is known.
                <span
                  className={[styles.badge, styles.runBadge].join(" ")}
                  aria-hidden="true"
                  title={
                    runTaskCount === undefined
                      ? "Pipeline running"
                      : `Pipeline running · ${runTaskCount} ${runTaskCount === 1 ? "task" : "tasks"} running`
                  }
                  data-testid="tasks-run-badge"
                >
                  <span className={styles.spin} />
                  {runTaskCount}
                </span>
              ) : (
                tab.id === "tasks" &&
                openTaskCount > 0 && (
                  // The badge counts OPEN work only (running + ready, which
                  // includes needs_review, + blocked); done and discarded
                  // tasks never count. A bare number reads as the total or as
                  // the done count, and matches neither, so the tooltip says
                  // what it is.
                  <span className={styles.badge} aria-hidden="true" title={openTasksTitle(openTaskBreakdown)}>
                    {openTaskCount}
                  </span>
                )
              )}
            </button>
          ))}
        </nav>
        {/* Right after the last tab, Changes: in view whichever tab is open. */}
        <GitUpdatingIndicator routerClient={routerClient} sessionId={sessionId} />
        <span className={styles.spacer} />

        <div className={styles.kebabWrap}>
          <Button
            variant="ghost"
            size="sm"
            aria-label="Workspace actions"
            onClick={() => setMenuOpen((x) => !x)}
          >
            ⋮
          </Button>
          {menuOpen && session && (
            <SessionActionsMenu
              className={styles.menu}
              sessionId={sessionId}
              activity={session.activity}
              shellState={shellMenuState(shellDock.open, liveShells.some((s) => s.sessionId === sessionId))}
              // No shell for a session on another device (mesh mode, D7).
              onToggleShell={
                remoteHost
                  ? undefined
                  : () => {
                      setMenuOpen(false);
                      // Shell lives in the (possibly hidden) Conversation tab — surface
                      // it first, then toggle the dock via the cross-tree signal.
                      selectTab("conversation");
                      requestShellToggle();
                    }
              }
              onRestartAgent={restartAgent}
              restartingAgent={restarting}
              onSleep={() => {
                setMenuOpen(false);
                onSleep(session);
              }}
              onWake={() => {
                setMenuOpen(false);
                onWake(session);
              }}
              onDeleteRequest={() => {
                setMenuOpen(false);
                setConfirmingDelete(true);
              }}
            />
          )}
        </div>
      </div>

      {actionError && (
        <Toast tone="bad" title="Session action failed" description={actionError} onDismiss={() => setActionError(undefined)} />
      )}

      {driftText && (
        <Banner
          active
          tone="info"
          variant="inline"
          className={styles.driftBanner}
          title={driftText.title}
          description={driftText.description}
          action={driftText.canRestart && !restarting ? { label: "Restart agent", onClick: restartAgent } : undefined}
        />
      )}

      {session && (
        <SessionDeleteConfirmDialog
          open={confirmingDelete}
          session={session}
          agentState={agentState}
          openTaskBreakdown={openTaskBreakdown}
          routerClient={routerClient}
          onConfirm={() => void confirmDelete()}
          onCancel={() => setConfirmingDelete(false)}
        />
      )}

      {WORKSPACE_TABS.filter((tab) => visited.has(tab.id)).map((tab) => (
        <div
          key={tab.id}
          role="tabpanel"
          id={`workspace-panel-${tab.id}`}
          aria-labelledby={`workspace-tab-${tab.id}`}
          className={tab.id === activeTab ? styles.paneActive : styles.pane}
        >
          <tab.component
            sessionId={sessionId}
            active={tab.id === activeTab}
            routerClient={routerClient}
            pipelineClient={pipelineClient}
            session={session ?? undefined}
            provisioning={provisioning}
            onProvisioningDone={onProvisioningDone}
            pendingFirstMessage={pendingFirstMessage}
            onPendingFirstMessageHandled={onPendingFirstMessageHandled}
            onOpenFile={openFileDiff}
            focusFilePath={focusFilePath}
            onOpenChanges={openChanges}
            focusChanges={focusChanges}
            onOpenCommitFile={openCommitFileDiff}
            focusCommitFile={focusCommitFile}
            onOpenDelegate={onOpenDelegate}
            onOpenTask={openTask}
            focusTask={focusTask}
            focusRun={focusRun}
          />
        </div>
      ))}
    </div>
  );
}

/** "4 open tasks: 1 running, 3 ready" — the Tasks badge's tooltip. */
export function openTasksTitle(b: OpenTaskBreakdown): string {
  const total = totalOpenTasks(b);
  const parts = [
    b.running > 0 && `${b.running} running`,
    b.ready > 0 && `${b.ready} ready`,
    b.blocked > 0 && `${b.blocked} blocked`,
  ].filter(Boolean);
  return `${total} open ${total === 1 ? "task" : "tasks"}: ${parts.join(", ")}`;
}

/**
 * A remote session whose host's live updates don't reach this window
 * (router/events.ts SessionLive): what's shown is what was last read.
 */
function LiveUpdatesNote({ sessionId }: { sessionId: string }) {
  const live = useSessionLive(sessionId);
  if (live.state === "live" || !live.peer) return null;
  return (
    <div className={styles.liveNote} role="status" data-live-updates={live.state}>
      {live.state === "unavailable"
        ? `Live updates unavailable from ${live.peer}: its mads is older than this one. What's shown is as of when it was opened.`
        : `Live updates paused: ${live.peer} doesn't let this device view. They resume when it does.`}
    </div>
  );
}
