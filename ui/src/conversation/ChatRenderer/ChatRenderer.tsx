import { memo, useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Chip } from "../../components/Chip/Chip";
import { FOLD_MS, Fold, useArrivals } from "../../components/Motion";
import { FLAGS } from "../../featureFlags";
import type {
  Attribution,
  AttributionKind,
  BackgroundTask,
  Link,
  PermissionRequest,
  ToolStatus,
  ToolUse,
  TranscriptMessage,
} from "../../router/types";
import { ActivityGroup } from "../activity/ActivityGroup";
import type { LinkNameResolver } from "../activity/toolDisplay";
import type { PermissionReveal } from "../ApprovalJump/permissionReveal";
import {
  anchorPermissions,
  buildItems,
  interleaveCards,
  reuseAnchored,
  reuseItems,
  rowsToEntries,
  sameList,
  type ConversationItem,
  type TaskModel,
} from "../activity/conversationItems";
import type { KeyedRow } from "../keyed/conversation";
import type { RunwayAnchorAttrs } from "../runway";
import { joinRows } from "../keyed/joinRule";
import { PlanWidget } from "../activity/PlanWidget";
import { NO_MATCHES, sameGroupMatches, useTranscriptMatches, type Searchable } from "../Find/useTranscriptMatches";
import type { GroupMatches } from "../Find/findText";
import { useFind, type FindRequest, type FindStatus } from "../Find/useFind";
import { WorktreeCard, type WorktreeCardActions } from "../Worktree/WorktreeCard";
import type { WorktreeCardModel } from "../Worktree/worktreeCards";
import { TaskCard } from "../activity/TaskCard";
import { Markdown } from "./markdown";
import { CompactionMarker } from "./CompactionMarker";
import { collapseFailedSends, type Delivery } from "./failedSends";
import { formatMessageTime, messageStamp, stampsKey } from "./messageTime";
import { InboundMessage } from "./InboundMessage";
import { MessageAttachments } from "./MessageAttachments";
import { PermissionCard } from "./PermissionCard";
import { SendDelivery } from "./SendDelivery";
import { splitAttachments } from "../attachmentRefs";
import { displayText, sourceNames, summaryLine, updatesNoun } from "../HeldUpdates/heldText";
import styles from "./ChatRenderer.module.css";

export interface ChatRendererProps {
  /**
   * The keyed conversation's main list (useKeyedConversation), in order and
   * as revealed (useReveal): stored and live rows alike, a tool's result on
   * its call's row, subagent rows left out.
   */
  rows: KeyedRow[];
  /** Linked sessions (flag-gated): links touching the viewed session — only for a digest card's cadence line, matched by sender name (an attribution parsed from the message wrapper carries no link id). */
  links?: Link[];
  viewedSessionId?: string;
  /** Names a link's other session (useLinkNames), to match a digest's sender to its link. Absent → no cadence line. */
  linkName?: LinkNameResolver;
  /**
   * Where the Router serves the viewed session's attachments — lets a user
   * message's attached files show as thumbnails. Absent → names only.
   */
  attachmentUrl?: (attachmentId: string, variant?: "thumbnail") => string;
  /**
   * A turn is in flight, or its reply is still revealing — the current
   * turn's activity group renders open and grows in place, collapsing once
   * this goes false.
   */
  turnActive?: boolean;
  /** Live text is paced (lands a code block whole): a code block arriving in it folds in. */
  foldNewCode?: boolean;
  /** Out-of-band status changes (session.tool_status_changed + replay), by tool_use id. */
  toolStatuses?: ReadonlyMap<string, ToolStatus>;
  /** Calls still running as background processes, by tool_use id (the live "background" frame). */
  background?: ReadonlyMap<string, BackgroundTask>;
  /** Task subagent lifecycles keyed by the spawning tool_use id — drives Task cards. */
  tasks?: ReadonlyMap<string, TaskModel>;
  /** Tool whose detail is open in the dock — highlights its row and suppresses its peek. */
  selectedToolId?: string;
  /** Row click → open/retarget the bottom dock on this tool. */
  onOpenTool?: (tool: ToolUse) => void;
  /** Task card click → open the subagent's stream in the dock (keyed by spawning tool_use id). */
  onOpenTask?: (toolUseId: string, tool: ToolUse) => void;
  /** A subagent's message card click → open that subagent (by harness id) as a full-pane page. */
  onOpenDelegate?: (harnessId: string) => void;
  /** Commit/Land result cards (event-log built), interleaved by time. */
  worktreeCards?: WorktreeCardModel[];
  worktreeActions?: WorktreeCardActions;
  /**
   * Permission cards: each renders under its call's row (or its subagent's
   * task card); the rest trail the stream (see anchorPermissions).
   */
  permissionRequests?: PermissionRequest[];
  onResolvePermission?: (id: string, decision: "allow" | "deny") => Promise<void>;
  /** The approval jump's latest reveal — a collapsed group holding that card opens. */
  permissionReveal?: PermissionReveal | null;
  /**
   * Resend a message that failed. Offered only on the latest user message,
   * and only between turns; the resend collapses into it (see
   * collapseFailedSends).
   */
  onRetry?: (text: string) => void;
  /** Why the latest send failed (its HTTP error, or the stream's error frame), for a send the stream reported unsaved. */
  sendFailure?: string;
  /**
   * Set while the session's login is signed out (useSessionAuth): the latest
   * send, when the harness refused it for auth, then reads "Signed out of
   * {provider}" with Sign in (see SendDelivery). Earlier auth failures read
   * "Not delivered" like any other: one way back in, where Retry is.
   */
  signIn?: { provider: string; onSignIn: () => void };
  /** Find in conversation (useFind): absent or an empty query is off. */
  find?: FindRequest;
  onFindStatus?: (status: FindStatus) => void;
  /**
   * What trails the stream after the last row and its fallback approvals —
   * the held updates list (HeldUpdates). Inside the stream's root so find
   * searches it.
   */
  tail?: ReactNode;
}

const noResolve = async () => {};

const CADENCE_LABEL: Record<Link["cadence"], string> = {
  per_turn: "cadence: digest after each burst of activity",
  on_signal: "cadence: wakes only when the session needs attention",
  manual_only: "cadence: manual — no automatic digests",
};

/** A digest push the monitor answered with exactly NOOP (the framing every
 * monitor-facing push carries) collapses to a quiet-check chip; consecutive
 * quiet checks aggregate into one, keeping the digests it absorbed so the
 * chip can expand to show them. */
type QuietItem = { key: string; type: "quiet"; digests: QuietDigest[] };
type QuietDigest = {
  key: string;
  source: string;
  kind: "digest" | "signal";
  time?: Date;
  text: string;
  cadence?: Link["cadence"];
};

type MessageItem = Extract<ReturnType<typeof buildItems>[number], { type: "message" }>;
/** Attached updates with no send of the user's after them (a page cut between
 * them, say): drawn as the strip alone, on the user's side. */
type AttachedItem = { key: string; type: "attached"; run: MessageItem[] };

/** A held update that rode along with the user's send (docs/HELD-UPDATES-DESIGN.md). */
function isAttached(message: TranscriptMessage): boolean {
  return message.role === "user" && Boolean(message.attribution?.attached);
}

/** The user's own message — not a linked session's, mads's, or an attached update. */
function isOwnSend(message: TranscriptMessage): boolean {
  return message.role === "user" && !message.attribution;
}

/**
 * "▸ ⌗ 3 updates attached · Pipeline Design Study" above the user's text:
 * the held updates that went to the agent in the same turn as it. Collapsed
 * by default; open, one line per update (in the order the agent got them),
 * and a line opens to the update's full text. The strip is skipped by the
 * bubble's own find; each line is searched by itself once shown.
 */
function AttachedUpdates({ run }: { run: MessageItem[] }) {
  const [open, setOpen] = useState(false);
  const names = sourceNames(run.map((r) => r.message.attribution!));
  return (
    <div className={styles.attached} data-find-skip="" data-attached-updates="">
      <button type="button" className={styles.attachedHead} aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        <b>
          {open ? "▾" : "▸"} ⌗ {updatesNoun(run.length)} attached
        </b>{" "}
        · {names.join(", ")}
      </button>
      {open &&
        run.map((r) => (
          <AttachedLine
            key={r.key}
            findKey={r.key}
            source={names.length > 1 ? r.message.attribution!.source_name : undefined}
            text={r.message.text ?? ""}
          />
        ))}
    </div>
  );
}

function AttachedLine({ findKey, source, text }: { findKey: string; source?: string; text: string }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={styles.attachedLine}>
      <button type="button" className={styles.attachedToggle} aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        <span aria-hidden="true">{open ? "▾" : "▸"}</span>
        <span className={styles.attachedSummary} data-find={open ? undefined : findKey}>
          {source && <b>{source} · </b>}
          {summaryLine(text)}
        </span>
      </button>
      {open && (
        <div data-find={findKey}>
          <Markdown className={styles.attachedProse} text={displayText(text)} breaks />
        </div>
      )}
    </div>
  );
}

/** A finished activity group of only thinking rows — what a thinking model
 * (claude-code thinks by default) leaves between a digest and its NOOP. A
 * group with any tool call means the monitor did real work, so it is not
 * skippable. */
function isThinkingOnly(item: ReturnType<typeof buildItems>[number] | undefined): boolean {
  return (
    item?.type === "activity" &&
    !item.live &&
    item.entries.length > 0 &&
    item.entries.every((e) => e.type === "thinking")
  );
}

function DigestCard({ findKey, source, kind = "digest", time, text, cadence, anchor }: {
  findKey?: string;
  source: string;
  kind?: QuietDigest["kind"];
  time?: Date;
  text: string;
  cadence?: Link["cadence"];
  anchor?: RunwayAnchorAttrs;
}) {
  return (
    <div className={styles.digest} data-find={findKey} {...anchor}>
      <div className={styles.digestHeader}>
        ⌗ {kind} · <b>{source}</b>
        {time && ` · ${formatMessageTime(time)}`}
      </div>
      <Markdown className={styles.prose} text={text} breaks />
      {cadence && <div className={styles.digestCadence}>{CADENCE_LABEL[cadence]}</div>}
    </div>
  );
}

/** The sessions behind a pill's updates, in order of first appearance, with
 * how many updates each sent. */
function quietSessions(digests: QuietDigest[]): { name: string; count: number }[] {
  const counts = new Map<string, number>();
  for (const d of digests) counts.set(d.source, (counts.get(d.source) ?? 0) + 1);
  return [...counts].map(([name, count]) => ({ name, count }));
}

/** What the pill says it is: "4 earlier updates from Pipeline Design Study ·
 * no action needed" — the session names for one or two sources, a count past
 * that. "Earlier" because these were delivered and answered already; it keeps
 * the pill from reading like the rail's "N updates waiting", which are held
 * for a sleeping session and not delivered yet (docs/HELD-UPDATES-DESIGN.md). */
export function quietLabel(digests: QuietDigest[]): string {
  const names = quietSessions(digests).map((s) => s.name || "a linked session");
  const n = digests.length;
  const from =
    names.length === 1 ? names[0] : names.length === 2 ? `${names[0]} and ${names[1]}` : `${names.length} sessions`;
  return `${n} earlier ${n === 1 ? "update" : "updates"} from ${from} · no action needed`;
}

/** The pill for digests and signals the agent answered NOOP; clicking it
 * reveals them, grouped by session. `ease` is the height (px) of what just
 * folded into it, shrunk to nothing so the conversation below glides up
 * instead of jumping. */
const QuietChecks = memo(function QuietChecks({
  item,
  ease,
}: {
  item: QuietItem;
  ease?: number;
  /** stampsKey(): a new day or time zone re-renders the digests' stamps. */
  stamps: string;
}) {
  const [open, setOpen] = useState(false);
  const sessions = quietSessions(item.digests);
  // Oldest first within a session: the transcript order, grouped.
  const grouped = sessions.flatMap((s) => item.digests.filter((d) => d.source === s.name));
  return (
    <div
      className={styles.quietGroup}
      data-ease={ease ? true : undefined}
      style={ease ? ({ "--ease-from": `${ease}px` } as CSSProperties) : undefined}
    >
      <div className={styles.quiet}>
        <Chip tone="neutral" pressed={open} onClick={() => setOpen((o) => !o)}>
          {open ? "▾" : "▸"} {quietLabel(item.digests)}
        </Chip>
      </div>
      {open && (
        <>
          <div className={styles.quietSessions}>
            {sessions.map((s) => `${s.name} ×${s.count}`).join(" · ")}
          </div>
          {grouped.map((d) => (
            <DigestCard key={d.key} source={d.source} kind={d.kind} time={d.time} text={d.text} cadence={d.cadence} />
          ))}
        </>
      )}
    </div>
  );
});

/** A short title for a notice, so its collapsed row says what it is. The
 * grant notice (router: orchestrateGrantNotice) is the one worth naming. */
export function noticeTitle(a: Attribution, text: string): string {
  if (/^The user has linked you to the session\b[^]*\bas its leader\b/.test(text)) {
    return "Leader tools provided to this session";
  }
  return `Notice from ${a.source_name || "mads"}`;
}

/** A notice from mads: collapsed to a self-explanatory line, expandable to
 * the message; "acknowledged" when the agent answered it NOOP. */
function NoticeRow({ findKey, attribution, text, acknowledged }: {
  findKey: string;
  attribution: Attribution;
  text: string;
  acknowledged: boolean;
}) {
  const [open, setOpen] = useState(false);
  return (
    <div className={styles.injected} data-find={findKey}>
      <span className={styles.noticeHead}>
        <Chip tone="info" pressed={open} onClick={() => setOpen((o) => !o)}>
          {open ? "▾" : "▸"} [System] {noticeTitle(attribution, text)}
          {!open && " · expand to show message"}
        </Chip>
        {acknowledged && (
          <span className={styles.noticeAck} title="The agent answered NOOP">
            acknowledged
          </span>
        )}
      </span>
      <Fold open={open}>
        <Markdown className={styles.prose} text={text} breaks />
      </Fold>
    </div>
  );
}

/** What an attributed message is, from the kind its wrapper names
 * (docs/LINKED-SESSIONS-DESIGN.md, "Message wrapper"). Absent reads as a
 * message, the delivery default. */
function kindOf(a: Attribution): AttributionKind {
  return a.kind ?? "message";
}

/** Would this message render as a digest card? A digest or signal only
 * ever reaches the watching side, so the viewer is the recipient by
 * construction — no link lookup decides it. */
function isDigestCard(message: TranscriptMessage): boolean {
  if (!message.attribution || !FLAGS.linkedSessions) return false;
  const kind = kindOf(message.attribution);
  return kind === "digest" || kind === "signal";
}

/** A notice from mads itself (a grant notice, a pipeline's folder notice):
 * never the user's voice, and not gated on linking. */
function isNotice(message: TranscriptMessage): boolean {
  return Boolean(message.attribution && kindOf(message.attribution) === "notice");
}

/** The link a digest card came over, for its cadence line: the viewed
 * session's watching link whose other side is named `from`, or its implicit
 * hand-raiser for "your pipeline run". Undefined when it can't be told. */
function digestLink(
  a: Attribution,
  links: Link[],
  viewedSessionId: string | undefined,
  linkName: LinkNameResolver | undefined,
): Link | undefined {
  const watching = links.filter((l) => l.granting_session_id === viewedSessionId);
  if (a.relation === "your pipeline run") return watching.find((l) => l.implicit);
  if (!linkName) return undefined;
  const named = watching.filter((l) => !l.implicit && linkName(l.id) === a.source_name);
  return named.length === 1 ? named[0] : undefined;
}

/** A finished agent reply of exactly NOOP at items[j], past any
 * thinking-only activity from items[from]: the index of the reply, or -1. */
function noopReplyAt(items: ReturnType<typeof buildItems>, from: number): number {
  let j = from;
  while (isThinkingOnly(items[j])) j++;
  const reply = items[j];
  return reply?.type === "message" &&
    !reply.live &&
    reply.message.role === "agent" &&
    (reply.message.text ?? "").trim() === "NOOP"
    ? j
    : -1;
}

/** What the last render derived, reused where it's unchanged so memoized items skip (RenderCache). */
interface RenderCache {
  items: ReadonlyMap<string, ConversationItem>;
  anchored: ReadonlyMap<string, PermissionRequest[]>;
  delivery: ReadonlyMap<string, Delivery>;
  /** Quiet and attached items, and the runs attached to a send, by key. */
  folded: ReadonlyMap<string, QuietItem | AttachedItem | MessageItem[]>;
  groupMatches: ReadonlyMap<string, GroupMatches>;
}

const EMPTY_CACHE: RenderCache = {
  items: new Map(),
  anchored: new Map(),
  delivery: new Map(),
  folded: new Map(),
  groupMatches: new Map(),
};

function sameDelivery(a: Delivery, b: Delivery): boolean {
  return (
    a.error === b.error &&
    a.errorKind === b.errorKind &&
    a.attempts.length === b.attempts.length &&
    a.attempts.every(
      (x, i) => x.error === b.attempts[i].error && x.timestamp === b.attempts[i].timestamp && x.errorKind === b.attempts[i].errorKind,
    )
  );
}

function sameDigests(a: QuietDigest[], b: QuietDigest[]): boolean {
  return (
    a.length === b.length &&
    a.every((x, i) => {
      const y = b[i];
      return (
        x.key === y.key &&
        x.source === y.source &&
        x.kind === y.kind &&
        x.time?.getTime() === y.time?.getTime() &&
        x.text === y.text &&
        x.cadence === y.cadence
      );
    })
  );
}

/** A quiet or attached item, or a send's attached run, as last render's when nothing in it changed. */
function reuseFolded<T extends QuietItem | AttachedItem | MessageItem[]>(
  prev: RenderCache["folded"],
  next: Map<string, QuietItem | AttachedItem | MessageItem[]>,
  key: string,
  value: T,
): T {
  const old = prev.get(key);
  let kept: T = value;
  if (old) {
    if (Array.isArray(value)) {
      if (Array.isArray(old) && sameList(old, value)) kept = old as T;
    } else if (!Array.isArray(old) && old.type === value.type) {
      if (value.type === "quiet" && sameDigests((old as QuietItem).digests, value.digests)) kept = old as T;
      if (value.type === "attached" && sameList((old as AttachedItem).run, value.run)) kept = old as T;
    }
  }
  next.set(key, kept);
  return kept;
}

/**
 * Maps a transcript to prose + always-grouped activity (T12): consecutive
 * tool/thinking events render as one collapsible group of rows, TodoWrite
 * becomes the in-place-updating plan widget (T14), and Agent spawns become
 * Task subagent cards (T15). Live and stored rows render through the same
 * components, keyed by row key — the only live-only difference is entrance
 * motion and the open-group treatment (`turnActive`).
 *
 * Each item renders through a memoized component, handed only what it
 * uses, and everything derived here is reused from the last render while
 * its rows are the same objects (RenderCache) — so a streamed delta
 * re-renders the item it changed, not the whole conversation
 * (docs/CHAT-STREAM-PER-BATCH-COST.md).
 */
export function ChatRenderer({
  rows,
  links = [],
  viewedSessionId,
  linkName,
  attachmentUrl,
  turnActive = false,
  foldNewCode = false,
  toolStatuses,
  background,
  tasks,
  selectedToolId,
  onOpenTool,
  onOpenTask,
  onOpenDelegate,
  worktreeCards = [],
  worktreeActions,
  permissionRequests = [],
  onResolvePermission = noResolve,
  permissionReveal,
  onRetry,
  sendFailure,
  signIn,
  find,
  onFindStatus,
  tail,
}: ChatRendererProps) {
  // Written during render: everything in it is reused only when equal to
  // what this render derives, so a render React throws away leaves nothing
  // wrong behind.
  const cache = useRef<RenderCache>(EMPTY_CACHE);
  const prev = cache.current;
  const linksById = new Map(links.map((l) => [l.id, l]));
  // Adjacent text joins into one bubble (§6), then failed sends fold.
  const collapsed = collapseFailedSends(joinRows(rows), sendFailure);
  const shown = collapsed.rows;
  const delivery = new Map<string, Delivery>();
  for (const [key, d] of collapsed.delivery) {
    const old = prev.delivery.get(key);
    delivery.set(key, old && sameDelivery(old, d) ? old : d);
  }
  const latestSend = [...shown].reverse().find((m) => m.role === "user" && !m.attribution);
  // The reading runway's anchors (useRunway): a person's message, the user's
  // own or a linked session's — never mads' own notices.
  const runwayAnchors = new Map(
    shown
      .filter((m) => (m.role === "user" && !isNotice(m)) || m.role === "inbound")
      .map((m) => [m.key, Boolean(m.paced)]),
  );

  const cardsById = new Map(worktreeCards.map((c) => [c.id, c]));
  const reused = reuseItems(prev.items, buildItems(interleaveCards(rowsToEntries(shown), worktreeCards)));
  const items = reused.items;
  const anchoredNow = anchorPermissions(items, permissionRequests);
  const permissions = { ...anchoredNow, anchored: reuseAnchored(prev.anchored, anchoredNow.anchored) };
  // A fallback (unanchored) approval that lands after mount folds in and rings once.
  const arrivedPermission = useArrivals(permissions.unanchored.map((r) => r.id));

  // Collapse digest→NOOP pairs into quiet-check chips before rendering. A
  // completed (non-live) agent reply of exactly NOOP after a digest card —
  // directly, or past thinking-only activity — is the monitor saying
  // "nothing to do"; showing both in full would pay the transcript cost the
  // noop protocol exists to avoid.
  //
  // A notice is not a quiet check (it isn't a digest, and folding it in hid
  // the grant notice): a NOOP answering one is folded into the notice row
  // itself as "acknowledged" instead.
  //
  // Held updates attached to a send come first, so no pill can fold them:
  // the run of attached rows and the user's own row after it render as one
  // bubble (attachedTo, by the user row's key) — one send, one turn, as
  // linkwrap.SameSend counts it. The rows keep their own keys.
  const folded = new Map<string, QuietItem | AttachedItem | MessageItem[]>();
  const rendered: (ConversationItem | QuietItem | AttachedItem)[] = [];
  const acknowledged = new Set<string>();
  const attachedTo = new Map<string, MessageItem[]>();
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.type === "message" && isAttached(item.message)) {
      let end = i;
      while (end < items.length) {
        const next = items[end];
        if (next.type !== "message" || !isAttached(next.message)) break;
        end++;
      }
      const run = items.slice(i, end) as MessageItem[];
      const own = items[end];
      if (own?.type === "message" && isOwnSend(own.message)) {
        attachedTo.set(own.key, reuseFolded(prev.folded, folded, `send:${own.key}`, run));
        rendered.push(own);
        i = end;
      } else {
        rendered.push({ key: item.key, type: "attached", run });
        i = end - 1;
      }
      continue;
    }
    const j = item.type === "message" ? noopReplyAt(items, i + 1) : -1;
    if (item.type === "message" && j >= 0 && isNotice(item.message)) {
      acknowledged.add(item.key);
      rendered.push(item);
      i = j;
      continue;
    }
    // A coalesced run (several digests delivered as one turn) is answered
    // by one NOOP: the whole run folds into the chip.
    let end = i + 1;
    while (end < items.length) {
      const next = items[end];
      if (next.type !== "message" || next.message.role !== "user" || !isDigestCard(next.message)) break;
      if (isAttached(next.message)) break;
      end++;
    }
    const runReply = item.type === "message" && isDigestCard(item.message) ? noopReplyAt(items, end) : -1;
    if (runReply >= 0) {
      for (let k = i; k < end; k++) {
        const m = (items[k] as MessageItem).message;
        const digest: QuietDigest = {
          key: items[k].key,
          source: m.attribution!.source_name,
          kind: kindOf(m.attribution!) === "signal" ? "signal" : "digest",
          time: messageStamp(m.timestamp)?.date,
          text: m.text ?? "",
          cadence: digestLink(m.attribution!, links, viewedSessionId, linkName)?.cadence,
        };
        const last = rendered[rendered.length - 1];
        if (last?.type === "quiet") {
          last.digests.push(digest);
        } else {
          rendered.push({ key: items[k].key, type: "quiet", digests: [digest] });
        }
      }
      i = runReply; // the thinking rows and the NOOP reply are consumed by the chip
      continue;
    }
    rendered.push(item);
  }
  // Built whole above (a pill gathers its digests as it goes); reused here.
  for (let i = 0; i < rendered.length; i++) {
    const r = rendered[i];
    if (r.type === "quiet" || r.type === "attached") rendered[i] = reuseFolded(prev.folded, folded, r.key, r);
  }

  // Folding a digest and its NOOP into a pill drops the stream's height in
  // one frame. Measure the drop and hand it to the pill as a margin that
  // shrinks away (QuietChecks), so what's below glides up; the scroller's
  // stick-to-bottom follows the shrinking height and the browser's scroll
  // anchoring keeps a reader scrolled up in place.
  const rootRef = useRef<HTMLDivElement>(null);
  const quietTotal = rendered.reduce((n, r) => n + (r.type === "quiet" ? r.digests.length : 0), 0);
  const lastQuiet = [...rendered].reverse().find((r) => r.type === "quiet");
  const lastQuietKey = lastQuiet?.key;
  // The stream's height as last laid out, kept by a ResizeObserver so an
  // ordinary commit (a streamed delta) never forces layout to read it. Only
  // a commit that adds quiet checks reads the new height, and compares it
  // with the last one the browser laid out — the height just before the fold.
  const height = useRef<number | null>(null);
  const quietSeen = useRef<number | null>(null);
  useLayoutEffect(() => {
    const el = rootRef.current;
    if (!el) return;
    height.current = el.offsetHeight; // once, at mount
    if (typeof ResizeObserver === "undefined") return;
    // The border box, as offsetHeight measures it (rounded the same way);
    // read from the entry, so the callback never forces layout itself.
    const observer = new ResizeObserver((entries) => {
      const box = entries[entries.length - 1]?.borderBoxSize?.[0];
      height.current = box ? Math.round(box.blockSize) : el.offsetHeight;
    });
    observer.observe(el, { box: "border-box" });
    return () => observer.disconnect();
  }, []);
  const [easing, setEasing] = useState<{ key: string; px: number } | null>(null);
  // Sets state only when a pill grew and the stream shrank, so it settles.
  useLayoutEffect(() => {
    const prevQuiet = quietSeen.current;
    quietSeen.current = quietTotal;
    if (prevQuiet === null || quietTotal <= prevQuiet || !lastQuietKey) return;
    const el = rootRef.current;
    if (!el) return;
    const before = height.current;
    const after = el.offsetHeight;
    height.current = after;
    if (before !== null && after < before) setEasing({ key: lastQuietKey, px: before - after });
  }, [quietTotal, lastQuietKey]);
  useEffect(() => {
    if (!easing) return;
    const t = window.setTimeout(() => setEasing(null), FOLD_MS);
    return () => window.clearTimeout(t);
  }, [easing]);

  // Find: activity rows and compaction summaries don't render their text, so
  // their matches come from the transcript (matched between frames, not
  // here); everything else is searched as rendered (useFind).
  const searchable: Searchable[] = [];
  if (find?.query) {
    for (const item of rendered) {
      if (item.type === "activity") searchable.push({ key: item.key, entries: item.entries });
      else if (item.type === "message" && item.message.role === "compact" && item.message.text) {
        searchable.push({ key: item.key, summary: item.message.text });
      }
    }
  }
  const matched = useTranscriptMatches(searchable, find);
  // Closed or emptied, the chips go at once; a new search keeps the last
  // one's until its own are in, as the bar keeps its count.
  const transcript = find?.query ? matched : NO_MATCHES;
  const summaryMatches = transcript.summaries;
  const findTarget = useFind(rootRef, find, transcript, onFindStatus);
  // A new search's matches for a group are new objects even where they're
  // the last search's again: keep the group's while they're the same.
  const groupMatches = new Map<string, GroupMatches>();
  for (const [key, g] of transcript.groups) {
    const old = prev.groupMatches.get(key);
    groupMatches.set(key, old && sameGroupMatches(old, g) ? old : g);
  }
  const stamps = stampsKey();

  cache.current = { items: reused.byKey, anchored: permissions.anchored, delivery, folded, groupMatches };

  return (
    <div className={styles.stream} ref={rootRef} data-chat-rows>
      {rendered.map((item) => {
        if (item.type === "attached") return <AttachedRow key={item.key} run={item.run} />;
        if (item.type === "quiet") {
          return (
            <QuietChecks
              key={item.key}
              item={item}
              ease={easing?.key === item.key ? easing.px : undefined}
              stamps={stamps}
            />
          );
        }
        if (item.type === "activity") {
          return (
            <ActivityGroup
              key={item.key}
              entries={item.entries}
              findKey={item.key}
              findMatches={groupMatches.get(item.key)}
              findCurrent={findTarget?.kind === "entry" && findTarget.itemKey === item.key ? findTarget : undefined}
              live={Boolean(item.live && turnActive)}
              statuses={toolStatuses}
              background={background}
              selectedToolId={selectedToolId}
              onOpenTool={onOpenTool}
              permissions={permissions.anchored}
              onResolvePermission={onResolvePermission}
              reveal={permissionReveal}
            />
          );
        }
        if (item.type === "plan") {
          return <PlanRow key={item.key} todos={item.todos} findKey={item.key} />;
        }
        if (item.type === "card") {
          const card = cardsById.get(item.id);
          return card ? (
            <CardRow key={item.key} findKey={item.key} card={card} actions={worktreeActions} stamps={stamps} />
          ) : null;
        }
        if (item.type === "task") {
          const id = item.tool.id;
          return (
            <TaskRow
              key={item.key}
              findKey={item.key}
              tool={item.tool}
              model={id ? tasks?.get(id) : undefined}
              status={id ? toolStatuses?.get(id) : undefined}
              permissions={id ? permissions.anchored.get(id) : undefined}
              onResolvePermission={onResolvePermission}
              onOpenTask={onOpenTask}
            />
          );
        }
        const message = item.message;
        const isUser = message.role === "user";
        const sent = isUser ? delivery.get(item.key) : undefined;
        const latest = item.key === latestSend?.key;
        const digest = Boolean(message.attribution && FLAGS.linkedSessions && isDigestCard(message));
        const inboundLink =
          message.role === "inbound" && message.inbound?.link_id ? linksById.get(message.inbound.link_id) : undefined;
        return (
          <MessageRow
            key={item.key}
            item={item}
            runway={runwayAnchors.get(item.key)}
            stamps={stamps}
            linked={FLAGS.linkedSessions}
            acknowledged={acknowledged.has(item.key)}
            attached={isUser ? attachedTo.get(item.key) : undefined}
            delivery={sent}
            onRetry={sent?.error && onRetry && !turnActive && latest ? onRetry : undefined}
            signIn={latest ? signIn : undefined}
            foldNewCode={foldNewCode && Boolean(item.live)}
            attachmentUrl={attachmentUrl}
            cadence={
              digest ? digestLink(message.attribution!, links, viewedSessionId, linkName)?.cadence : undefined
            }
            onOpenDelegate={message.role === "inbound" ? onOpenDelegate : undefined}
            relation={
              inboundLink
                ? inboundLink.subject_session_id === viewedSessionId
                  ? "your leader"
                  : "linked to this session"
                : undefined
            }
            findMatches={message.role === "compact" ? summaryMatches.get(item.key) : undefined}
            findOpen={
              message.role === "compact" && findTarget?.kind === "summary" && findTarget.itemKey === item.key
            }
          />
        );
      })}
      {permissions.unanchored.map((req) => {
        const fresh = arrivedPermission(req.id);
        return (
          <Fold key={req.id} appear={fresh} fade>
            <PermissionCard request={req} onResolve={onResolvePermission} ring={fresh} />
          </Fold>
        );
      })}
      {tail}
    </div>
  );
}

/** A reading-runway anchor's attributes (useRunway): `live` is whether the message is still being paced in. */
function anchorAttrs(key: string, live: boolean | undefined): RunwayAnchorAttrs {
  return live === undefined ? {} : { "data-runway-anchor": key, "data-runway-live": live ? "" : undefined };
}

/** Attached updates with no send after them, on the user's side. */
const AttachedRow = memo(function AttachedRow({ run }: { run: MessageItem[] }) {
  return (
    <div className={styles.user}>
      <div className={styles.withAttached}>
        <AttachedUpdates run={run} />
      </div>
    </div>
  );
});

const PlanRow = memo(PlanWidget);

const CardRow = memo(function CardRow({
  findKey,
  card,
  actions,
}: {
  findKey: string;
  card: WorktreeCardModel;
  actions?: WorktreeCardActions;
  /** stampsKey(): a new day or time zone re-renders the card's stamp. */
  stamps: string;
}) {
  return (
    <div className={styles.findable} data-find={findKey}>
      <WorktreeCard card={card} actions={actions} />
    </div>
  );
});

const TaskRow = memo(function TaskRow({
  findKey,
  tool,
  model,
  status,
  permissions,
  onResolvePermission,
  onOpenTask,
}: {
  findKey: string;
  tool: ToolUse;
  model?: TaskModel;
  status?: ToolStatus;
  permissions?: PermissionRequest[];
  onResolvePermission: (id: string, decision: "allow" | "deny") => Promise<void>;
  onOpenTask?: (toolUseId: string, tool: ToolUse) => void;
}) {
  return (
    <div className={styles.findable} data-find={findKey} data-find-tool>
      <TaskCard
        tool={tool}
        model={model}
        status={status}
        permissions={permissions}
        onResolvePermission={onResolvePermission}
        onOpen={onOpenTask && tool.id ? () => onOpenTask(tool.id!, tool) : undefined}
      />
    </div>
  );
});

/**
 * One message, however it renders: a notice, a digest card, a linked
 * session's message, a compaction marker, an inbound message, a system
 * line, or a bubble. Memoized: its props are only what this message uses,
 * so it re-renders when it changes, not when the conversation does.
 */
const MessageRow = memo(function MessageRow({
  item,
  runway,
  stamps: _stamps,
  linked,
  acknowledged,
  attached,
  delivery: sent,
  onRetry,
  signIn,
  foldNewCode,
  attachmentUrl,
  cadence,
  relation,
  onOpenDelegate,
  findMatches,
  findOpen,
}: {
  item: MessageItem;
  /** Set when the message is a reading-runway anchor: whether it's still pacing in. */
  runway?: boolean;
  /** stampsKey(): a new day or time zone re-renders the stamp. */
  stamps: string;
  /** FLAGS.linkedSessions, as a prop: a memoized row reads it again when it flips. */
  linked: boolean;
  acknowledged: boolean;
  attached?: MessageItem[];
  delivery?: Delivery;
  /** Present only when this message can be resent now. */
  onRetry?: (text: string) => void;
  signIn?: ChatRendererProps["signIn"];
  foldNewCode: boolean;
  attachmentUrl?: ChatRendererProps["attachmentUrl"];
  cadence?: Link["cadence"];
  relation?: string;
  onOpenDelegate?: (harnessId: string) => void;
  findMatches?: number;
  findOpen: boolean;
}) {
  const message = item.message;
  const anchor = anchorAttrs(item.key, runway);
  // Injected messages carry role "user" at the transport level, but
  // must never render as the subject user's own turn (decision 2,
  // docs/LINKED-SESSIONS-DESIGN.md) — attribution wins over role.
  // What the message is comes from its wrapper's kind: a notice from
  // mads itself (e.g. a pipeline telling the agent which files a
  // merge changed under it — never the user's voice, and not gated
  // on linking), a digest or signal (a card: only the watching side
  // ever receives one), or a linked session's message (a chip naming
  // the sender by relation).
  if (message.attribution && isNotice(message)) {
    return (
      <NoticeRow
        findKey={item.key}
        attribution={message.attribution}
        text={message.text ?? ""}
        acknowledged={acknowledged}
      />
    );
  }
  if (message.attribution && linked) {
    if (isDigestCard(message)) {
      return (
        <DigestCard
          findKey={item.key}
          source={message.attribution.source_name}
          kind={kindOf(message.attribution) === "signal" ? "signal" : "digest"}
          time={messageStamp(message.timestamp)?.date}
          text={message.text ?? ""}
          cadence={cadence}
          anchor={anchor}
        />
      );
    }
    return (
      <div className={styles.injected} data-find={item.key} {...anchor}>
        <Chip tone="info">
          ⇄ from {message.attribution.relation ?? "a linked session"} · {message.attribution.source_name}
        </Chip>
        <Markdown className={styles.prose} text={message.text ?? ""} breaks />
      </div>
    );
  }
  if (message.role === "compact") {
    return (
      <CompactionMarker
        findKey={item.key}
        findMatches={findMatches}
        findOpen={findOpen}
        marker={message.compact ?? {}}
        summary={message.text}
        timestamp={message.timestamp}
      />
    );
  }
  if (message.role === "inbound" && message.inbound) {
    // From outside MADS, not through a link: the link (when one
    // resolves) only names the relationship, never the delivery.
    return (
      <InboundMessage
        text={message.text}
        inbound={message.inbound}
        timestamp={message.timestamp}
        relation={relation}
        onOpenDelegate={onOpenDelegate}
        findKey={item.key}
        anchor={anchor}
      />
    );
  }
  if (message.notice) {
    // A row the agent wrote itself rather than said (an interrupt
    // marker, a failed turn): a quiet system line, not its voice.
    return (
      <div className={styles.notification} role="note" data-find={item.key}>
        <span aria-hidden="true">⏺</span>
        <span className={styles.notificationText} title={message.text}>
          {message.text}
        </span>
      </div>
    );
  }
  if (message.role === "notification") {
    // The harness telling the agent a background task finished, which
    // can start a turn nobody typed. Drawn as a quiet system line, not
    // in the human's voice: as a user bubble it was a wall of raw
    // <task-notification> XML the human never wrote.
    const at = messageStamp(message.timestamp);
    return (
      <div className={styles.notification} role="note" data-find={item.key}>
        <span aria-hidden="true">⏺</span>
        <span className={styles.notificationText} title={message.text}>
          {message.text || "Background task finished"}
        </span>
        {at && (
          <time className={styles.notificationTime} dateTime={at.iso} title={at.title}>
            {at.label}
          </time>
        )}
      </div>
    );
  }
  const at = messageStamp(message.timestamp);
  const stamp = at && (
    <time className={styles.stamp} dateTime={at.iso} title={at.title}>
      {at.label}
    </time>
  );
  const isUser = message.role === "user";
  const { body, attachments } = isUser
    ? splitAttachments(message.text ?? "")
    : { body: message.text ?? "", attachments: [] };
  const text =
    attachments.length > 0 ? (
      <div className={styles.withAttachments}>
        <MessageAttachments attachments={attachments} attachmentUrl={attachmentUrl} />
        {body && <Markdown className={styles.prose} text={body} breaks />}
      </div>
    ) : (
      <Markdown className={styles.prose} text={body} breaks foldNewCode={foldNewCode} />
    );
  const content = attached ? (
    <div className={styles.withAttached}>
      <AttachedUpdates run={attached} />
      {text}
    </div>
  ) : (
    text
  );
  const retry = onRetry ? () => onRetry(message.text ?? "") : undefined;
  return (
    <div
      className={styles[message.role] ?? styles.agent}
      data-find={item.key}
      // Anchor for the Ctrl+↑/↓ "hop between my messages" shortcut.
      data-user-msg={isUser ? "" : undefined}
      data-undelivered={sent?.error ? "" : undefined}
      {...anchor}
    >
      {/* Revealed on hover (styles.stamp), on the bubble's open side. */}
      {isUser && stamp}
      {sent ? (
        <div className={styles.sent}>
          {content}
          <SendDelivery delivery={sent} onRetry={retry} signIn={signIn} />
        </div>
      ) : (
        content
      )}
      {!isUser && stamp}
    </div>
  );
});
