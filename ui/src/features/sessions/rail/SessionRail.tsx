import { useEffect, useMemo, useRef, useState } from "react";
import type { RailVisibleOrder } from "../state/selectionFollowsList";
import type { CSSProperties, ReactNode } from "react";
import { formatShortcut } from "../../../platform/shortcut";
import { useLiveShells } from "../../../conversation/ShellDock/useLiveShells";
import { useShellDockState } from "../../../conversation/ShellDock/dockState";
import type { ShellInfo } from "../../../conversation/TerminalRenderer/ptyBridge";
import { SessionDeleteConfirmDialog } from "../actions/SessionDeleteConfirmDialog";
import { DeviceScopeBar } from "./DeviceScopeBar";
import { HarnessMark } from "./HarnessMark";
import { HostMark } from "./HostMark";
import { effectiveScope, hostKey, useMesh } from "../../../router/mesh";
import { LinkConnector } from "./LinkConnector";
import { linkBlockedTag } from "../links/linkDraft";
import { StatusMark } from "./StatusMark";
import { DelegateRows } from "./DelegateRows";
import {
  EMPTY_AGENT_STATE,
  EMPTY_OPEN_TASK_BREAKDOWN,
  RAIL_FILTERS,
  filterBucketOf,
  asideDemandsAttention,
  isSetAside,
  mostUrgentBucket,
  statusOf,
  totalOpenTasks,
} from "./railGroups";
import type {
  OpenTaskBreakdown,
  RailFilter,
  RailFilterBucket,
  SessionAgentState,
} from "./railGroups";
import { buildRailRows, computeRailLinks, railDescendants } from "./railLinks";
import type { RailRow, RailShortcut } from "./railLinks";
import {
  isEditableElement,
  matchReason,
  matchSession,
  parseSearchQuery,
  scopeSuggestions,
} from "./railSearch";
import type { MatchReason, SearchMatch } from "./railSearch";
import { activeOrder, doneOrder, rankBetween, useRailRanks } from "./railOrder";
import { useUnseenSessions } from "./railUnseen";
import {
  EMPTY_LABEL_CONTEXT,
  railLabelsFor,
  hasRailLabels,
  railTooltip,
  workspaceFacts,
} from "./railLabels";
import type { RailLabelContext, RailLabels } from "./railLabels";
import { EMPTY_WORKSPACE_INDEX, workspaceIndex } from "../../../router/workspaceRef";
import type { WorkspaceIndex } from "../../../router/workspaceRef";
import { agentIndex } from "../../../router/agentRef";
import { workState, type WorkState } from "../../../conversation/Worktree/workState";
import { plural } from "../../../conversation/Worktree/worktreeCopy";
import { FLAGS } from "../../../featureFlags";
import {
  formatAbsoluteStamp,
  formatElapsedStamp,
  formatRelativeStamp,
  useElapsedNow,
  useRelativeNow,
} from "../../../utils/relativeTime";
import { router, type RouterClient } from "../../../router/client";
import type { Agent, Delegate, Link, OrchestrateStatus, Session, Workspace } from "../../../router/types";
import { Fold, usePresence } from "../../../components/Motion";
import type { DoneMark, DoneMotion } from "./useDoneMotion";
import { requestHeldReveal } from "../../../conversation/HeldUpdates/heldRevealSignal";
import styles from "./SessionRail.module.css";

export interface SessionRailProps {
  sessions: Session[];
  openTaskCounts: Record<string, OpenTaskBreakdown>;
  /** Live agent state per session (useSessionAgentState) — paints the status line, never the order. */
  agentStates?: Record<string, SessionAgentState>;
  selectedId?: string;
  onSelect?: (id: string) => void;
  /**
   * The cards as drawn, after every filter and search: where "the next card"
   * is when the open session goes away (SessionsSurface,
   * selectionFollowsList.ts).
   */
  onVisibleOrder?: (order: RailVisibleOrder) => void;
  /*
   * The rail has no sleep or wake control of its own. ✓ (Done) puts a
   * session to sleep, and the workspace kebab keeps "Sleep now" (also the
   * recovery when the activity record drifts from the real child). A ⏸ on
   * every card made a sleeping card look pausable, i.e. running
   * (docs/HELD-UPDATES-DESIGN.md). Waking needs no step at all: the first
   * send wakes a sleeping session transparently, and the kebab's "Wake now"
   * covers a deliberate warm-up.
   */
  onDelete?: (id: string) => void;
  /**
   * The ✓: check a session off into Done (which also puts its agent to
   * sleep), or bring it back to the top of the active list. `working` is the
   * rail's read of the session mid-turn, so the owner can ask before stopping
   * it (useSessionSleep.requestDone).
   */
  onSetDone?: (session: Session, done: boolean, working: boolean) => void;
  /**
   * The ✓ and bring-back's motion (useDoneMotion): where a card shows while
   * its change is on the way, its mark, and the fold across. Absent, a card
   * changes lists the moment the session list does.
   */
  doneMotion?: DoneMotion;
  /**
   * Persist a drag: the session's new rank in the active list
   * (Session.rail_rank). The rail shows the move at once and reverts it if
   * this rejects. Absent, the grip is not offered.
   */
  onMove?: (id: string, rank: number) => Promise<unknown>;
  /** Linked sessions (flag-gated): every link touching a visible session, deduped. */
  links?: Link[];
  /**
   * Workspace records, for the adaptive context labels — a workspace's
   * primary repo (which is what makes a cwd worth printing) and its default
   * persona (which is what makes an agent NOT worth printing). Matched by
   * name: Session.workspace is a name, not an id.
   */
  workspaces?: Workspace[];
  /**
   * Persona records, so a card can name the persona it is running rather than
   * the `agt_…` reference the record stores (router/agentRef.ts). Absent is a
   * normal pre-load state: the label is dropped, never shown as a hash.
   */
  agents?: Agent[];
  routerClient?: RouterClient;
  /**
   * True once the first session list has actually loaded. The rail seeds its
   * "already seen" set from that list, so it must not do so from the empty
   * pre-load one. Absent, a non-empty list counts as loaded.
   */
  sessionsLoaded?: boolean;
  className?: string;
  /**
   * Settings' "Expose subagents in session list": each session's delegates
   * (harness-run subagents) as rows nested under its card. Default on.
   */
  showDelegates?: boolean;
  /** Settings' "Fade out subagent cards after inactivity", in ms (delegateFadeMs). */
  delegateFadeMs?: number;
  /**
   * The delegate open in the main pane, if any — its row reads selected.
   * `records`: it, its ancestors and its direct subagents as read for that
   * session (useOpenDelegateRecords), laid under the live rows, so they show
   * whatever the fade window has let go of.
   */
  selectedDelegate?: SelectedDelegate;
  /** Opens a delegate in the main pane. */
  onOpenDelegate?: (d: Delegate) => void;
  /**
   * A card's chain button: open the link editor centred on that session. The
   * button is handed over so focus can return to it when the editor closes.
   */
  onOpenLinks?: (sessionId: string, trigger: HTMLElement) => void;
  /** Set while the link editor is open: the rail becomes its picker (RailLinkEditor). */
  linkEditor?: RailLinkEditor;
}

/**
 * The rail while the link editor is open. Cards stop opening sessions: a
 * click (on the card, its chain, or a shortcut row) links that session to the
 * centred one, or opens the existing link's editor.
 */
export interface RailLinkEditor {
  /** The session the editor is centred on — its card wears a "Center" tag. */
  focusId: string;
  /** Sessions linked to the focus in the draft — their cards are checked. */
  linkedIds: ReadonlySet<string>;
  /** Why a session can't be linked to the focus (dimmed; shakes when clicked), or undefined. */
  blockedReason: (sessionId: string) => string | undefined;
  /** Add or select. False means it was refused, and the card shakes. */
  onPick: (sessionId: string) => boolean;
}

/** How many Done rows show before "Show all N completed". */
const DONE_PREVIEW = 5;

/** localStorage key: whether the Done list is open ("0" = collapsed). A view preference, so local. */
export const DONE_OPEN_KEY = "mads.sessionRail.doneOpen";

/** The Done list's open state, remembered across reloads. Open unless the user closed it. */
function useDoneOpen(): [boolean, (open: boolean) => void] {
  const [open, setOpen] = useState(() => {
    try {
      return localStorage.getItem(DONE_OPEN_KEY) !== "0";
    } catch {
      return true;
    }
  });
  return [
    open,
    (next) => {
      setOpen(next);
      try {
        localStorage.setItem(DONE_OPEN_KEY, next ? "1" : "0");
      } catch {
        // Storage blocked: the choice just won't survive a reload.
      }
    },
  ];
}

type DropSide = "before" | "after";

/** A drag in flight: the card being moved, and the slot it is over. */
interface DragState {
  id: string;
  over?: string;
  side?: DropSide;
}

/** The holder card's grip, while the active list can be reordered. */
interface GripProps {
  dragging: boolean;
  onDragStart: () => void;
  onDragEnd: () => void;
}

/** How long the >_ takes to erase itself before its slot closes. */
const SHELL_ERASE_MS = 140;
/** A shell younger than this when the card first sees it has just started. */
const SHELL_FRESH_MS = 2_000;

export function SessionRail({
  sessions: listedSessions,
  openTaskCounts,
  agentStates = {},
  selectedId,
  onSelect,
  onVisibleOrder,
  onDelete,
  onSetDone,
  doneMotion,
  onMove,
  links = [],
  workspaces = [],
  agents = [],
  routerClient = router,
  sessionsLoaded,
  className,
  showDelegates = true,
  delegateFadeMs,
  selectedDelegate,
  onOpenDelegate,
  onOpenLinks,
  linkEditor,
}: SessionRailProps) {
  const linkedSessionsEnabled = FLAGS.linkedSessions;
  const sessions = doneMotion ? doneMotion.apply(listedSessions) : listedSessions;
  useEffect(() => doneMotion?.settle(listedSessions), [doneMotion, listedSessions]);
  // Subscribed once here, not per card: N cards must not each hold a listener
  // on the shell set. Keyed by session; there is at most one shell per session.
  const liveShells = useLiveShells();
  const shellBySession = useMemo(
    () => new Map(liveShells.map((shell) => [shell.sessionId, shell])),
    [liveShells],
  );
  const [query, setQuery] = useState("");
  const railRef = useRef<HTMLDivElement>(null);
  const searchRef = useRef<HTMLInputElement>(null);
  // The user's order, never a live one: see railOrder.ts.
  const { rankOf, setRank } = useRailRanks(sessions, onMove);
  const ordered = activeOrder(sessions, rankOf);
  const { isUnseen, markSeen } = useUnseenSessions(sessions, selectedId, sessionsLoaded);
  const now = useRelativeNow();
  const [filter, setFilter] = useState<RailFilter>("all");
  const [spotDevice, setSpotDevice] = useState<string>();
  // Only All devices has a key to pick a device out from.
  const spot = effectiveScope(useMesh()) === "all" ? spotDevice : undefined;
  const [doneOpen, setDoneOpen] = useDoneOpen();
  const [doneShowAll, setDoneShowAll] = useState(false);
  const [drag, setDrag] = useState<DragState>();
  const [confirmDeleteId, setConfirmDeleteId] = useState<string>();

  const allSessionsById = new Map(sessions.map((s) => [s.id, s]));
  const graph = computeRailLinks(linkedSessionsEnabled ? links : []);
  const allRows = buildRailRows(ordered, allSessionsById, graph);

  // Session.workspace is an id-or-name reference; one index resolves it for
  // every surface below it (search, labels, tooltip) rather than each guessing.
  const wsIndex = workspaceIndex(workspaces);

  // Search bypasses the view entirely: it runs over every row the rail holds,
  // the Done list included, capped or collapsed. A search that only searched what was rendered would be
  // worse than useless.
  const terms = parseSearchQuery(query);
  const searching = terms.length > 0;
  const matchById = new Map<string, SearchMatch>();
  const ranked: { row: RailRow; rank: number; resting: number }[] = [];
  allRows.forEach((row, resting) => {
    let rank: number | undefined;
    // A holder answers for everything nested under it here too, at any depth
    // — a subject can only be shown underneath the holder that owns it.
    // Shortcut rows are pointers, not sessions, so they never match.
    for (const session of [row.session, ...railDescendants(row)]) {
      const match = matchSession(session, terms, wsIndex);
      if (!match) continue;
      matchById.set(session.id, match);
      rank = rank === undefined ? match.rank : Math.min(rank, match.rank);
    }
    if (rank !== undefined) ranked.push({ row, rank, resting });
  });
  // The one sanctioned reorder: relevance while a query is live, because the
  // user asked for it by typing. `resting` is the settled index, so ties break
  // by the user's order and clearing the field drops straight back to it —
  // the order itself is never touched.
  const rows = searching
    ? [...ranked].sort((a, b) => a.rank - b.rank || a.resting - b.resting).map((r) => r.row)
    : allRows;
  const suggestions = scopeSuggestions(sessions, query, wsIndex);

  function bucketOf(session: Session): RailFilterBucket {
    return filterBucketOf(
      statusOf(
        session,
        agentStates[session.id] ?? EMPTY_AGENT_STATE,
        openTaskCounts[session.id] ?? EMPTY_OPEN_TASK_BREAKDOWN,
        now,
      ),
    );
  }

  // A holder answers for every session nested under it, grandchildren
  // included: they ride along when it survives a filter, so counting it as
  // merely "idle" while a nested card is parked would make "Attn. 1" click
  // through to a list without it. Shortcut rows point at cards that live (and
  // are counted) elsewhere, so they never pull a group's bucket.
  const bucketByRowId = new Map<string, RailFilterBucket>(
    rows.map((row) => [
      row.session.id,
      mostUrgentBucket([row.session, ...railDescendants(row)].map(bucketOf)),
    ]),
  );
  // Each chip counts the session cards its filter would show — a group's
  // root and everything nested under it, never shortcut rows — while the
  // filter itself still keeps or drops whole groups by their rolled-up
  // bucket. Like the buckets, this runs over `rows`, so a live search
  // narrows the counts too.
  const counts: Record<RailFilter, number> = { all: 0, working: 0, needs: 0, idle: 0 };
  for (const row of rows) {
    const cards = 1 + railDescendants(row).length;
    counts.all += cards;
    counts[bucketByRowId.get(row.session.id) ?? "idle"] += cards;
  }

  // Narrowing only — the survivors keep the order they already had, which is
  // the whole reason a chip can do triage without a group's side effects.
  const visible =
    filter === "all" ? rows : rows.filter((row) => bucketByRowId.get(row.session.id) === filter);
  const facts = workspaceFacts(workspaces);
  const labelContext: RailLabelContext = {
    facts,
    agents: agentIndex(agents),
  };

  // Two lists: the active one, in the user's order, and Done. A card the user
  // checked off goes to Done unless it currently needs them — then it sits in
  // the active list, at its own rank, until it doesn't.
  //
  // Done is checked on the ROOT only. A linked group is one card with its
  // subjects drawn under it, recursively (railLinks.ts), so checking off a
  // leader takes the connector and every session under it with it —
  // splitting a group across two lists would leave arrows pointing at
  // nothing.
  const active: RailRow[] = [];
  const done: RailRow[] = [];
  // A card folding across (useDoneMotion) is drawn in both lists for the
  // fold: closing in the one it leaves, opening in the other.
  const leavingDone = new Map<string, boolean>();
  for (const row of visible) {
    const crossing = searching ? undefined : doneMotion?.leavingDone(row.session.id);
    if (crossing !== undefined) {
      leavingDone.set(row.session.id, crossing);
      active.push(row);
      done.push(row);
      continue;
    }
    // The group-aware bucket, so a parked subject pulls its whole group back
    // out of Done — the same reason the filter chips count a holder by its
    // most urgent member.
    const bucket = bucketByRowId.get(row.session.id) ?? "idle";
    if (isSetAside(row.session) && !asideDemandsAttention(bucket)) done.push(row);
    else active.push(row);
  }
  /** How a row sits in one list while a card folds across: closing, opening, or neither. */
  const crossingIn = (id: string, inDone: boolean): Crossing => {
    const from = leavingDone.get(id);
    if (from === undefined) return { leaving: false, arriving: false, mark: doneMotion?.markOf(id) };
    const leaving = from === inDone;
    // The mark belongs to the card it was drawn on — the one leaving.
    return { leaving, arriving: !leaving, mark: leaving ? doneMotion?.markOf(id) : undefined };
  };
  const doneArriving = [...leavingDone.values()].some((fromDone) => !fromDone);
  const doneLeaving = [...leavingDone.values()].filter((fromDone) => fromDone).length;
  // Cards in the list by the other device they're on: the device key's
  // counts (DeviceScopeBar). This device's aren't keyed: no mark means here.
  const deviceCounts: Record<string, number> = {};
  for (const row of visible) {
    for (const s of [row.session, ...railDescendants(row)]) {
      const device = hostKey(s.host);
      if (device) deviceCounts[device] = (deviceCounts[device] ?? 0) + 1;
    }
  }
  // While a query is live there is one list: every hit is a result —
  // including the ones checked off, which is the whole point of going looking.
  const listRows = searching ? visible : active;
  const doneRows = searching ? [] : doneOrder(done, (row) => row.session);
  const shownDone = doneShowAll ? doneRows : doneRows.slice(0, DONE_PREVIEW);
  const visibleActiveIds = listRows.flatMap((row) => [row.session.id, ...railDescendants(row).map((s) => s.id)]);
  const visibleDoneIds = doneOpen ? shownDone.flatMap((row) => [row.session.id, ...railDescendants(row).map((s) => s.id)]) : [];
  const visibleKey = `${visibleActiveIds.join(",")}|${visibleDoneIds.join(",")}`;
  useEffect(() => {
    onVisibleOrder?.({ active: visibleActiveIds, done: visibleDoneIds });
    // visibleKey stands for both lists' contents.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visibleKey, onVisibleOrder]);

  // Reordering is a gesture on the whole active list, so it is only offered
  // while the whole list is what's showing: a drop between two of a filter's
  // survivors would land somewhere among cards the user can't see.
  const canReorder = Boolean(onMove) && !searching && filter === "all" && !linkEditor;

  /** Move an active row to `index` in the active list as it would read without it. */
  function moveRow(id: string, index: number) {
    const from = active.findIndex((row) => row.session.id === id);
    if (from < 0) return;
    const rest = active.filter((row) => row.session.id !== id);
    const to = Math.max(0, Math.min(index, rest.length));
    if (to === from) return;
    const above = rest[to - 1]?.session;
    const below = rest[to]?.session;
    setRank(
      active[from].session,
      rankBetween(above && rankOf(above), below && rankOf(below)),
    );
  }

  function dropOn(targetId: string, where: DropSide) {
    const dragged = drag?.id;
    setDrag(undefined);
    if (!dragged || dragged === targetId) return;
    const rest = active.filter((row) => row.session.id !== dragged);
    const at = rest.findIndex((row) => row.session.id === targetId);
    if (at < 0) return;
    moveRow(dragged, at + (where === "after" ? 1 : 0));
  }

  // A shortcut row's jump: bring the session's one real card into view and
  // flash it, so the eye lands on it. A card outside the drawn list (a
  // collapsed Done, a filter) has nothing to scroll to, so this does nothing.
  function jumpTo(id: string) {
    const card = cardElement(id);
    if (!card) return;
    card.scrollIntoView({ block: "nearest" });
    replayAnimation(card, styles.flash);
  }

  function cardElement(id: string) {
    return [...(railRef.current?.querySelectorAll<HTMLElement>("[data-rail-card]") ?? [])].find(
      (el) => el.dataset.railId === id,
    );
  }

  // While the link editor is open, every click on a session is a pick. A
  // refused pick (a session that can't be linked) shakes its card.
  function pickForLinks(id: string) {
    if (!linkEditor || linkEditor.onPick(id)) return;
    const card = cardElement(id);
    if (card) replayAnimation(card, styles.nope);
  }

  // ⌘K / Ctrl-K focuses the field. Capture phase on the document so the rail
  // claims the chord ahead of the command palette's own (bubble-phase)
  // document listener, and only when nothing else is taking the user's
  // typing: with the composer focused the rail keeps its hands off and the
  // chord falls through untouched.
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (!(e.metaKey || e.ctrlKey) || e.key.toLowerCase() !== "k") return;
      const active = document.activeElement;
      if (active !== searchRef.current && isEditableElement(active)) return;
      e.preventDefault();
      e.stopPropagation();
      searchRef.current?.focus();
      searchRef.current?.select();
    }
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
  }, []);

  function commitScope(token: string) {
    setQuery(token);
    searchRef.current?.focus();
  }

  function clearSearch() {
    setQuery("");
    searchRef.current?.focus();
  }

  // ↑/↓ walk the rendered results — the list IS the autosuggest, so the
  // cards themselves are the options and there is no dropdown to walk.
  function walkResults(event: React.KeyboardEvent<HTMLElement>) {
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
    const target = event.target as HTMLElement;
    // ⌥↑ / ⌥↓ on a card: the grip's keyboard equivalent. Focus stays on the
    // card, which keeps its element (and so its focus) across the re-sort.
    if (event.altKey) {
      const id = target.dataset?.railCard !== undefined ? target.dataset.railId : undefined;
      if (!canReorder || !id) return;
      const from = active.findIndex((row) => row.session.id === id);
      if (from < 0) return;
      event.preventDefault();
      moveRow(id, from + (event.key === "ArrowDown" ? 1 : -1));
      return;
    }
    const fromSearch = target === searchRef.current;
    if (!fromSearch && target.dataset?.railCard === undefined) return;
    const cards = [...(railRef.current?.querySelectorAll<HTMLElement>("[data-rail-card]") ?? [])];
    if (cards.length === 0) return;
    event.preventDefault();
    if (fromSearch) {
      if (event.key === "ArrowDown") cards[0].focus();
      return;
    }
    const next = cards.indexOf(target) + (event.key === "ArrowDown" ? 1 : -1);
    // Walking back off the top returns to the field the results came from.
    if (next < 0) searchRef.current?.focus();
    else if (next < cards.length) cards[next].focus();
  }

  function onSearchKeyDown(event: React.KeyboardEvent<HTMLInputElement>) {
    if (event.key === "Enter") {
      // Enter opens the top hit — the result the relevance order put first.
      const top = listRows[0];
      if (!top) return;
      event.preventDefault();
      onSelect?.(top.session.id);
      return;
    }
    if (event.key !== "Escape") return;
    // Escape clears, then blurs: a second press leaves the rail rather than
    // making the first press do two things at once.
    event.preventDefault();
    if (query !== "") setQuery("");
    else searchRef.current?.blur();
  }

  // The delete dialog's copy is about one session, so it needs the record and
  // not just the id — including for a row in the Done list or nested under a
  // link, which is why this reads the unfiltered list.
  const deleteTarget = sessions.find((s) => s.id === confirmDeleteId);

  // Shared by the active list and Done — the two render identical cards.
  const rowProps: RailRowContext = {
    openTaskCounts,
    agentStates,
    shellBySession,
    matchById,
    wsIndex,
    selectedId,
    isUnseen,
    onSeen: markSeen,
    onSelect,
    onSetDone,
    bucketOf,
    onDeleteRequest: setConfirmDeleteId,
    linkedSessionsEnabled,
    linkEditor: linkedSessionsEnabled ? linkEditor : undefined,
    onOpenLinks,
    onPickForLinks: pickForLinks,
    onJump: jumpTo,
    labelContext,
    routerClient,
    spotDevice: spot,
    showDelegates,
    delegateFadeMs,
    selectedDelegate,
    onOpenDelegate,
  };

  return (
    <div
      ref={railRef}
      className={[styles.rail, className].filter(Boolean).join(" ")}
      aria-label="Session list"
      onKeyDown={walkResults}
    >
      {/* One field, no workspace picker: it matches whatever you happen to
          remember — name, workspace, directory or branch. */}
      <div className={styles.searchWrap}>
        <div className={styles.searchField}>
          <span className={styles.searchIcon} aria-hidden="true">
            ⌕
          </span>
          <input
            ref={searchRef}
            type="text"
            className={styles.searchInput}
            value={query}
            placeholder="Search sessions…"
            aria-label="Search sessions"
            aria-keyshortcuts="Meta+k Control+k"
            autoComplete="off"
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={onSearchKeyDown}
          />
          {query !== "" && (
            <button
              type="button"
              className={styles.searchClear}
              title="Clear"
              aria-label="Clear search"
              onClick={clearSearch}
            >
              ✕
            </button>
          )}
          <span className={styles.searchKbd} aria-hidden="true">
            {formatShortcut("Mod+K")}
          </span>
        </div>
        {suggestions.length > 0 && (
          <div className={styles.scopeChips} role="group" aria-label="Scope search">
            {suggestions.map((s) => (
              <button
                key={s.token}
                type="button"
                className={styles.scopeChip}
                onClick={() => commitScope(s.token)}
              >
                <span className={styles.scopeChipKey}>{s.field}:</span>
                {s.value}
                <span className={styles.scopeChipCount}>{s.count}</span>
              </button>
            ))}
          </div>
        )}
      </div>
      <div className={styles.filterBar} role="group" aria-label="Filter sessions">
        {RAIL_FILTERS.map(({ id, label, title }) => (
          <button
            key={id}
            type="button"
            className={[styles.chip, filter === id ? styles.chipOn : ""].filter(Boolean).join(" ")}
            aria-pressed={filter === id}
            title={title}
            onClick={() => setFilter(id)}
          >
            {label}
            <span className={styles.chipCount}>{counts[id]}</span>
          </button>
        ))}
      </div>
      <DeviceScopeBar counts={deviceCounts} spotDevice={spot} onSpot={setSpotDevice} />
      <div className={styles.list} data-rail-list="active">
        {listRows.map((row) =>
          canReorder ? (
            <div
              key={row.session.id}
              className={styles.dropSlot}
              data-drop={drag?.over === row.session.id ? drag.side : undefined}
              onDragOver={(e) => {
                if (!drag) return;
                e.preventDefault();
                e.dataTransfer.dropEffect = "move";
                const rect = e.currentTarget.getBoundingClientRect();
                const side: DropSide = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                if (drag.over !== row.session.id || drag.side !== side) {
                  setDrag({ ...drag, over: row.session.id, side });
                }
              }}
              onDrop={(e) => {
                if (!drag) return;
                e.preventDefault();
                dropOn(row.session.id, drag.side ?? "before");
              }}
            >
              <RailRowFold
                row={row}
                crossing={crossingIn(row.session.id, false)}
                {...rowProps}
                grip={{
                  dragging: drag?.id === row.session.id,
                  onDragStart: () => setDrag({ id: row.session.id }),
                  onDragEnd: () => setDrag(undefined),
                }}
              />
            </div>
          ) : (
            <RailRowFold
              key={row.session.id}
              row={row}
              crossing={searching ? NOT_CROSSING : crossingIn(row.session.id, false)}
              {...rowProps}
            />
          ),
        )}
        {visible.length === 0 && (
          <div className={styles.emptyNote}>
            {searching
              ? `No session matches “${query.trim()}”. Searched name, workspace, directory and branch.`
              : "No sessions match this filter."}
          </div>
        )}
      </div>
      {doneRows.length > 0 && (
        <div className={[styles.list, styles.doneList].join(" ")} data-rail-list="done">
          {/* Open by default and remembered: Done is a list worth scanning on
              purpose, so a fold that hid it every visit worked against that.
              The cap is what keeps it from burying the rail over time. */}
          <button
            type="button"
            className={styles.sectionToggle}
            aria-expanded={doneOpen}
            onClick={() => setDoneOpen(!doneOpen)}
          >
            <span aria-hidden="true">{doneOpen ? "▾" : "▸"}</span>
            Done
            <span
              // Remounted when the count changes, so a card folding into a
              // closed Done list ticks the count it joined.
              key={doneRows.length - doneLeaving}
              className={styles.sectionCount}
              data-bump={(doneArriving && !doneOpen) || undefined}
            >
              {doneRows.length - doneLeaving}
            </span>
          </button>
          {doneOpen &&
            shownDone.map((row) => (
              <RailRowFold key={row.session.id} row={row} crossing={crossingIn(row.session.id, true)} {...rowProps} />
            ))}
          {doneOpen && doneRows.length > DONE_PREVIEW && (
            <button
              type="button"
              className={styles.showMore}
              aria-expanded={doneShowAll}
              onClick={() => setDoneShowAll(!doneShowAll)}
            >
              {doneShowAll ? "Show fewer" : `Show all ${doneRows.length - doneLeaving} completed`}
              <span aria-hidden="true">{doneShowAll ? "▴" : "▾"}</span>
            </button>
          )}
        </div>
      )}
      {deleteTarget && (
        <SessionDeleteConfirmDialog
          open
          session={deleteTarget}
          agentState={agentStates[deleteTarget.id]}
          openTaskBreakdown={openTaskCounts[deleteTarget.id]}
          routerClient={routerClient}
          onConfirm={() => {
            onDelete?.(deleteTarget.id);
            setConfirmDeleteId(undefined);
          }}
          onCancel={() => setConfirmDeleteId(undefined)}
        />
      )}
    </div>
  );
}

/** Everything a card needs from the rail, shared by every card at every depth. */
interface RailRowContext {
  openTaskCounts: Record<string, OpenTaskBreakdown>;
  agentStates: Record<string, SessionAgentState>;
  /** Each live dock shell by session id, hidden or visible. */
  shellBySession: Map<string, ShellInfo>;
  /** Only populated while a query is live — a card's own hit, for its reason line. */
  matchById: Map<string, SearchMatch>;
  /** Resolves a session's workspace reference to its workspace (router/workspaceRef.ts). */
  wsIndex: WorkspaceIndex;
  selectedId?: string;
  /** Not yet hovered, focused or opened by the user — see useUnseenSessions. */
  isUnseen: (id: string) => boolean;
  onSeen: (id: string) => void;
  onSelect?: (id: string) => void;
  onSetDone?: (session: Session, done: boolean, working: boolean) => void;
  /** The rail's group-aware bucket, which the ✓ reads to know whether a turn is running. */
  bucketOf: (session: Session) => RailFilterBucket;
  onDeleteRequest: (id: string) => void;
  linkedSessionsEnabled: boolean;
  linkEditor?: RailLinkEditor;
  onOpenLinks?: (sessionId: string, trigger: HTMLElement) => void;
  /** A click on a session while the link editor is open. */
  onPickForLinks: (id: string) => void;
  /** A shortcut row's click: bring the session's real card into view. */
  onJump: (id: string) => void;
  labelContext: RailLabelContext;
  routerClient: RouterClient;
  /** The device picked out from the device key, or none (SessionRow's spotDevice). */
  spotDevice?: string;
  showDelegates: boolean;
  delegateFadeMs?: number;
  selectedDelegate?: SelectedDelegate;
  onOpenDelegate?: (d: Delegate) => void;
}

/** SessionRailProps.selectedDelegate. */
export interface SelectedDelegate {
  sessionId: string;
  harnessId: string;
  records?: Delegate[];
}

/** A session's delegates nest right under its own card — before any linked subjects, which are other sessions. */
function delegatesOf(ctx: RailRowContext, sessionId: string, linkTrunk = false) {
  if (!ctx.showDelegates) return null;
  const live = ctx.agentStates[sessionId]?.delegates ?? [];
  const open = ctx.selectedDelegate?.sessionId === sessionId ? ctx.selectedDelegate.records : undefined;
  // What the live fold holds wins: it is newer than the open delegate's read.
  const list = open?.length
    ? [...live, ...open.filter((d) => !live.some((l) => l.harness_id === d.harness_id))]
    : live;
  if (list.length === 0) return null;
  return (
    <DelegateRows
      delegates={list}
      selectedHarnessId={
        ctx.selectedDelegate?.sessionId === sessionId ? ctx.selectedDelegate.harnessId : undefined
      }
      onOpen={ctx.onOpenDelegate}
      fadeMs={ctx.delegateFadeMs}
      linkTrunk={linkTrunk}
    />
  );
}

/** Whether anything hangs off this row's link trunk. */
function hasLinkChildren(row: RailRow, ctx: RailRowContext): boolean {
  return ctx.linkedSessionsEnabled && (row.subjects.length > 0 || row.shortcuts.length > 0);
}

/** A card's part in the link editor, when it is open. */
interface CardLinkEdit {
  center: boolean;
  linked: boolean;
  blocked?: string;
}

function linkEditFor(ctx: RailRowContext, id: string): CardLinkEdit | undefined {
  const ed = ctx.linkEditor;
  if (!ed) return undefined;
  const center = id === ed.focusId;
  return { center, linked: !center && ed.linkedIds.has(id), blocked: center ? undefined : ed.blockedReason(id) };
}

/** The props every card, nested or not, takes from the link side of the rail. */
function linkPropsFor(ctx: RailRowContext, row: RailRow) {
  const id = row.session.id;
  return {
    linkedSessionsEnabled: ctx.linkedSessionsEnabled,
    linkCount: ctx.linkedSessionsEnabled ? row.linkCount : 0,
    linkEdit: linkEditFor(ctx, id),
    onPickForLinks: () => ctx.onPickForLinks(id),
    onOpenLinks: ctx.onOpenLinks && ((trigger: HTMLElement) => ctx.onOpenLinks!(id, trigger)),
  };
}

interface Crossing {
  leaving: boolean;
  arriving: boolean;
  mark?: DoneMark;
}
const NOT_CROSSING: Crossing = { leaving: false, arriving: false };

/**
 * A card and everything that hangs off it, in a fold that is always there —
 * so the ✓ and bring-back can fold a card out of one list and into the other
 * without the card's element changing type mid-move.
 */
function RailRowFold({
  crossing,
  ...props
}: RailRowContext & { row: RailRow; grip?: GripProps; crossing: Crossing }) {
  return (
    <Fold open={!crossing.leaving} appear={crossing.arriving} fade>
      <RailRowGroup {...props} mark={crossing.mark} />
    </Fold>
  );
}

function RailRowGroup({
  row,
  grip,
  mark,
  ...ctx
}: RailRowContext & { row: RailRow; grip?: GripProps; mark?: DoneMark }) {
  const children = hasLinkChildren(row, ctx);
  return (
    <>
      <SessionRow
        session={row.session}
        spotDevice={ctx.spotDevice}
        openTaskBreakdown={ctx.openTaskCounts[row.session.id] ?? EMPTY_OPEN_TASK_BREAKDOWN}
        agentState={ctx.agentStates[row.session.id] ?? EMPTY_AGENT_STATE}
        shell={ctx.shellBySession.get(row.session.id)}
        matchReason={reasonFor(row.session, ctx.matchById, ctx.wsIndex)}
        selected={row.session.id === ctx.selectedId}
        unseen={ctx.isUnseen(row.session.id)}
        onSeen={ctx.onSeen}
        onSelect={ctx.onSelect}
        onSetDone={ctx.onSetDone}
        working={ctx.bucketOf(row.session) === "working"}
        doneMark={mark}
        grip={grip}
        onDeleteRequest={ctx.onDeleteRequest}
        labelContext={ctx.labelContext}
        {...linkPropsFor(ctx, row)}
      />
      {delegatesOf(ctx, row.session.id, children)}
      {children && <RailSubjects row={row} ctx={ctx} />}
    </>
  );
}

/**
 * What hangs off a holder's trunk: the sessions whose home it is, each with
 * its own subtree, then a one-line shortcut for each session it holds that is
 * drawn somewhere else. Recursive — a subject that holds others draws its own
 * trunk inside its .subject box, the same way a root does.
 */
function RailSubjects({ row, ctx }: { row: RailRow; ctx: RailRowContext }) {
  return (
    // The subjects share one container so the trunk can be drawn by rules
    // that only ever measure their own box — see .subjects in the CSS. A
    // holder of several subjects gets one numeral on the trunk rather than a
    // "LEADER · 3" pill on its meta row. Shortcuts are not sessions, so the
    // numeral doesn't count them.
    <div className={styles.subjects}>
      {row.subjects.length > 1 && (
        <span className={styles.linkFan} aria-hidden="true">
          {row.subjects.length}
        </span>
      )}
      {/* Each subject and everything under it (its delegates, its own
          subjects) share a box, so the trunk's continuation
          (.subject:not(:last-child)) runs past all of that to the next one,
          and stops at the last. */}
      {row.subjects.map((sub) => (
        <div key={sub.session.id} className={styles.subject}>
          <NestedSessionRow row={sub} ctx={ctx} />
          {delegatesOf(ctx, sub.session.id, hasLinkChildren(sub, ctx))}
          {hasLinkChildren(sub, ctx) && <RailSubjects row={sub} ctx={ctx} />}
        </div>
      ))}
      {row.shortcuts.map((sc) => (
        <div key={`sc-${sc.linkId}`} className={styles.subject}>
          <ShortcutRow
            shortcut={sc}
            onActivate={ctx.linkEditor ? ctx.onPickForLinks : ctx.onJump}
            picking={Boolean(ctx.linkEditor)}
          />
        </div>
      ))}
    </div>
  );
}

function NestedSessionRow({ row, ctx }: { row: RailRow; ctx: RailRowContext }) {
  const sub = row.session;
  const link = row.link!;
  return (
    <SessionRow
      session={sub}
      spotDevice={ctx.spotDevice}
      openTaskBreakdown={ctx.openTaskCounts[sub.id] ?? EMPTY_OPEN_TASK_BREAKDOWN}
      agentState={ctx.agentStates[sub.id] ?? EMPTY_AGENT_STATE}
      shell={ctx.shellBySession.get(sub.id)}
      matchReason={reasonFor(sub, ctx.matchById, ctx.wsIndex)}
      selected={sub.id === ctx.selectedId}
      unseen={ctx.isUnseen(sub.id)}
      onSeen={ctx.onSeen}
      onSelect={ctx.onSelect}
      onDeleteRequest={ctx.onDeleteRequest}
      linkBadge={link.badge}
      orchestrateStatus={link.orchestrateStatus}
      orchestrateError={link.orchestrateError}
      nested
      labelContext={ctx.labelContext}
      {...linkPropsFor(ctx, row)}
    />
  );
}

/**
 * A one-line pointer at a session this holder also leads or watches, whose
 * card is drawn under its home holder instead (railLinks.ts). Not a session
 * row — no status, no actions — so it is a plain button, outside the
 * [data-rail-card] set the keyboard walks.
 */
function ShortcutRow({
  shortcut,
  onActivate,
  picking,
}: {
  shortcut: RailShortcut;
  /** Jump to the real card — or, while the link editor is open, pick the session. */
  onActivate: (id: string) => void;
  picking: boolean;
}) {
  const name = shortcut.session.name || "Untitled session";
  const where = shortcut.homeHolder
    ? `Shown under ${shortcut.homeHolder.name || "Untitled session"}`
    : "Shown at the top level";
  const leader = shortcut.role === "leader";
  return (
    <button
      type="button"
      className={styles.shortcut}
      title={picking ? `Link ${name}` : `${where}. Click to jump.`}
      aria-label={
        picking
          ? `Link ${name} (${leader ? "led" : "watched"} from here)`
          : `Jump to ${name} (${leader ? "led" : "watched"} from here). ${where}.`
      }
      data-rail-shortcut={shortcut.session.id}
      onClick={(e) => {
        e.stopPropagation();
        onActivate(shortcut.session.id);
      }}
    >
      <span
        className={[styles.shortcutGlyph, leader ? styles.shortcutLead : styles.shortcutWatch].join(" ")}
        aria-hidden="true"
      >
        {leader ? "♛" : "◉"}
      </span>
      <span className={styles.shortcutName}>{name}</span>
      <span className={styles.shortcutJump} aria-hidden="true">
        ↗
      </span>
    </button>
  );
}

function reasonFor(
  session: Session,
  matchById: Map<string, SearchMatch>,
  wsIndex: WorkspaceIndex = EMPTY_WORKSPACE_INDEX,
) {
  const match = matchById.get(session.id);
  return match ? matchReason(session, match, wsIndex) : undefined;
}

/** Whether the row, or something in it, holds focus the keyboard put there. */
function keyboardFocusIn(row: HTMLElement | null): boolean {
  return row !== null && (row.matches(":focus-visible") || row.querySelector(":focus-visible") !== null);
}

/**
 * Where the hover action cluster paints: just past the card's right edge,
 * centred on the row (.actionCluster carries the translateY(-50%)). Fixed,
 * not absolute — .rail is overflow-y:auto, and a scroll container clips the
 * cross axis too, so an absolutely positioned child could never escape
 * sideways.
 */
function clusterPlacement(row: HTMLElement): CSSProperties {
  const rect = row.getBoundingClientRect();
  return { top: rect.top + rect.height / 2, left: rect.right };
}

function SessionRow({
  session,
  openTaskBreakdown,
  agentState,
  shell,
  matchReason: reason,
  selected,
  unseen,
  onSeen,
  onSelect,
  onSetDone,
  working = false,
  doneMark,
  grip,
  onDeleteRequest,
  linkBadge,
  linkCount = 0,
  orchestrateStatus,
  orchestrateError,
  nested,
  linkedSessionsEnabled,
  linkEdit,
  onPickForLinks,
  onOpenLinks,
  labelContext = EMPTY_LABEL_CONTEXT,
  spotDevice,
}: {
  session: Session;
  /**
   * The device picked out from the device key (hover or focus), or none:
   * while it's set, a card not on it dims, this device's included.
   */
  spotDevice?: string;
  openTaskBreakdown: OpenTaskBreakdown;
  agentState: SessionAgentState;
  /** This session's live dock shell, hidden or visible; absent on a plain card. */
  shell?: ShellInfo;
  /** Set only when a live search matched this card on something other than its name. */
  matchReason?: MatchReason;
  selected: boolean;
  /** Shown until the user first hovers, focuses or opens the card. */
  unseen: boolean;
  onSeen: (id: string) => void;
  onSelect?: (id: string) => void;
  onSetDone?: (session: Session, done: boolean, working: boolean) => void;
  /** Mid-turn, as the rail reads it: the ✓ asks before stopping a running turn. */
  working?: boolean;
  /** A ✓ or bring-back on its way (useDoneMotion): the card shows it before it moves. */
  doneMark?: DoneMark;
  /** Only on a holder card in a reorderable active list. */
  grip?: GripProps;
  onDeleteRequest: (id: string) => void;
  /** How a nested row hangs from its holder (LINKED / WATCHED) — picks the connector's style. */
  linkBadge?: string;
  /** Counted links touching this session — tints the chain glyph and badges it with the number. */
  linkCount?: number;
  /** Only ever set on a LINKED (leader) subject row — the orchestrate grant's materialization state. */
  orchestrateStatus?: OrchestrateStatus;
  /** Why the tools failed to start, when orchestrateStatus is "failed" — the chain button's tooltip. */
  orchestrateError?: string;
  nested?: boolean;
  linkedSessionsEnabled: boolean;
  /** Set while the link editor is open: this card's part in it. */
  linkEdit?: CardLinkEdit;
  /** A click while the link editor is open. */
  onPickForLinks: () => void;
  /** The chain button: open the link editor on this session. */
  onOpenLinks?: (trigger: HTMLElement) => void;
  /** Adaptive-label inputs, shared by every card in the list. */
  labelContext?: RailLabelContext;
}) {
  const now = useRelativeNow();
  const status = statusOf(session, agentState, openTaskBreakdown, now);
  const name = session.name || "Untitled session";
  // The work note (mockup docs/mockups/session-worktrees.html §1): what's
  // waiting — uncommitted changes, commits to land — in words on the status
  // line. Read off the record's counts, the same ones the dock's Commit/Land
  // control uses. Push isn't noted: commits ahead of the remote are the
  // checkout's, shared by every session working in it, so it would show on
  // all of them. (There was a dot by the name too; it said the same thing,
  // less precisely, and was dropped.)
  // workState without repo state never offers Push, so the rail needn't
  // load any; the filter keeps the type honest.
  const next = workState(session);
  const work = next?.kind === "push" ? null : next;
  // last_turn_at, not updated_at: the stamp says "last reply", and only a turn
  // end writes this field (store.Sessions.RecordTurnEnd), so it cannot be a
  // rename or a summary write wearing a reply's clothes.
  //
  // One stamp, not two. This used to be a stamp here plus a reserved footer
  // line carrying "started X · last reply Y" at opacity 0 — 16px of every card
  // spent showing nothing until the pointer arrived, and the half of it that
  // did show repeated this stamp in longer words. Both absolutes moved into
  // the title, where the thing you hover is the thing you asked about.
  const lastReply = formatRelativeStamp(session.last_turn_at, now);
  // Never dressed up as a reply: a session that has not answered yet reads
  // "new", and its title says so, rather than showing a creation time in the
  // slot the eye reads as "when did this last say something".
  const stamp = lastReply || "new";
  const stampTitle =
    (session.last_turn_at
      ? `Last reply ${formatAbsoluteStamp(session.last_turn_at)}`
      : "No reply yet") + ` · Started ${formatAbsoluteStamp(session.created_at)}`;
  // The ✓ answers the click at once: while the change is on its way, the
  // button already shows where the card is going.
  const isDone = doneMark ? doneMark === "strike" : isSetAside(session);
  // The >_ types itself in when a shell starts while the card is on screen,
  // and erases itself before its slot closes when the shell ends. A shell
  // that was already running — found when the app opens, or when the card
  // mounts — just shows, still.
  const hasShell = shell !== undefined;
  const shellShown = usePresence(hasShell, SHELL_ERASE_MS);
  const [hadShell, setHadShell] = useState(hasShell);
  const [shellMotion, setShellMotion] = useState(false);
  if (hasShell !== hadShell) {
    setHadShell(hasShell);
    setShellMotion(!shell || Date.now() - shell.startedAt < SHELL_FRESH_MS);
  }
  const openTaskCount = totalOpenTasks(openTaskBreakdown);
  const labels = railLabelsFor(session, labelContext);
  // The rest of the record — model, provider, trust, isolation, context
  // occupancy — plus the labels the line above adaptively dropped, and any
  // sidechain the status line deliberately stays quiet about: a backgrounded
  // subagent never takes that line (railGroups.statusOf), so this is the only
  // place it is still counted.
  const backgroundSubagents =
    agentState.subagents - (agentState.blockingSubagents ?? agentState.subagents);
  // A stalled card withholds the clause the agent last reported, because
  // stating it would be stating it as true. It is still the most useful thing
  // to know about the session, so it goes here with the time attached — the
  // difference between "it is doing this" and "this is the last thing it said
  // it was doing, 23h ago".
  const stalledNote =
    status.kind === "stalled"
      ? `Last reported: ${agentState.label ?? "Working…"} (${formatAbsoluteStamp(status.since!)})`
      : "";
  // A shell card says what its shell is doing in the title. "Hidden" is the
  // case worth a peek at what is running, so that is asked once per hover —
  // never on render and never polled (the host answers inspect on demand).
  const dock = useShellDockState(session.id);
  const [hiddenRunning, setHiddenRunning] = useState<string>();
  // Visible only on the selected session: another session's stored `open`
  // just means its dock comes back when you return — its shell is detached.
  const shellOpen = shell !== undefined && selected === true && dock.open;
  const shellNote = !shell
    ? ""
    : shellOpen
      ? "Shell open"
      : hiddenRunning
        ? `Shell hidden · running: ${hiddenRunning}`
        : "Shell hidden";
  function inspectHiddenShell() {
    const host = typeof window !== "undefined" ? window.mads?.shell : undefined;
    if (!shell || shellOpen || !host) return;
    setHiddenRunning(undefined);
    host
      .inspect(shell.shellId)
      .then((activities) => {
        const activity = activities.find((a) => a.shellId === shell.shellId) ?? activities[0];
        if (!activity?.busy) return;
        const [first, ...rest] = activity.processes;
        const command = first?.command ?? activity.foreground;
        if (!command) return;
        setHiddenRunning(rest.length > 0 ? `${command} (+${rest.length} more)` : command);
      })
      // Best effort: a shell that ended mid-hover just keeps the plain clause.
      .catch(() => undefined);
  }
  const tooltip = [
    railTooltip(session, labelContext),
    shellNote,
    stalledNote,
    backgroundSubagents > 0 ? `Background subagents: ${backgroundSubagents} running` : "",
  ]
    .filter(Boolean)
    .join("\n");
  const waitingUpdates = session.waiting_updates ?? 0;
  const hasMeta = openTaskCount > 0 || waitingUpdates > 0;
  const showContext = hasRailLabels(labels);
  // Who runs it, then where: "claude code on tower", at the end of the
  // card's last line. Beside the status's live region, never in it, so a
  // state change doesn't re-announce them.
  const ident = (
    <span className={styles.ident} data-rail-ident="">
      <HarnessMark provider={session.provider} />
      {session.host && !session.host.self && <HostMark host={session.host} />}
    </span>
  );
  const identOn = showContext || hasMeta ? "detail" : reason ? "why" : "status";
  // The action cluster hangs outside the card, so it is painted position:fixed
  // off the row's rect and only revealed once those coordinates exist.
  const rowRef = useRef<HTMLDivElement>(null);
  const hovering = useRef(false);
  const [clusterAt, setClusterAt] = useState<CSSProperties>();
  const clusterAnchored = clusterAt !== undefined;

  function anchorCluster() {
    if (rowRef.current) setClusterAt(clusterPlacement(rowRef.current));
  }

  // Fixed coordinates go stale the moment anything scrolls or the window
  // resizes. Follow the row rather than dismiss, and let go only once the row
  // has left the rail's scroll viewport — a cluster beside a clipped card is
  // the one thing worse than no cluster. The viewport is the box carrying
  // data-rail-scroll (SessionsSurface's aside), not the rail div in this file:
  // that one has no height of its own and is always exactly as tall as the
  // list, so measuring it would put every row permanently "inside".
  useEffect(() => {
    if (!clusterAnchored) return;
    function follow() {
      const row = rowRef.current;
      if (!row) return;
      const rect = row.getBoundingClientRect();
      const rail = row.closest("[data-rail-scroll]");
      const centre = rect.top + rect.height / 2;
      if (rail) {
        const bounds = rail.getBoundingClientRect();
        if (centre < bounds.top || centre > bounds.bottom) {
          setClusterAt(undefined);
          return;
        }
      }
      setClusterAt({ top: centre, left: rect.right });
    }
    window.addEventListener("scroll", follow, true);
    window.addEventListener("resize", follow);
    return () => {
      window.removeEventListener("scroll", follow, true);
      window.removeEventListener("resize", follow);
    };
  }, [clusterAnchored]);

  // Clicking a card opens it read-only — no eager resume. A paused session
  // keeps its inactive state and wakes transparently on the first composer
  // send. Explicit resume is the ▶ pre-warm button below (and the workspace
  // kebab).
  function activate() {
    onSelect?.(session.id);
  }

  // While the link editor is open a card never opens its session: the click
  // links it to the centred one (or opens that link's editor).
  function activateOrPick() {
    if (linkEdit) {
      onPickForLinks();
      return;
    }
    activate();
  }

  return (
    <div
      ref={rowRef}
      role="button"
      title={linkEdit?.blocked ?? (tooltip || undefined)}
      data-rail-card=""
      data-rail-id={session.id}
      aria-current={selected || undefined}
      data-unseen={unseen ? "" : undefined}
      // Awake or asleep is drawn by the status line (Idle vs Sleeping, see
      // RailStatusKind); the attribute lets the e2e journeys read which one
      // the rail's list believes without parsing that text.
      data-activity={session.activity}
      data-done-mark={doneMark}
      data-shell-motion={shellMotion || undefined}
      tabIndex={0}
      className={[
        styles.row,
        selected ? styles.selected : "",
        shellShown.present ? styles.shellCard : "",
        unseen ? styles.unseen : "",
        nested ? styles.nestedRow : "",
        linkEdit?.center ? styles.linkCenter : "",
        linkEdit?.linked ? styles.linkPicked : "",
        linkEdit?.blocked ? styles.linkBlocked : "",
        grip?.dragging ? styles.dragging : "",
        session.host && !session.host.reachable ? styles.hostUnreachable : "",
        spotDevice !== undefined && hostKey(session.host) !== spotDevice ? styles.spotDim : "",
      ]
        .filter(Boolean)
        .join(" ")}
      data-link-edit={linkEdit ? (linkEdit.center ? "center" : linkEdit.linked ? "linked" : linkEdit.blocked ? "blocked" : "") : undefined}
      aria-disabled={linkEdit?.blocked ? true : undefined}
      onClick={activateOrPick}
      onMouseEnter={() => {
        hovering.current = true;
        onSeen(session.id);
        anchorCluster();
        inspectHiddenShell();
      }}
      onMouseLeave={() => {
        hovering.current = false;
        // Moving onto the cluster never lands here — it is a DOM child of the
        // row, so :hover and mouseleave both ignore where it paints. Keep the
        // anchor while the keyboard is inside, though: the reveal is also
        // :focus-visible, and dropping it would yank the button the keyboard
        // is standing on out from under it. A click's focus doesn't count —
        // the cluster is a hover affordance for the pointer.
        if (!keyboardFocusIn(rowRef.current)) setClusterAt(undefined);
      }}
      onFocus={() => {
        onSeen(session.id);
        if (keyboardFocusIn(rowRef.current)) anchorCluster();
      }}
      onBlur={(e) => {
        if (hovering.current) return;
        if (e.relatedTarget instanceof Node && rowRef.current?.contains(e.relatedTarget)) return;
        setClusterAt(undefined);
      }}
      onKeyDown={(e) => {
        // Ignore keydowns that bubbled up from a nested action button —
        // those are handled by the button itself and shouldn't also
        // re-trigger the row's own activate().
        if (e.target !== e.currentTarget) return;
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          activateOrPick();
        }
      }}
    >
      {nested && <LinkConnector watched={linkBadge === "WATCHED"} />}
      {grip && (
        // In the rail's left gutter, outside the card: clear of the unseen
        // bar (inset on the card's own edge), the status mark (inside it) and
        // the link connector (which only ever hangs off a nested subject, and
        // a subject has no grip — it moves with its holder).
        <span
          className={styles.grip}
          draggable
          title={`Drag to reorder · ${formatShortcut("Alt+↑")} / ${formatShortcut("Alt+↓")}`}
          aria-hidden="true"
          data-rail-grip=""
          onClick={(e) => e.stopPropagation()}
          onDragStart={(e) => {
            e.stopPropagation();
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("application/x-mads-session", session.id);
            if (rowRef.current) {
              const rect = rowRef.current.getBoundingClientRect();
              e.dataTransfer.setDragImage(rowRef.current, e.clientX - rect.left, e.clientY - rect.top);
            }
            setClusterAt(undefined);
            grip.onDragStart();
          }}
          onDragEnd={grip.onDragEnd}
        >
          ⠿
        </span>
      )}
      <div className={styles.rowTop}>
        {/* Always there, zero-width without a shell, so its slot can open and close. */}
        <span
          className={[styles.prompt, styles[`status-${status.tone}`]].join(" ")}
          aria-hidden="true"
          data-shell-prompt={shellShown.present ? "" : undefined}
          data-typing={(shellMotion && hasShell) || undefined}
          data-erasing={(shellMotion && shellShown.leaving) || undefined}
        >
          {shellShown.present && (
            <>
              <span>&gt;</span>
              <span>_</span>
            </>
          )}
        </span>
        {linkEdit && <LinkEditTick edit={linkEdit} />}
        <span className={styles.name}>
          <span className={styles.nameText}>{name}</span>
        </span>
        {linkEdit?.blocked && <span className={styles.linkBlockedTag}>{linkBlockedTag(linkEdit.blocked)}</span>}
        {/* The tint is colour alone; this is the same fact for a screen reader. */}
        {unseen && <span className={styles.srOnly}>New session</span>}
        <span className={styles.when} title={stampTitle}>
          {stamp}
        </span>
      </div>
      {/* Always rendered, one clause, never wrapped: the card's height must be
          identical in every state so a state change repaints and never reflows. */}
      <IdentRow ident={identOn === "status" && ident}>
        <div className={[styles.status, styles[`status-${status.tone}`]].join(" ")} role="status">
          <StatusMark kind={status.kind} />
          <span className={styles.statusLabel}>{status.label}</span>
          {status.since && <StatusElapsed since={status.since} />}
          {/* Only while resting: a live state's clause is the thing to read. */}
          {work && RESTING.has(status.kind) && (
            <span className={styles.workNote} data-work-note={work.kind}>
              · {workNote(work)}
            </span>
          )}
        </div>
      </IdentRow>
      {/* One reason, never an inventory: workspace beats branch beats dir. */}
      {reason && (
        <IdentRow ident={identOn === "why" && ident}>
          <div className={styles.why} data-match-reason={reason.field}>
            <span className={styles.whyKey}>{reason.field}</span>
            {reason.value}
          </div>
        </IdentRow>
      )}
      {/* One subordinate line, not two. The adaptive labels and the badges are
          both "detail under the status", and giving each its own row stacked a
          four-line card out of two lines of content — the labels truncate, the
          badges keep their width, and in the common case they sit together. */}
      {(showContext || hasMeta) && (
        <IdentRow ident={identOn === "detail" && ident}>
          <div className={styles.detail}>
            {showContext && <ContextLine labels={labels} />}
            {hasMeta && (
              <div className={styles.rowMeta}>
                <span className={styles.workBreakdown}>
                  {openTaskBreakdown.running > 0 && (
                    <span className={styles.bucketRunning}>{openTaskBreakdown.running} running</span>
                  )}
                  {openTaskBreakdown.ready > 0 && (
                    <span className={styles.bucketReady}>{openTaskBreakdown.ready} ready</span>
                  )}
                  {openTaskBreakdown.blocked > 0 && (
                    <span className={styles.bucketBlocked}>{openTaskBreakdown.blocked} blocked</span>
                  )}
                  {waitingUpdates > 0 && (
                    // Opens the session at its held list (the end of its
                    // conversation), where they can be read, discarded or sent.
                    <button
                      type="button"
                      className={`${styles.bucketWaiting} ${styles.waitingLink}`}
                      title="Held while this session slept; they go with your next message"
                      onClick={(e) => {
                        if (linkEdit) return; // the card's own click picks it for the link
                        e.stopPropagation();
                        onSelect?.(session.id);
                        requestHeldReveal(session.id);
                      }}
                    >
                      {waitingUpdates} {waitingUpdates === 1 ? "update" : "updates"} waiting
                    </button>
                  )}
                </span>
              </div>
            )}
          </div>
        </IdentRow>
      )}
      <div
        className={styles.actionCluster}
        style={clusterAt}
        data-anchored={clusterAnchored ? "" : undefined}
        role="group"
        aria-label={`${name} actions`}
      >
        {/* No link button on another device's session: link writes stay
            on their own host (cross-host links are a v1 non-goal, and the
            host's Mesh Service refuses them). Its links still show. */}
        {linkedSessionsEnabled && !(session.host && !session.host.self) && (
          <LinkTrigger
            name={name}
            linkCount={linkCount}
            orchestrateStatus={orchestrateStatus}
            orchestrateError={orchestrateError}
            onClick={(trigger) => (linkEdit ? onPickForLinks() : onOpenLinks?.(trigger))}
          />
        )}
        {onSetDone && !nested && (
          // ✓ is the task-list gesture, and in this rail it means exactly
          // one thing: a judgement the user made. Every other mark on the
          // card reports what the session is doing — which is why the Done
          // status gave its tick up for a closed ring.
          <button
            type="button"
            className={[styles.actionButton, isDone ? styles.actionButtonOn : ""]
              .filter(Boolean)
              .join(" ")}
            title={
              isDone
                ? "Bring back — return this to the top of the list"
                : "Done — check this off and put its agent to sleep; it comes back if it needs you"
            }
            aria-label={isDone ? `Bring back ${name}` : `Check off ${name}`}
            aria-pressed={isDone}
            onClick={(e) => {
              e.stopPropagation();
              onSetDone(session, !isDone, working);
            }}
          >
            ✓
          </button>
        )}
        <button
          type="button"
          className={[styles.actionButton, styles.actionButtonDanger].join(" ")}
          title="Archive"
          aria-label={`Archive ${name}`}
          onClick={(e) => {
            e.stopPropagation();
            onDeleteRequest(session.id);
          }}
        >
          🗑
        </button>
      </div>
    </div>
  );
}

/**
 * The chain-link glyph every card's link button wears — nested or not,
 * linked or not — tinted and counted once the session has a counted link.
 */
function ChainGlyph({ count }: { count: number }) {
  return (
    <>
      <svg
        className={styles.chainGlyph}
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="2.2"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71" />
        <path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71" />
      </svg>
      {count > 0 && (
        <span className={styles.linkCount} aria-hidden="true" data-link-count={count}>
          {count}
        </span>
      )}
    </>
  );
}

/**
 * Whether a link is in a state the user should see without opening anything.
 * Only trouble qualifies: a degraded orchestrate grant (the leader's tools
 * aren't there and won't arrive on their own). pending_restart is not news —
 * the tools mount at the leader's next idle moment.
 */
function isDegraded(status?: OrchestrateStatus): boolean {
  return status === "unsupported" || status === "failed";
}

const DEGRADED_NOTE: Partial<Record<OrchestrateStatus, string>> = {
  unsupported: "The leader's provider can't host orchestration tools.",
  failed: "Orchestration tools failed to start.",
};

/** The card's tick while the link editor is open: "Center" on the focus, a check on its linked sessions. */
function LinkEditTick({ edit }: { edit: CardLinkEdit }) {
  if (edit.center) {
    return (
      <span className={styles.linkCenterTag} data-link-tick="center">
        Center
      </span>
    );
  }
  return (
    <span
      className={[styles.linkTick, edit.linked ? styles.linkTickOn : ""].filter(Boolean).join(" ")}
      data-link-tick={edit.linked ? "linked" : ""}
      aria-hidden="true"
    >
      {edit.linked ? "✓" : ""}
    </span>
  );
}

/**
 * A card's one link button, the same chain glyph on every card, nested or
 * not. It opens the link editor centred on this session — or, while the
 * editor is open, picks the session like a click on the card does.
 */
function LinkTrigger({
  name,
  linkCount,
  orchestrateStatus,
  orchestrateError,
  onClick,
}: {
  name: string;
  linkCount: number;
  orchestrateStatus?: OrchestrateStatus;
  orchestrateError?: string;
  onClick: (trigger: HTMLElement) => void;
}) {
  const degraded = isDegraded(orchestrateStatus);
  const note = degraded
    ? [DEGRADED_NOTE[orchestrateStatus!], orchestrateStatus === "failed" ? orchestrateError : ""].filter(Boolean).join(" ")
    : undefined;
  return (
    <button
      type="button"
      className={[styles.actionButton, styles.linkTrigger, linkCount > 0 ? styles.linkTriggerLinked : ""]
        .filter(Boolean)
        .join(" ")}
      title={note ?? (linkCount > 0 ? `Links · ${linkCount}` : "Links")}
      aria-label={`Links for ${name}`}
      data-link-trigger=""
      onClick={(e) => {
        e.stopPropagation();
        onClick(e.currentTarget);
      }}
    >
      <ChainGlyph count={linkCount} />
      {degraded && <span className={styles.linkBadgeAlert} aria-hidden="true" />}
    </button>
  );
}

/** Restart a one-shot animation class on an element, even if it is mid-run. */
function replayAnimation(el: HTMLElement, cls: string) {
  el.classList.remove(cls);
  void el.offsetWidth;
  el.classList.add(cls);
  el.addEventListener("animationend", () => el.classList.remove(cls), { once: true });
}

/** Status kinds with nothing live to say — the work note may share the line. */
const RESTING = new Set(["done", "idle", "sleeping"]);

/** The work note: what the dock's Commit/Land control would offer next. */
function workNote(work: Exclude<WorkState, null | { kind: "push" }>): string {
  if (work.kind === "commit") return "uncommitted changes";
  if (work.kind === "outside") return "changes outside this session";
  return `${plural(work.commits, "commit")} to land`;
}

/**
 * The context line (mockup docs/mockups/sessions-ux-v2.html §2): where the
 * session belongs, then its branch. One line, never wrapped — the branch
 * truncates first, since the location is the answer the rail is scanned for.
 */
/** A card line, with the marks at its end when it's the card's last. */
function IdentRow({ ident, children }: { ident: ReactNode; children: ReactNode }) {
  if (!ident) return children;
  return (
    <div className={styles.identRow}>
      {children}
      {ident}
    </div>
  );
}

function ContextLine({ labels }: { labels: RailLabels }) {
  const parts = [
    labels.location ? { key: "location", cls: styles.ctxLocation, text: labels.location } : undefined,
    labels.branch ? { key: "branch", cls: styles.ctxBranch, text: labels.branch } : undefined,
  ].filter((part): part is { key: string; cls: string; text: string } => part !== undefined);
  return (
    <div className={styles.context}>
      {labels.retro && (
        <span className={styles.ctxRetro} title="Retro session" data-label="retro">
          ↺
        </span>
      )}
      {parts.map((part, i) => [
        i > 0 ? (
          <span key={`${part.key}-sep`} className={styles.ctxSep} aria-hidden="true">
            ·
          </span>
        ) : null,
        <span key={part.key} className={part.cls} data-label={part.key}>
          {part.text}
        </span>,
      ])}
    </div>
  );
}

/**
 * A live state's elapsed counter. Its own component on purpose: the 1s clock
 * is only subscribed while some card is mid-turn or parked, so a rail of
 * resting sessions runs no seconds timer at all.
 */
function StatusElapsed({ since }: { since: string }) {
  const elapsed = formatElapsedStamp(since, useElapsedNow());
  if (!elapsed) return null;
  return <span className={styles.statusElapsed}>{elapsed}</span>;
}
