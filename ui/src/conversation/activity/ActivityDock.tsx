import { useEffect, useMemo, useRef, useState } from "react";
import type { SessionEventSource } from "../../router/client";
import type { BackgroundTask, Delegate, PermissionRequest, ToolDiff, ToolStatus, ToolUse } from "../../router/types";
import { ActivityGroup } from "./ActivityGroup";
import { BackgroundElapsed } from "./Background";
import { BackgroundOutputView } from "./BackgroundOutputView";
import type { ActivityEntry, SubStreamItem, TaskModel } from "./conversationItems";
import { DiffView } from "./DiffView";
import { InboundMessage } from "../ChatRenderer/InboundMessage";
import { Markdown } from "../ChatRenderer/markdown";
import { formatMessageTime, parseMessageTime } from "../ChatRenderer/messageTime";
import { KindIcon, McpBadge, Spinner, StatusGlyph } from "./primitives";
import { DelegateCallCard, TaskCounters, TaskStatusGlyph } from "./TaskCard";
import {
  commandInput,
  diffHunks,
  formatDuration,
  kindOf,
  mcpServerOf,
  resultLabel,
  serverDiffHunk,
  statusOf,
} from "./toolDisplay";
import { useToolTitle } from "./linkNames";
import styles from "./ActivityDock.module.css";

/** What the dock is showing: one tool call's full detail, or a subagent's stream. */
export type DockView =
  | { type: "tool"; tool: ToolUse; timestamp?: string }
  | {
      type: "subagent";
      parentToolUseId: string;
      title: string;
      subtype?: string;
      items: SubStreamItem[];
      task?: TaskModel;
      /**
       * Its last report, for a stream that can't hold it: the live rows,
       * which carry no notification. A file or a log read-back has every
       * run's report in place already.
       */
      summary?: string;
    };

export interface ActivityDockProps {
  view: DockView;
  sessionId: string;
  /**
   * Only the tool-diff read and the background output stream are needed —
   * narrow so tests can stub a two-line object. Without streamToolOutput a
   * background call shows its result text, as any other call does.
   */
  client: {
    getToolDiff(sessionId: string, toolUseId: string): Promise<ToolDiff | null>;
    streamToolOutput?(sessionId: string, toolUseId: string): SessionEventSource;
  };
  statuses?: ReadonlyMap<string, ToolStatus>;
  /** Calls still running as background processes, by tool_use id. */
  background?: ReadonlyMap<string, BackgroundTask>;
  /** Permission requests by tool_use id — a subagent call's card renders under its row in the stream view. */
  permissions?: ReadonlyMap<string, PermissionRequest[]>;
  onResolvePermission?: (id: string, decision: "allow" | "deny") => Promise<void>;
  onClose: () => void;
  /** Opens the dock's subagent as a full-pane view (a delegate); absent hides the control. */
  onOpenPage?: () => void;
  /** Opens another subagent (by harness id) as a full-pane view: the sender of a message in this one's stream. */
  onOpenSubagent?: (harnessId: string) => void;
}

/**
 * Bottom dock (T13, mockup surface D): a centered drawer, sized relative
 * to the conversation pane (92% of .tab, its positioning context), with
 * rounded top shoulders sliding up over the stream. Hosts full tool
 * detail — input, output, and the historically-accurate diff from
 * GET /sessions/{id}/tool-diff (404 = keep the input-derived diff) — and
 * subagent streams, rendered with the same grouping components as the main
 * pane. Esc and outside-click close; clicking another row retargets.
 */
export function ActivityDock({
  view,
  sessionId,
  client,
  statuses,
  background,
  permissions,
  onResolvePermission,
  onClose,
  onOpenPage,
  onOpenSubagent,
}: ActivityDockProps) {
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    const onDown = (e: MouseEvent) => {
      const target = e.target as Element | null;
      // Clicks on the dock itself, or on any element that (re)targets the
      // dock (rows, task cards, the substrip), never count as "outside" —
      // nor do permission cards and the approval jump: deciding a subagent's
      // request from its main-stream card shouldn't close the stream it's in.
      const inside =
        "[data-activity-dock],[data-dock-source],[data-permission-id],[data-permission-jump]";
      if (target?.closest?.(inside)) return;
      onClose();
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("mousedown", onDown);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("mousedown", onDown);
    };
  }, [onClose]);

  return (
    <div className={styles.dock} data-activity-dock ref={ref} role="dialog" aria-label="Activity detail">
      {view.type === "tool" ? (
        <ToolDetail
          tool={view.tool}
          timestamp={view.timestamp}
          sessionId={sessionId}
          client={client}
          statuses={statuses}
          background={view.tool.id ? background?.get(view.tool.id) : undefined}
          onClose={onClose}
        />
      ) : (
        <SubagentDetail
          view={view}
          statuses={statuses}
          permissions={permissions}
          onResolvePermission={onResolvePermission}
          onClose={onClose}
          onOpenPage={onOpenPage}
          onOpenSubagent={onOpenSubagent}
        />
      )}
    </div>
  );
}

type DiffState =
  | { state: "idle" | "loading" }
  | { state: "server"; diff: ToolDiff }
  | { state: "fallback" };

function ToolDetail({
  tool,
  timestamp,
  sessionId,
  client,
  statuses,
  background,
  onClose,
}: {
  tool: ToolUse;
  timestamp?: string;
  sessionId: string;
  client: ActivityDockProps["client"];
  statuses?: ReadonlyMap<string, ToolStatus>;
  /** Set while the call runs on as a background process. */
  background?: BackgroundTask;
  onClose: () => void;
}) {
  const kind = kindOf(tool);
  const server = mcpServerOf(tool);
  const status = statusOf(tool, tool.id ? statuses?.get(tool.id) : undefined, false);
  const duration = formatDuration(timestamp, tool.result?.timestamp);
  const inputHunks = useMemo(() => diffHunks(tool), [tool]);
  const cmd = commandInput(tool);

  // Historical diff: only meaningful for mutating (edit/delete-kind) calls
  // with an id. 404 (null) is the expected "no shadow capture" answer —
  // keep the input-derived diff, exactly today's behavior.
  const [diff, setDiff] = useState<DiffState>({ state: "idle" });
  const wantsServerDiff = Boolean(tool.id && inputHunks);
  useEffect(() => {
    if (!wantsServerDiff || !tool.id) {
      setDiff({ state: "idle" });
      return;
    }
    let cancelled = false;
    setDiff({ state: "loading" });
    client
      .getToolDiff(sessionId, tool.id)
      .then((d) => {
        if (!cancelled) setDiff(d ? { state: "server", diff: d } : { state: "fallback" });
      })
      .catch(() => {
        if (!cancelled) setDiff({ state: "fallback" });
      });
    return () => {
      cancelled = true;
    };
  }, [client, sessionId, tool.id, wantsServerDiff]);

  const toolTitle = useToolTitle();
  const result = tool.result;
  return (
    <>
      <div className={styles.head}>
        <KindIcon kind={kind} />
        <span className={styles.title}>{toolTitle(tool)}</span>
        {server && <McpBadge server={server} />}
        <span className={styles.meta}>
          {/* A call still running in the background reads as its row does. */}
          {background ? (
            <>
              <BackgroundElapsed since={background.started_at} />
              <Spinner />
            </>
          ) : (
            <>
              {duration && <span>{duration}</span>}
              {status === "in_progress" ? <Spinner /> : <StatusGlyph status={status} />}
            </>
          )}
        </span>
        <button type="button" className={styles.close} aria-label="Close detail" onClick={onClose}>
          ✕
        </button>
      </div>
      <div className={styles.body}>
        {inputHunks ? (
          <ToolDiffSection tool={tool} inputHunks={inputHunks} diff={diff} />
        ) : cmd ? (
          <>
            <div className={styles.lbl}>{tool.name} · command</div>
            <pre className={styles.pre}>{cmd.command}</pre>
            {cmd.options && (
              <>
                <div className={styles.lbl}>options</div>
                <pre className={styles.pre}>{JSON.stringify(cmd.options, null, 2)}</pre>
              </>
            )}
          </>
        ) : (
          tool.input !== undefined && (
            <>
              <div className={styles.lbl}>{tool.name} · input</div>
              <pre className={styles.pre}>{JSON.stringify(tool.input, null, 2)}</pre>
            </>
          )
        )}
        {result?.background && tool.id && client.streamToolOutput ? (
          <BackgroundOutputView
            key={tool.id}
            sessionId={sessionId}
            toolUseId={tool.id}
            result={result}
            running={background !== undefined}
            open={client.streamToolOutput.bind(client)}
          />
        ) : (
          result && (
            <div className={result.is_error ? styles.error : undefined}>
              <div className={styles.lbl}>{resultLabel(result, status)}</div>
              <pre className={styles.pre}>{result.text ?? ""}</pre>
            </div>
          )
        )}
        {!result && status === "interrupted" && (
          <>
            <div className={styles.lbl}>interrupted</div>
            <pre className={styles.pre}>
              turn interrupted before the result arrived — no output was recorded
            </pre>
          </>
        )}
      </div>
    </>
  );
}

function ToolDiffSection({
  tool,
  inputHunks,
  diff,
}: {
  tool: ToolUse;
  inputHunks: NonNullable<ReturnType<typeof diffHunks>>;
  diff: DiffState;
}) {
  if (diff.state === "server") {
    const d = diff.diff;
    const bothTooLarge = d.original_too_large && d.modified_too_large;
    return (
      <>
        <div className={styles.lbl}>
          {tool.name} · {d.path} · recorded at execution time
        </div>
        {d.original_too_large && (
          <div className={styles.note} data-testid="diff-too-large">
            The file's before-image exceeded the capture limit — the original side is unavailable.
          </div>
        )}
        {d.modified_too_large && (
          <div className={styles.note} data-testid="diff-too-large">
            The file's after-image exceeded the capture limit — the modified side is unavailable.
          </div>
        )}
        {bothTooLarge ? (
          <DiffView hunks={inputHunks} />
        ) : (
          <DiffView hunks={[serverDiffHunk(d)]} />
        )}
      </>
    );
  }
  return (
    <>
      <div className={styles.lbl}>
        {tool.name}
        {tool.path ? ` · ${tool.path}` : ""}
        {diff.state === "loading" ? " · checking recorded diff…" : ""}
      </div>
      <DiffView hunks={inputHunks} />
    </>
  );
}

function SubagentDetail({
  view,
  statuses,
  permissions,
  onResolvePermission,
  onClose,
  onOpenPage,
  onOpenSubagent,
}: {
  view: Extract<DockView, { type: "subagent" }>;
  statuses?: ReadonlyMap<string, ToolStatus>;
  permissions?: ReadonlyMap<string, PermissionRequest[]>;
  onResolvePermission?: (id: string, decision: "allow" | "deny") => Promise<void>;
  onClose: () => void;
  onOpenPage?: () => void;
  onOpenSubagent?: (harnessId: string) => void;
}) {
  const blocked = statuses?.get(view.parentToolUseId) === "blocked";
  const running = !blocked && (view.task?.running ?? false);
  return (
    <>
      <div className={styles.head}>
        <KindIcon kind="agent" />
        <span className={styles.title}>{view.title}</span>
        <span className={styles.meta}>
          {view.subtype && <span>{view.subtype}</span>}
          {view.task && (
            <span>
              <TaskCounters model={view.task} />
            </span>
          )}
          {blocked || view.task?.state ? (
            <TaskStatusGlyph model={view.task} blocked={blocked} />
          ) : running ? (
            <Spinner />
          ) : view.task?.completed ? (
            <StatusGlyph status="completed" />
          ) : view.task ? (
            <StatusGlyph status="interrupted" />
          ) : null}
        </span>
        {onOpenPage && (
          <button type="button" className={styles.openPage} onClick={onOpenPage} title="Open this subagent as a page">
            Open as page ↗
          </button>
        )}
        <button type="button" className={styles.close} aria-label="Close detail" onClick={onClose}>
          ✕
        </button>
      </div>
      <div className={styles.body} data-testid="subagent-stream">
        <SubagentStream
          items={view.items}
          running={running}
          summary={view.summary}
          statuses={statuses}
          permissions={permissions}
          onResolvePermission={onResolvePermission}
          onOpenSubagent={onOpenSubagent}
        />
      </div>
    </>
  );
}

/**
 * A subagent's own stream — text paragraphs between groups of tool/thinking
 * rows, folded with the same components as the main conversation. Shared by
 * the dock and the full-pane delegate view, so a delegate reads the same in
 * both. The newest group is live while the subagent runs.
 */
export function SubagentStream({
  items,
  running,
  summary,
  statuses,
  permissions,
  onResolvePermission,
  selectedToolId,
  onOpenTool,
  delegatesByToolUse,
  onOpenDelegate,
  onOpenSubagent,
}: {
  items: SubStreamItem[];
  running: boolean;
  /**
   * Its last report, after the stream — only for a stream that doesn't
   * hold its reports itself. Hidden while it runs: a revived subagent's
   * report is the run before, and pinned under the new run's work it read
   * as though nothing had happened since.
   */
  summary?: string;
  statuses?: ReadonlyMap<string, ToolStatus>;
  permissions?: ReadonlyMap<string, PermissionRequest[]>;
  onResolvePermission?: (id: string, decision: "allow" | "deny") => Promise<void>;
  /** The row whose detail is open, so its peek stays away (as in the main stream). */
  selectedToolId?: string;
  /** Opens one call's full detail; absent leaves the rows to their peek. */
  onOpenTool?: (tool: ToolUse) => void;
  /**
   * The session's delegates by their spawning call (Delegate.tool_use_id).
   * An Agent (or legacy Task) call found here is a subagent this one
   * spawned, and renders as a DelegateCallCard between the groups rather
   * than as a row inside one; an unmatched call stays a plain row.
   */
  delegatesByToolUse?: ReadonlyMap<string, Delegate>;
  /** Opens a spawned subagent's card in the main pane. */
  onOpenDelegate?: (d: Delegate) => void;
  /** Opens a message's subagent sender (by harness id) in the main pane. */
  onOpenSubagent?: (harnessId: string) => void;
}) {
  // Same grouping components as the main stream: fold contiguous
  // tool/thinking items into groups between text paragraphs. While the
  // subagent runs, a call with no result yet is in flight, not cut off: its
  // entry is marked live so it spins rather than showing ⊘ (subagent items
  // never carry the main stream's live flag of their own).
  const blocks = useMemo(() => {
    const out: (
      | { type: "text"; text: string; timestamp?: string }
      | { type: "message"; text: string; timestamp?: string }
      | Extract<SubStreamItem, { type: "inbound" }>
      | { type: "group"; entries: ActivityEntry[]; inFlight: boolean }
      | { type: "delegate"; delegate: Delegate }
    )[] = [];
    for (const item of items) {
      if (item.type === "text" || item.type === "message" || item.type === "inbound") {
        out.push(item);
        continue;
      }
      const spawned =
        item.type === "tool" && item.tool.id && kindOf(item.tool) === "agent"
          ? delegatesByToolUse?.get(item.tool.id)
          : undefined;
      if (spawned) {
        out.push({ type: "delegate", delegate: spawned });
        continue;
      }
      const inFlight = running && item.type === "tool" && !item.tool.result;
      const entry = inFlight ? { ...item, live: true } : item;
      const last = out[out.length - 1];
      if (last && last.type === "group") {
        last.entries.push(entry);
        last.inFlight ||= inFlight;
      } else out.push({ type: "group", entries: [entry], inFlight });
    }
    return out;
  }, [items, running, delegatesByToolUse]);

  return (
    <>
      {items.length === 0 && <div className={styles.subText}>No subagent activity recorded yet.</div>}
      {blocks.map((b, i) =>
        b.type === "message" ? (
          <div key={i} className={styles.subMessage} data-testid="subagent-message">
            <div className={styles.subMessageLabel}>
              {i === 0 ? "Prompt" : "From the parent"}
              <SubStamp timestamp={b.timestamp} />
            </div>
            {b.text}
          </div>
        ) : b.type === "inbound" ? (
          <div key={i} className={styles.subGroup}>
            <InboundMessage
              text={b.text}
              inbound={b.inbound}
              timestamp={b.timestamp}
              onOpenDelegate={onOpenSubagent}
            />
          </div>
        ) : b.type === "delegate" ? (
          <div key={i} className={styles.subGroup}>
            <DelegateCallCard delegate={b.delegate} onOpen={onOpenDelegate} />
          </div>
        ) : b.type === "text" ? (
          <div key={i} className={styles.subText}>
            <Markdown className={styles.subProse} text={b.text} breaks />
            <SubStamp timestamp={b.timestamp} />
          </div>
        ) : (
          <div key={i} className={styles.subGroup}>
            <ActivityGroup
              entries={b.entries}
              defaultOpen
              live={running && (b.inFlight || i === blocks.length - 1)}
              statuses={statuses}
              permissions={permissions}
              onResolvePermission={onResolvePermission}
              selectedToolId={selectedToolId}
              onOpenTool={onOpenTool}
            />
          </div>
        ),
      )}
      {summary && !running && (
        <div className={styles.subText}>
          <Markdown className={styles.subProse} text={summary} breaks />
        </div>
      )}
    </>
  );
}

/** When a stream block was written, revealed on hover — the main stream's per-message stamp (ChatRenderer). */
function SubStamp({ timestamp }: { timestamp?: string }) {
  const at = parseMessageTime(timestamp);
  if (!at) return null;
  return (
    <time className={styles.subStamp} dateTime={at.toISOString()} title={at.toLocaleString()}>
      {formatMessageTime(at)}
    </time>
  );
}
