import { useCallback, useEffect, useRef, useState } from "react";
import { router, type RouterClient } from "../../../router/client";
import {
  eventsReady,
  getIncompatiblePeers,
  happenedSince,
  peerEventsReady,
  subscribeToEvents,
  windowNoticesSince,
} from "../../../router/events";
import { clientForHost, meshShowsAll, scopePeer, useMesh, type MeshSnapshot } from "../../../router/mesh";
import { DEFAULT_DELEGATE_FADE_MS } from "../rail/DelegateRows";
import { isLiveDelegate } from "../../../router/delegateLive";
import type { SessionAgentState } from "../rail/railGroups";
import type { AgentState, Delegate, Envelope, Session, SessionPermissionRequest } from "../../../router/types";

/**
 * The rail's status line (docs/mockups/sessions-ux-v2.html §1): every signal
 * here rides the shared control-plane stream, so the rail can watch all
 * sessions at once on ONE connection — the per-session data-plane /output
 * stream costs one socket per card and the browser only grants ~6 per origin.
 *
 * session.agent_state is the authoritative turn signal (state, the live clause
 * and the turn's start), so working/idle is no longer inferred from whichever
 * in-turn event happened to arrive: the others each answer for their own field
 * only — a crash, an approval park, the running delegates. It also replaces
 * session.turn_ended as the end-of-turn signal, which is what closes the
 * "Done · your turn" gap on a turn that produced no digest delta (turn_ended
 * is skipped for those; a state transition is not).
 */
/** How many remote sessions' approvals the rail reads at once (see the hook). */
const APPROVAL_SEED_CONCURRENCY = 2;

const AGENT_STATE_EVENT_TYPES = [
  "session.agent_state",
  "session.activity_changed",
  "session.crashed",
  "session.permission_requested",
  "session.permission_resolved",
  "session.delegate_changed",
];

/**
 * Mutable per-session accumulator. Kept out of state: only its projection renders.
 *
 * The event bus is live-only (router/events.ts), so this fold hears only what
 * happens after the window subscribed. What it can't get back after a reload
 * or in a new window, knowingly: "Done · your turn" (`done`, only ever set by
 * a live idle transition) and "Crashed" (`crashed`, only by a live
 * session.crashed) — neither has a REST source, and both are momentary
 * notices rather than state. And a seeded approval's start (`pending[].at`)
 * is when the seed arrived, not when the session parked: GET
 * /permission-requests doesn't say. Everything else is seeded: running
 * agents from the session records' mirror, delegates from the cold read,
 * approvals from the approvals seed (both in the hook below).
 */
interface Fold {
  crashed: boolean;
  /** Unresolved permission parks, request_id → the tool it named and when it parked. */
  pending: Map<string, { tool?: string; at: string }>;
  /**
   * Live delegates (docs/DELEGATES-DESIGN.md) by harness id, at every depth —
   * running, or waiting on work they own (isLiveDelegate). The server
   * decides their lifecycle, so this only mirrors session.delegate_changed.
   * `backgrounded`: its parent is NOT waiting on it.
   */
  delegates: Map<string, Delegate>;
  /**
   * Finished delegates still inside the fade window (Settings' "Fade out
   * subagent cards after inactivity") — seen ending live, or loaded by the
   * cold read, so they survive a reload. DelegateRows decides, minute by
   * minute, which are still shown; this only drops what is past the window.
   */
  recent: Map<string, Delegate>;
  /**
   * Every delegate this connection has heard about live, running or not. The
   * cold read (GET /delegates?ended_after=…) may answer after a newer event,
   * and must never resurrect a delegate that event already retired.
   */
  heard: Set<string>;
  /**
   * Permission request ids this connection heard live (requested or
   * resolved). The approvals seed may answer after a newer event, and must
   * never re-open a park that event resolved.
   */
  heardPermissions: Set<string>;
  /**
   * This connection heard the session's parks cleared wholesale (a turn
   * ending, the process going to sleep or crashing). The approvals seed is
   * older than that, so it adds nothing to this session; a request parked
   * after the clear announces itself live.
   */
  parksClearedLive: boolean;
  /**
   * The latest session.agent_state this connection saw. Once set it supersedes
   * the record mirror for good: the stream is newer than any list refetch.
   */
  live?: AgentState;
  done: boolean;
  /** The newest envelope stamp from this session — the stall check's "last heard". */
  heardAt?: string;
}

function emptyFold(): Fold {
  return {
    crashed: false,
    pending: new Map(),
    delegates: new Map(),
    recent: new Map(),
    heard: new Set(),
    heardPermissions: new Set(),
    parksClearedLive: false,
    done: false,
  };
}

/**
 * An in-turn signal clears the two stale states: a crash (the session plainly
 * restarted) and the sticky "Done · your turn" (the next turn started, which
 * is one of that stickiness's two exits — the other is opening the session).
 * It no longer decides that a turn is in flight; session.agent_state does.
 */
function clearStale(fold: Fold): void {
  fold.crashed = false;
  fold.done = false;
}

/**
 * The session's process is gone (asleep, or crashed): nothing is parked and
 * no delegate can still be running inside it. The server concludes the same
 * (the runner stops them on process exit), but a runner that died hard never
 * gets to say so — this is what keeps such a card from spinning forever.
 * Finished delegates stay: they are history, and a sleeping session's card
 * keeps showing them for the fade window like any other.
 */
function clearInFlight(fold: Fold): void {
  fold.pending.clear();
  fold.parksClearedLive = true;
  fold.delegates.clear();
}

/**
 * The finished delegates a live one (running or waiting) descends from, via
 * parent_harness_id: the rail keeps a parent's row while anything under it
 * is live, so the row it nests under has to outlast the fade window too.
 */
function liveAncestors(fold: Fold): Set<string> {
  const out = new Set<string>();
  for (const d of fold.delegates.values()) {
    let parent = d.parent_harness_id;
    while (parent && !out.has(parent)) {
      out.add(parent);
      parent = (fold.delegates.get(parent) ?? fold.recent.get(parent))?.parent_harness_id;
    }
  }
  return out;
}

/**
 * Drops finished delegates past the fade window (Infinity: never) — except
 * one with a live descendant, which stays until that finishes; after that it
 * fades from its own ended_at, so it may go at once.
 */
function pruneRecent(fold: Fold, fadeMs: number, now: number): void {
  if (fadeMs === Infinity) return;
  const keep = liveAncestors(fold);
  for (const [id, d] of fold.recent) {
    if (keep.has(id)) continue;
    const ended = d.ended_at ? Date.parse(d.ended_at) : NaN;
    if (!Number.isFinite(ended) || now - ended >= fadeMs) fold.recent.delete(id);
  }
}

/**
 * `news`: the envelope happened since this window's notice epoch
 * (router/events.ts windowNoticesSince). Anything older folds into state
 * like anything else but stages no sticky notice ("Done · your turn",
 * "Crashed") — the same as after a reload.
 */
function apply(fold: Fold, env: Envelope, fadeMs: number, news = true): void {
  // Parsed, not string-compared: RFC3339Nano drops trailing zeros, so ".1Z" sorts after ".12Z".
  if (env.timestamp && (!fold.heardAt || Date.parse(env.timestamp) > Date.parse(fold.heardAt))) {
    fold.heardAt = env.timestamp;
  }
  switch (env.type) {
    case "session.agent_state": {
      const state = (env.payload ?? {}) as Partial<AgentState>;
      if (state.state !== "working" && state.state !== "idle") return;
      // `since` is the turn's start, held across the turn's label changes so
      // the card's elapsed counter spans the whole turn. Fall back to the
      // envelope's own stamp rather than dropping the transition.
      fold.live = {
        state: state.state,
        label: state.label,
        since: state.since || env.timestamp,
        background: state.background,
      };
      if (state.state === "working") {
        clearStale(fold);
        return;
      }
      fold.crashed = false;
      // The main agent's turn is over, so nothing of ITS is parked. Its
      // delegates are another matter: a backgrounded one outlives the turn
      // that spawned it, and only the server's delegate record says when it
      // ends — retiring it here is what used to read a busy session "Ready".
      fold.pending.clear();
      fold.parksClearedLive = true;
      if (news) fold.done = true;
      return;
    }
    case "session.activity_changed": {
      // Going to sleep is the turn's other ending, and the only one that
      // arrives when the child is killed rather than finished — a rebuild, a
      // Close, the supervisor healing a stale `active` record. Without it a
      // session terminated mid-sidechain keeps both a spinning card and its
      // subagent count forever: mirrored() refuses to trust a working
      // mirror on a dead session, but `live` outranks the mirror, so the
      // guard never gets a say. Waking says nothing about a turn, so only
      // the transition to inactive is news here.
      const p = (env.payload ?? {}) as { activity?: string };
      if (p.activity !== "inactive") return;
      fold.live = { state: "idle", since: env.timestamp };
      clearInFlight(fold);
      return;
    }
    case "session.crashed":
      // A crash ends whatever was in flight — nothing is working, parked or
      // waiting on the user any more. The idle marker is deliberate: it stops
      // a stale working mirror on the record from re-animating the card.
      // Only ever sets: an old crash (not news) must not clear a newer one.
      if (news) fold.crashed = true;
      fold.done = false;
      fold.live = { state: "idle", since: env.timestamp };
      clearInFlight(fold);
      return;
    case "session.permission_requested": {
      const p = (env.payload ?? {}) as { request_id?: string; tool?: string };
      clearStale(fold);
      if (p.request_id) fold.heardPermissions.add(p.request_id);
      fold.pending.set(p.request_id ?? String(env.seq), { tool: p.tool, at: env.timestamp });
      return;
    }
    case "session.permission_resolved": {
      const p = (env.payload ?? {}) as { request_id?: string };
      // Resolved either way, the turn carries on — the park is over, the work isn't.
      clearStale(fold);
      if (p.request_id) fold.heardPermissions.add(p.request_id);
      fold.pending.delete(p.request_id ?? String(env.seq));
      return;
    }
    case "session.delegate_changed": {
      const d = (env.payload ?? {}) as Partial<Delegate>;
      // Not an in-turn signal: a delegate reports long after the turn that
      // spawned it, and must not retire a sticky "Done · your turn".
      if (!d.harness_id) return;
      fold.heard.add(d.harness_id);
      const record = { ...d, started_at: d.started_at ?? env.timestamp } as Delegate;
      // A waiting one is live: its turn ended, its work didn't. It joins the
      // fade window only once it stops waiting, counted from its ended_at.
      if (isLiveDelegate(record)) {
        fold.delegates.set(record.harness_id, record);
        fold.recent.delete(record.harness_id);
      } else {
        fold.delegates.delete(record.harness_id);
        fold.recent.delete(record.harness_id);
        fold.recent.set(record.harness_id, { ...record, ended_at: record.ended_at ?? env.timestamp });
        pruneRecent(fold, fadeMs, Date.now());
      }
      return;
    }
  }
}

/**
 * Whether the main agent is, in the end, waiting on this running delegate: it
 * runs in the foreground of a parent that is itself blocking — the main
 * agent, or a foreground subagent the main agent waits on. A parent this
 * connection doesn't hold (not live, or never heard) ends the chain at the
 * delegate's own flag, so a record the rail can't place counts as it always
 * did.
 */
function blocksMainAgent(d: Delegate, live: ReadonlyMap<string, Delegate>, seen = new Set<string>()): boolean {
  if (d.backgrounded) return false;
  const parent = d.parent_harness_id ? live.get(d.parent_harness_id) : undefined;
  if (!parent || seen.has(parent.harness_id)) return true;
  seen.add(d.harness_id);
  return parent.state === "running" && blocksMainAgent(parent, live, seen);
}

/**
 * The record mirror, read as the state this browser would otherwise have
 * missed — a reload or an SSE reconnect mid-turn has only the record to go on,
 * which is exactly why the Runner writes it.
 *
 * Only a working state or a background-process count is worth reading, and
 * only on a live session: only the running Runner clears agent_state
 * (pkg/contracts/session.go says so), so a hard-killed process leaves either
 * behind and a card would spin, or wait, forever.
 */
function mirrored(session: Session): AgentState | undefined {
  const state = session.agent_state;
  if (!state || session.activity !== "active") return undefined;
  if (state.state !== "working" && !state.background) return undefined;
  return state;
}

function foldFor(folds: Map<string, Fold>, sessionId: string): Fold {
  let fold = folds.get(sessionId);
  if (!fold) {
    fold = emptyFold();
    folds.set(sessionId, fold);
  }
  return fold;
}

/**
 * The delegates cold read: the window's live and recently finished
 * records (see the hook's cold read), under anything the stream has said
 * since.
 */
function readDelegates(client: RouterClient, fadeMs: number): Promise<Delegate[]> {
  return fadeMs === 0
    ? client.listDelegatesEndedAfter(new Date().toISOString())
    : fadeMs === Infinity
      ? client.listDelegates()
      : client.listDelegatesEndedAfter(new Date(Date.now() - fadeMs).toISOString());
}

function mergeDelegates(folds: Map<string, Fold>, list: Delegate[], fadeMs: number): void {
  for (const d of list) {
    const fold = foldFor(folds, d.session_id);
    if (fold.heard.has(d.harness_id)) {
      // The stream spoke since this snapshot was taken, and wins —
      // except over a finished record the window merely pruned: the
      // snapshot can't be staler than an ending, and a window that has
      // since widened (Never, once Config loads) wants it back.
      const tracked = fold.delegates.has(d.harness_id) || fold.recent.has(d.harness_id);
      if (tracked || isLiveDelegate(d)) continue;
    }
    if (isLiveDelegate(d)) fold.delegates.set(d.harness_id, d);
    else fold.recent.set(d.harness_id, d);
  }
  for (const fold of folds.values()) pruneRecent(fold, fadeMs, Date.now());
}

/** The approvals seed's merge (see the hook): true if it added a park. */
function mergeApprovals(folds: Map<string, Fold>, list: SessionPermissionRequest[]): boolean {
  const now = new Date().toISOString();
  let changed = false;
  for (const req of list) {
    if (req.status !== "pending" || !req.session_id) continue;
    const fold = foldFor(folds, req.session_id);
    if (fold.parksClearedLive || fold.heardPermissions.has(req.id) || fold.pending.has(req.id)) continue;
    fold.pending.set(req.id, { tool: req.tool, at: now });
    changed = true;
  }
  return changed;
}

/**
 * The peers whose sessions the rail lists live (mesh mode): what
 * usePeerLibrary reads labels from — All devices, or the one device in
 * scope; visible; connected — plus a peer this window itself marked as
 * unable to serve its log (getIncompatiblePeers), which reads as
 * version_mismatch but still lists its sessions: its lane keeps its slow
 * head recheck, so it comes back without a reload once that peer updates.
 */
export function railLanePeers(mesh: MeshSnapshot): string[] {
  if (!meshShowsAll(mesh)) return [];
  const only = scopePeer(mesh.scope);
  const stale = getIncompatiblePeers();
  return mesh.peers
    .filter((p) => !p.hidden && (only === undefined || p.name === only))
    .filter((p) => p.reachability === "connected" || stale.has(p.name))
    .map((p) => p.name)
    .sort();
}

/**
 * A live subagent whose parent ended before the window: the list didn't
 * carry the parent, and without it the rail has nowhere to nest the row.
 * One read per such session — not per record — fills the chain in. Routed
 * by session id, so a remote session's read goes to its host.
 */
async function fillAncestors(folds: Map<string, Fold>, cancelled: () => boolean, publish: () => void): Promise<void> {
  const missing = [...folds.entries()].filter(([, fold]) =>
    [...liveAncestors(fold)].some((id) => !fold.delegates.has(id) && !fold.recent.has(id)),
  );
  await Promise.all(
    missing.map(async ([sessionId, fold]) => {
      const list = await router.getSessionDelegates(sessionId).catch(() => [] as Delegate[]);
      if (cancelled()) return;
      const byId = new Map(list.map((d) => [d.harness_id, d]));
      // Until nothing new: a filled-in parent may name a parent of its own.
      for (let added = true; added; ) {
        added = false;
        for (const id of liveAncestors(fold)) {
          const d = byId.get(id);
          // Only the gaps: anything held already is as new or newer.
          if (!d || fold.delegates.has(id) || fold.recent.has(id)) continue;
          if (isLiveDelegate(d)) fold.delegates.set(id, d);
          else fold.recent.set(id, d);
          added = true;
        }
      }
    }),
  );
  if (!cancelled() && missing.length > 0) publish();
}

/** Only sessions with something to say appear, exactly like useOpenTaskCounts. */
function project(
  folds: Map<string, Fold>,
  sessions: Session[],
): Record<string, SessionAgentState> {
  const next: Record<string, SessionAgentState> = {};
  const ids = new Set(folds.keys());
  const byId = new Map<string, Session>();
  for (const session of sessions) {
    byId.set(session.id, session);
    if (mirrored(session)) ids.add(session.id);
  }
  for (const id of ids) {
    const fold = folds.get(id);
    const session = byId.get(id);
    // The stream wins wherever it has spoken — including when it says idle.
    // The record only fills the silence before this connection's first
    // transition for that session.
    const agent = fold?.live ?? (session ? mirrored(session) : undefined);
    // The oldest unresolved park is the one the card names: it's the one that
    // has been waiting on the user longest.
    const park = [...(fold?.pending.values() ?? [])].sort((a, b) => a.at.localeCompare(b.at))[0];
    // Delegates count only on a live session: a sleeping one's process is
    // gone, whatever a record that missed its last write still says.
    const delegates =
      fold && (!session || session.activity === "active") ? [...fold.delegates.values()] : [];
    // Counted at every depth: a subagent's own subagents are the session's
    // work too. Running and waiting apart — a waiting one spends nothing
    // until what it waits on reports back, so it must not spin the card.
    const running = delegates.filter((d) => d.state === "running");
    const state: SessionAgentState = { subagents: running.length };
    const waiting = delegates.length - running.length;
    if (waiting > 0) state.waitingSubagents = waiting;
    // Only when it says something, like every other field here: absent means
    // "they all block", so the common case keeps the shape it always had.
    const blocking = running.filter((d) => blocksMainAgent(d, fold!.delegates)).length;
    if (blocking !== state.subagents) state.blockingSubagents = blocking;
    if (running.length > 0) {
      state.subagentsSince = running.map((d) => d.started_at).sort()[0];
    }
    const recent = fold ? [...fold.recent.values()] : [];
    if (delegates.length + recent.length > 0) {
      state.delegates = [...delegates, ...recent].sort((a, b) => a.started_at.localeCompare(b.started_at));
    }
    if (fold?.crashed) state.crashed = true;
    if (park) {
      state.awaitingSince = park.at;
      if (park.tool) state.awaitingTool = park.tool;
    }
    if (agent?.state === "working") {
      state.workingSince = agent.since;
      // Heard during this turn — an older stamp is a previous turn's.
      if (fold?.heardAt && Date.parse(fold.heardAt) > Date.parse(agent.since)) state.lastHeardAt = fold.heardAt;
      if (agent.label) state.label = agent.label;
    }
    // Live-only, like the delegates: a sleeping session's processes went
    // with its child, whatever its last count said.
    if (agent?.background && (!session || session.activity === "active")) state.background = agent.background;
    if (fold?.done) state.done = true;
    if (state.crashed || state.awaitingSince || state.workingSince || state.done || state.delegates || state.background) {
      next[id] = state;
    }
  }
  return next;
}

/**
 * Per-session live agent state, folded from the control-plane session.*
 * stream over the mirror on each session record — one map keyed by session id,
 * the same shape (and the same shared SSE bus) as useOpenTaskCounts.
 *
 * `sessions` supplies that mirror, so a reload mid-turn paints the live state
 * from the list fetch alone rather than waiting for the next transition.
 * `openSessionId` is the sticky-done reader receipt: opening a session is the
 * user seeing that it came back.
 */
export function useSessionAgentState(
  sessions: Session[] = [],
  openSessionId?: string,
  /** How long a finished delegate keeps its row (DelegateRows' delegateFadeMs); Infinity: never fades. */
  fadeMs: number = DEFAULT_DELEGATE_FADE_MS,
): Record<string, SessionAgentState> {
  const folds = useRef(new Map<string, Fold>());
  const [states, setStates] = useState<Record<string, SessionAgentState>>({});
  // Read inside the subscriber, so changing the open session never tears down
  // and reopens the connection.
  const openRef = useRef(openSessionId);
  openRef.current = openSessionId;
  const sessionsRef = useRef(sessions);
  sessionsRef.current = sessions;
  const fadeRef = useRef(fadeMs);
  fadeRef.current = fadeMs;

  const publish = useCallback(() => setStates(project(folds.current, sessionsRef.current)), []);

  // Every envelope, this device's or a peer lane's: folds are keyed by
  // session id, random per install, so one map holds every device's.
  // The window's notice epoch, not this mount's: after a surface round trip
  // the resumed connection brings what finished while the rail was gone,
  // and that is still news (router/events.ts windowNoticesSince).
  const onEnvelope = useCallback(
    (env: Envelope, noticesSince: number) => {
      if (!env.session_id) return;
      const fold = foldFor(folds.current, env.session_id);
      apply(fold, env, fadeRef.current, happenedSince(env, noticesSince));
      // A turn that ends in the session you're looking at was never news.
      if (env.session_id === openRef.current) fold.done = false;
      publish();
    },
    [publish],
  );

  useEffect(() => {
    const noticesSince = windowNoticesSince();
    return subscribeToEvents({ types: AGENT_STATE_EVENT_TYPES }, (env) => onEnvelope(env, noticesSince));
  }, [onEnvelope]);

  // The cold read: delegates that started or ended before this connection
  // opened never announce themselves again, so one call answers for every
  // session — the live ones, plus the finished ones the fade window still
  // shows. "0 min" asks for what ended after now: nothing finished, but every
  // live one — waiting included, which ?state=running would miss (the store
  // serves waiting records as live, LiveOrEndedAfter). Read after the
  // subscription above and behind the bus's ready barrier (eventsReady), so
  // nothing falls in the gap; anything the stream has spoken about since wins
  // over this older snapshot. A changed window reads again.
  useEffect(() => {
    let cancelled = false;
    eventsReady()
      .then(() => (cancelled ? [] : readDelegates(router, fadeMs)))
      .then((list) => {
        if (cancelled) return;
        mergeDelegates(folds.current, list, fadeMs);
        publish();
        return fillAncestors(folds.current, () => cancelled, publish);
      })
      // Best effort: without it, live events still fill the count in.
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [fadeMs, publish]);

  // The approvals seed: the bus never replays session.permission_requested,
  // so a park from before this window subscribed comes from one window-wide
  // read (GET /permission-requests), not one per session. Subscribed above,
  // then behind the ready barrier, then read; a request the stream has
  // spoken about since, or a session whose parks the stream has since
  // cleared, wins over this snapshot. The snapshot has no park time, so a
  // seeded park reads as parked from when the seed arrived.
  //
  // Unlike the other seeds this snapshot comes from each live session
  // child's memory, not the Data Service's log, and the child changes its
  // memory first and appends the event after (services/session's
  // RequestPermission / finishPermission). So the snapshot runs AHEAD of the
  // log, never behind what the log says at the moment it is read:
  //  - a request parked but not yet appended shows up early; its
  //    permission_requested follows live and lands as a no-op;
  //  - a request resolved but not yet appended is already gone; if this
  //    connection heard it requested, the heard guard keeps it until the
  //    permission_resolved follows live;
  //  - an event that reaches the window before the seed's answer does can
  //    be newer than the snapshot (it was appended after the child was
  //    read): the heard and cleared guards make it win.
  // What is still possible: an append that failed (best effort, logged by
  // the child) leaves the rail and the child disagreeing until the next
  // event for that request or session; and a child that failed or was too
  // slow to answer the Router contributes nothing, so its parks appear only
  // when the next one is requested.
  useEffect(() => {
    let cancelled = false;
    eventsReady()
      .then(() => (cancelled ? [] : router.listPermissionRequests()))
      .then((list) => {
        if (cancelled) return;
        if (mergeApprovals(folds.current, list)) publish();
      })
      // Best effort: live events still bring the next park in.
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [publish]);

  // Mesh mode: the other devices' sessions the rail lists, live. Each
  // listed peer is a lane on this device's one connection
  // (router/events.ts, "Peer lanes"), never a connection of its own, and
  // its seeds are the same reads asked of that peer, behind that lane's
  // barrier (peerEventsReady): subscribed, then ready, then read, then
  // merged under whatever the stream has said since, exactly as above.
  // A lane that comes back after it was degraded re-reads (onReseed).
  const lanePeersKey = railLanePeers(useMesh()).join(",");
  const [laneEpoch, setLaneEpoch] = useState(0);
  useEffect(() => {
    if (lanePeersKey === "") return;
    const noticesSince = windowNoticesSince();
    const offs = lanePeersKey.split(",").map((peer) =>
      subscribeToEvents(
        { peer, types: AGENT_STATE_EVENT_TYPES, onReseed: () => setLaneEpoch((n) => n + 1) },
        (env) => onEnvelope(env, noticesSince),
      ),
    );
    return () => {
      for (const off of offs) off();
    };
  }, [lanePeersKey, onEnvelope]);

  // The delegates cold read, per peer (GET /peers/{peer}/delegates).
  useEffect(() => {
    if (lanePeersKey === "") return;
    let cancelled = false;
    for (const peer of lanePeersKey.split(",")) {
      const client = clientForHost({ name: peer, self: false, reachable: true });
      peerEventsReady(peer)
        .then(() => (cancelled ? [] : readDelegates(client, fadeMs)))
        .then((list) => {
          if (cancelled) return;
          mergeDelegates(folds.current, list, fadeMs);
          publish();
          return fillAncestors(folds.current, () => cancelled, publish);
        })
        .catch(() => undefined);
    }
    return () => {
      cancelled = true;
    };
  }, [lanePeersKey, laneEpoch, fadeMs, publish]);

  // The approvals seed, per remote session: a host's Mesh Service doesn't
  // expose the window-wide GET /permission-requests to another device, only
  // each session's own (routed to its host by session id). Only sessions
  // listed as active can have a park; each is read once per lane epoch
  // (a session listed later, or waking later, is read when it appears —
  // one that wakes after the lane subscribed announces its parks live, and
  // the guards make that read a no-op).
  const seededApprovals = useRef(new Set<string>());
  const activeRemote = sessions
    .filter((s) => s.host && !s.host.self && s.activity === "active" && lanePeersKey.split(",").includes(s.host.name))
    .map((s) => `${s.host!.name}\u0001${s.id}`)
    .join("\u0000");
  useEffect(() => {
    seededApprovals.current = new Set();
  }, [lanePeersKey, laneEpoch]);
  useEffect(() => {
    if (activeRemote === "") return;
    let cancelled = false;
    // A read this run cancels before it lands is owed to the next run, and
    // so is one that failed.
    const inFlight = new Set<string>();
    const seeded = seededApprovals.current;
    const todo = activeRemote.split("\u0000").filter((entry) => !seeded.has(entry));
    for (const entry of todo) {
      seeded.add(entry);
      inFlight.add(entry);
    }
    // At most APPROVAL_SEED_CONCURRENCY at a time: one read per session,
    // and a page shares ~6 sockets per origin with everything else.
    const worker = async () => {
      for (let entry = todo.shift(); entry !== undefined && !cancelled; entry = todo.shift()) {
        const [peer, sessionId] = entry.split("\u0001");
        try {
          await peerEventsReady(peer);
          if (cancelled) return;
          const list = await router.getPermissionRequests(sessionId);
          if (cancelled) return;
          inFlight.delete(entry);
          if (mergeApprovals(folds.current, list.map((r) => ({ ...r, session_id: sessionId })))) publish();
        } catch {
          if (cancelled) return;
          inFlight.delete(entry);
          seeded.delete(entry); // the next run asks again
        }
      }
    };
    for (let i = 0; i < APPROVAL_SEED_CONCURRENCY; i++) void worker();
    return () => {
      cancelled = true;
      for (const entry of inFlight) seeded.delete(entry);
    };
  }, [activeRemote, lanePeersKey, laneEpoch, publish]);

  // Republish when the mirror itself changes — between transitions the stream
  // says nothing, so a refetch is where a cold reader's state arrives. Keyed
  // on only the fields mirrored() reads, so an unrelated list refresh
  // (a rename, a new summary) doesn't re-render every card.
  const mirrorKey = sessions
    .map((s) =>
      [s.id, s.activity, s.agent_state?.state, s.agent_state?.label, s.agent_state?.since, s.agent_state?.background].join(
        "\u0001",
      ),
    )
    .join("\u0000");
  useEffect(() => {
    publish();
  }, [mirrorKey, publish]);

  // Opening a session is the other exit from sticky done — you've seen it.
  useEffect(() => {
    if (!openSessionId) return;
    const fold = folds.current.get(openSessionId);
    if (!fold?.done) return;
    fold.done = false;
    publish();
  }, [openSessionId, publish]);

  return states;
}
