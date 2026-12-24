// Pure layout for the History (ancestry) view — docs/FOOTPRINT-DESIGN.md
// "History (ancestry) algorithm" and docs/mockups/footprint-ancestry.html.
// No React, no DOM: everything here is unit-tested and memoized by the view.
import {
  FOOTPRINT_HOST_BEFORE_REWRITE,
  FOOTPRINT_HOST_CENTRAL,
} from "../../router/types";
import type {
  Footprint,
  FootprintItem,
  FootprintRepo,
} from "../../router/types";

export type Axis = "sequence" | "time";
/** What a host chain ends at: today's central branch, or main before the rewrite. */
export type Root = "central" | "before_rewrite";

export interface TreeNode {
  name: string;
  item: FootprintItem;
  /** The branch it lives on; null = it hangs off a trunk (see `top`). */
  host: TreeNode | null;
  /** Trunk this node hangs off when `host` is null. */
  top: Root;
  /** Trunk the whole host chain ends at. */
  root: Root;
  kids: TreeNode[];
  /** Fast-forwarded or same tip as its host: a dot on the host's line. */
  onHost: boolean;
  fork: number;
  tip: number;
  rejoin?: number;
}

export interface Tree {
  nodes: TreeNode[];
  byName: Map<string, TreeNode>;
}

const MINUTE = 60_000;
const DAY = 86_400_000;
const WEEK = 7 * DAY;

function parseTime(iso: string | undefined, fallback: number): number {
  if (!iso) return fallback;
  const t = Date.parse(iso);
  return Number.isFinite(t) ? t : fallback;
}

const byFork = (a: TreeNode, b: TreeNode) =>
  a.fork - b.fork || a.tip - b.tip || a.name.localeCompare(b.name);

export function isCheckout(item: FootprintItem): boolean {
  return item.safety === "checkout" || !!item.folder?.primary;
}

/**
 * Resolve every item's host chain. Unknown host names (and a branch naming
 * itself) are treated as central; cycles are cut at the edge that closes them
 * (that node falls back to central, as the scanner does).
 *
 * `centralLocal` is the central branch's local counterpart ("main"). It is
 * only an item when it's checked out in the main folder, and it *is* the main
 * line, so it's drawn as a dot on row 0 rather than as a branch of its own.
 */
export function buildTree(items: FootprintItem[], centralLocal?: string): Tree {
  const nodes: TreeNode[] = items.map((item) => {
    const tip = parseTime(item.tip_at, 0);
    const fork = parseTime(item.history.fork_at, tip);
    const rejoin = item.history.rejoin_at
      ? parseTime(item.history.rejoin_at, Number.NaN)
      : undefined;
    return {
      name: item.branch,
      item,
      host: null,
      top:
        item.history.host === FOOTPRINT_HOST_BEFORE_REWRITE
          ? "before_rewrite"
          : "central",
      root: "central",
      kids: [],
      onHost:
        !!item.history.fast_forward ||
        !!item.history.same_as ||
        item.branch === centralLocal,
      fork,
      tip,
      rejoin:
        rejoin !== undefined && Number.isFinite(rejoin) ? rejoin : undefined,
    };
  });
  const byName = new Map(nodes.map((n) => [n.name, n]));
  for (const n of nodes) {
    const h = n.item.history.host;
    if (n.name === centralLocal) continue;
    if (h === FOOTPRINT_HOST_CENTRAL || h === FOOTPRINT_HOST_BEFORE_REWRITE)
      continue;
    const host = byName.get(h);
    if (host && host !== n) n.host = host;
  }
  // Cut cycles: walk each chain; the node whose host was already seen loses it.
  for (const n of nodes) {
    const seen = new Set<TreeNode>([n]);
    let x = n;
    while (x.host) {
      if (seen.has(x.host)) {
        x.host = null;
        x.top = "central";
        break;
      }
      seen.add(x.host);
      x = x.host;
    }
  }
  for (const n of nodes) n.host?.kids.push(n);
  for (const n of nodes) {
    n.kids.sort(byFork);
    let x = n;
    while (x.host) x = x.host;
    n.root = x.top;
  }
  return { nodes, byName };
}

/** The node, its host, its host's host … (nodes only; the trunk is `node.root`). */
export function chainOf(n: TreeNode): TreeNode[] {
  const out: TreeNode[] = [];
  for (let x: TreeNode | null = n; x; x = x.host) out.push(x);
  return out;
}

// ---------------------------------------------------------------------------
// X scales
// ---------------------------------------------------------------------------

export interface Tick {
  t: number;
  x: number;
  label: string;
}

export interface XScale {
  axis: Axis;
  x: (t: number) => number;
  ticks: Tick[];
}

export const shortDate = (t: number) =>
  new Date(t).toLocaleString(undefined, { month: "short", day: "numeric" });
const dayKey = (t: number) => {
  const d = new Date(t);
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
};

/** Minimum gap between two sequence tick labels, px. */
export const TICK_GAP = 50;

/** A sequence-axis event with a slot weight (1 = a full slot). */
export interface SeqEvent {
  t: number;
  w: number;
}

/** Slot weight of a folded old-branch tip: the folded row stays ordered but compact. */
export const FOLDED_SLOT = 0.2;
/** …and the folded row never takes more than this share of the Sequence axis. */
export const FOLDED_SHARE = 0.35;

/**
 * Sequence axis: unique event times (to the minute) spaced evenly across
 * [x0, x1] — evenly by slot weight, so plain numbers are one full slot each
 * and weighted events (folded tips) take a fraction. Times between two events
 * interpolate; outside, they clamp. Ticks only where the date changes, never
 * closer than TICK_GAP.
 */
export function sequenceScale(
  events: (number | SeqEvent)[],
  x0: number,
  x1: number,
): XScale {
  const weight = new Map<number, number>();
  for (const e of events) {
    const { t, w } = typeof e === "number" ? { t: e, w: 1 } : e;
    if (!Number.isFinite(t)) continue;
    const k = Math.round(t / MINUTE);
    weight.set(k, Math.max(weight.get(k) ?? 0, w));
  }
  const keys = [...weight.keys()].sort((a, b) => a - b);
  const n = keys.length;
  const pos: number[] = [];
  let acc = 0;
  keys.forEach((k, i) => {
    if (i > 0) acc += (weight.get(keys[i - 1])! + weight.get(k)!) / 2;
    pos.push(acc);
  });
  const unit = acc > 0 ? (x1 - x0) / acc : 0;
  const x = (t: number) => {
    if (n === 0) return x0;
    const k = Math.round(t / MINUTE);
    if (k <= keys[0]) return x0;
    if (k >= keys[n - 1]) return x0 + pos[n - 1] * unit;
    let lo = 0;
    let hi = n - 1;
    while (hi - lo > 1) {
      const mid = (lo + hi) >> 1;
      if (keys[mid] <= k) lo = mid;
      else hi = mid;
    }
    const frac = keys[lo] === k ? 0 : (k - keys[lo]) / (keys[hi] - keys[lo]);
    return x0 + (pos[lo] + frac * (pos[hi] - pos[lo])) * unit;
  };
  const ticks: Tick[] = [];
  let lastX = -Infinity;
  let lastDay = "";
  keys.forEach((k, i) => {
    const t = k * MINUTE;
    const px = x0 + pos[i] * unit;
    const d = dayKey(t);
    if (d !== lastDay && px - lastX >= TICK_GAP) {
      ticks.push({ t, x: px, label: shortDate(t) });
      lastDay = d;
      lastX = px;
    }
  });
  return { axis: "sequence", x, ticks };
}

/** Longest stretch the Time axis shows; older events clamp to its left edge. */
export const TIME_WINDOW = 8 * WEEK;
/** Shortest stretch, so a repo with one busy afternoon still has weekly ticks. */
export const TIME_MIN_SPAN = 2 * WEEK;

/** [start, end] for the Time axis: earliest event, but no more than 8 weeks back; ends just after now. */
export function timeDomain(events: number[], now: number): [number, number] {
  const finite = events.filter(Number.isFinite);
  const end = Math.max(now, ...finite);
  const lo = finite.length ? Math.min(...finite) : end;
  const start = Math.min(Math.max(lo, end - TIME_WINDOW), end - TIME_MIN_SPAN);
  return [start, end + DAY / 2];
}

/** Time axis: linear, clamped to the domain, ticks every Monday. */
export function timeScale(
  domain: [number, number],
  x0: number,
  x1: number,
): XScale {
  const [d0, d1] = domain;
  const x = (t: number) =>
    x0 +
    ((Math.max(d0, Math.min(d1, t)) - d0) / Math.max(1, d1 - d0)) * (x1 - x0);
  const ticks: Tick[] = [];
  const first = new Date(d0);
  first.setHours(0, 0, 0, 0);
  first.setDate(first.getDate() + ((8 - first.getDay()) % 7));
  for (const d = first; +d <= d1; d.setDate(d.getDate() + 7)) {
    if (+d < d0) continue;
    ticks.push({ t: +d, x: x(+d), label: shortDate(+d) });
  }
  return { axis: "time", x, ticks };
}

/** Every event time in a footprint (for the shared Time domain of all lanes). */
export function footprintEvents(fp: Footprint): number[] {
  const out: number[] = [];
  for (const r of fp.repos)
    for (const it of r.items) {
      out.push(
        parseTime(it.tip_at, Number.NaN),
        parseTime(it.history.fork_at, Number.NaN),
      );
      if (it.history.rejoin_at)
        out.push(parseTime(it.history.rejoin_at, Number.NaN));
    }
  return out.filter(Number.isFinite);
}

// ---------------------------------------------------------------------------
// Tip markers
// ---------------------------------------------------------------------------

export interface TipMark {
  r: number;
  /** Filled = has a measured folder (area ∝ bytes); else a ring. */
  filled: boolean;
  /** The repo's own checkout: small ring with ⌂, never sized. */
  home: boolean;
}

export const TIP_MAX_R = 11;
export const TIP_MIN_R = 3.5;

/** Largest non-checkout folder in the footprint: the reference for tip area. */
export function maxFolderBytes(fp: Footprint): number {
  let m = 1;
  for (const r of fp.repos)
    for (const it of r.items)
      if (it.folder && !isCheckout(it) && it.folder.bytes > m)
        m = it.folder.bytes;
  return m;
}

export function hasFolder(item: FootprintItem): boolean {
  return !!item.folder && !item.folder.missing && item.folder.bytes !== 0;
}

export function tipMark(
  item: FootprintItem,
  maxBytes: number,
  maxR = TIP_MAX_R,
): TipMark {
  if (isCheckout(item)) return { r: 4.5, filled: false, home: true };
  if (!hasFolder(item)) return { r: 3, filled: false, home: false };
  const b = item.folder!.bytes;
  if (b < 0) return { r: TIP_MIN_R, filled: true, home: false };
  return {
    r: Math.min(
      maxR,
      Math.max(TIP_MIN_R, Math.sqrt(b / Math.max(1, maxBytes)) * maxR),
    ),
    filled: true,
    home: false,
  };
}

// ---------------------------------------------------------------------------
// Rows
// ---------------------------------------------------------------------------

/**
 * DFS from the roots (sorted by fork time): every branch that isn't a dot on
 * its host gets the next free row, so a host's whole subtree sits directly
 * under it, contiguous. Dots (fast-forward / same tip) share the host's row.
 * Roots hang off row 0 (both trunks share it). `firstRow` is 2 when the
 * pre-rewrite subtree is folded into row 1.
 */
export function assignRows(
  roots: TreeNode[],
  firstRow = 1,
): Map<TreeNode, number> {
  const rows = new Map<TreeNode, number>();
  let next = firstRow;
  const place = (n: TreeNode, hostRow: number) => {
    const row = n.onHost ? hostRow : next++;
    rows.set(n, row);
    for (const k of n.kids) place(k, row);
  };
  for (const r of [...roots].sort(byFork)) place(r, 0);
  return rows;
}

/** Label shown above a branch's line start, or null: hosts with ≥3 kids, the checkout (⌂), picked branches. */
export function labelText(n: TreeNode, picked: boolean): string | null {
  const host = n.kids.length >= 3;
  const home = isCheckout(n.item);
  if (!host && !home && !picked) return null;
  return `${home ? "⌂ " : ""}${n.name}${host ? ` · ${n.kids.length}` : ""}`;
}

export interface FoldedTip {
  node: TreeNode;
  x: number;
  y: number;
  mark: TipMark;
}

export interface TreeLayout {
  axis: Axis;
  width: number;
  /** Left gutter (trunk labels, fold toggle) and right padding. */
  left: number;
  right: number;
  top: number;
  rowH: number;
  nRows: number;
  height: number;
  /** Y of the tick labels. */
  axisY: number;
  scale: XScale;
  rows: Map<TreeNode, number>;
  /** Visible nodes in draw order (DFS, hosts before their kids). */
  order: TreeNode[];
  /** Pre-rewrite subtree. */
  oldNodes: TreeNode[];
  folded: boolean;
  foldedTips: FoldedTip[];
  marks: Map<TreeNode, TipMark>;
  /** Tip centre of every visible node; dots on a host line are nudged right so they never cover a tip. */
  tips: Map<TreeNode, { x: number; y: number }>;
  mainStart: number;
  beforeRewrite?: { start: number; end: number };
  /** Year of main's first commit when the Time axis clips it. */
  clippedYear?: number;
  y: (row: number) => number;
}

export interface LayoutOptions {
  axis: Axis;
  /** Pre-rewrite subtree unfolded. */
  oldOpen: boolean;
  width: number;
  /** Shared Time domain (all lanes line up); computed from this repo if absent. */
  domain?: [number, number];
  now: number;
  maxBytes: number;
}

export const GUTTER = 160;
export const RIGHT_PAD = 24;
export const TOP = 34;
export const ROW_MIN = 14;
export const ROW_MAX = 22;
const FOLDED_MAX_R = 6;

export function layoutTree(
  repo: FootprintRepo,
  tree: Tree,
  opts: LayoutOptions,
): TreeLayout {
  const { nodes } = tree;
  const br = repo.history.before_rewrite;
  const beforeRewrite = br
    ? {
        start: parseTime(br.start, Number.NaN),
        end: parseTime(br.end, Number.NaN),
      }
    : undefined;
  const mainStart = parseTime(repo.history.main_start, Number.NaN);
  const oldNodes = nodes.filter((n) => n.root === "before_rewrite");
  const folded = !!beforeRewrite && !opts.oldOpen && oldNodes.length > 0;
  const visible = folded
    ? nodes.filter((n) => n.root !== "before_rewrite")
    : nodes;

  const left = GUTTER;
  const right = RIGHT_PAD;
  const x0 = left;
  const x1 = Math.max(left + 40, opts.width - right);

  let scale: XScale;
  let clippedYear: number | undefined;
  if (opts.axis === "sequence") {
    const ev: (number | SeqEvent)[] = [];
    for (const n of visible) {
      ev.push(n.fork, n.tip);
      if (n.rejoin !== undefined) ev.push(n.rejoin);
    }
    // Folded old branches only contribute their tips, as fractional slots.
    if (beforeRewrite) ev.push(beforeRewrite.end);
    ev.push(mainStart);
    if (folded) {
      const liveSlots = new Set(
        ev.map((e) => Math.round((e as number) / MINUTE)),
      ).size;
      const w = Math.min(
        FOLDED_SLOT,
        ((FOLDED_SHARE / (1 - FOLDED_SHARE)) * Math.max(1, liveSlots - 1)) /
          oldNodes.length,
      );
      for (const n of oldNodes) ev.push({ t: n.tip, w });
    }
    scale = sequenceScale(ev, x0, x1);
  } else {
    const ev: number[] = [];
    for (const n of nodes)
      ev.push(n.fork, n.tip, ...(n.rejoin !== undefined ? [n.rejoin] : []));
    if (beforeRewrite) ev.push(beforeRewrite.end);
    const domain = opts.domain ?? timeDomain(ev, opts.now);
    scale = timeScale(domain, x0, x1);
    if (Number.isFinite(mainStart) && mainStart < domain[0])
      clippedYear = new Date(mainStart).getFullYear();
  }

  const roots = visible.filter((n) => !n.host);
  const rows = assignRows(roots, folded ? 2 : 1);
  let maxRow = folded ? 1 : 0;
  for (const r of rows.values()) if (r > maxRow) maxRow = r;
  const nRows = maxRow + 1;
  const rowH = Math.max(ROW_MIN, Math.min(ROW_MAX, 560 / nRows));
  const top = TOP;
  const y = (row: number) => top + row * rowH;
  const axisY = y(maxRow) + 30;
  const height = axisY + 8;

  const order: TreeNode[] = [];
  const walk = (n: TreeNode) => {
    order.push(n);
    n.kids.forEach(walk);
  };
  [...roots].sort(byFork).forEach(walk);

  const marks = new Map<TreeNode, TipMark>();
  for (const n of nodes) marks.set(n, tipMark(n.item, opts.maxBytes));

  const tips = placeTips(order, rows, marks, scale.x, y, x1 + right - 2);

  const foldedTips: FoldedTip[] = [];
  if (folded) {
    const yb = y(1);
    const placed = swarm(
      oldNodes.map((n) => ({
        key: n,
        x: scale.x(n.tip),
        r: Math.min(FOLDED_MAX_R, marks.get(n)!.r),
      })),
      yb,
      rowH * 0.9,
    );
    for (const p of placed)
      foldedTips.push({
        node: p.key,
        x: p.x,
        y: p.y,
        mark: { ...marks.get(p.key)!, r: p.r },
      });
  }

  return {
    axis: opts.axis,
    width: opts.width,
    left,
    right,
    top,
    rowH,
    nRows,
    height,
    axisY,
    scale,
    rows,
    order,
    oldNodes,
    folded,
    foldedTips,
    marks,
    tips,
    mainStart,
    beforeRewrite,
    clippedYear,
    y,
  };
}

/**
 * Tip centres. A branch's own tip sits at (tip, its row); a dot sits on its
 * host's row. Dots are placed after the row's own tips, left to right, and
 * pushed right past anything they would overlap (a same-tip branch would
 * otherwise hide its host's tip exactly).
 */
export function placeTips(
  order: TreeNode[],
  rows: Map<TreeNode, number>,
  marks: Map<TreeNode, TipMark>,
  x: (t: number) => number,
  y: (row: number) => number,
  maxX = Infinity,
): Map<TreeNode, { x: number; y: number }> {
  const out = new Map<TreeNode, { x: number; y: number }>();
  const onRow = new Map<number, { x: number; r: number }[]>();
  const rowOfTip = (n: TreeNode) =>
    n.onHost ? (n.host ? (rows.get(n.host) ?? 0) : 0) : (rows.get(n) ?? 0);
  const put = (row: number, px: number, r: number) => {
    const list = onRow.get(row) ?? [];
    list.push({ x: px, r });
    onRow.set(row, list);
  };
  for (const n of order)
    if (!n.onHost) {
      const px = x(n.tip);
      out.set(n, { x: px, y: y(rowOfTip(n)) });
      put(rowOfTip(n), px, marks.get(n)?.r ?? 3);
    }
  const dots = order
    .filter((n) => n.onHost)
    .sort((a, b) => x(a.tip) - x(b.tip) || a.name.localeCompare(b.name));
  for (const n of dots) {
    const row = rowOfTip(n);
    const r = marks.get(n)?.r ?? 3;
    const list = onRow.get(row) ?? [];
    // Nudge right past overlaps; if that leaves the plot, nudge left instead.
    const nudge = (dir: 1 | -1) => {
      let px = x(n.tip);
      for (let guard = 0; guard <= list.length; guard++) {
        const hit = list.find((p) => Math.abs(p.x - px) < p.r + r + 1);
        if (!hit) break;
        px = hit.x + dir * (hit.r + r + 1.5);
      }
      return px;
    };
    let px = nudge(1);
    if (px + r > maxX) px = nudge(-1);
    out.set(n, { x: px, y: y(row) });
    put(row, px, r);
  }
  return out;
}

/** Row a node's host line sits on (0 = the trunks). */
export function hostRowOf(layout: TreeLayout, n: TreeNode): number {
  return n.host ? (layout.rows.get(n.host) ?? 0) : 0;
}

// ---------------------------------------------------------------------------
// Swarm placement (folded old-branch row, folded lanes)
// ---------------------------------------------------------------------------

export interface SwarmIn<K> {
  key: K;
  x: number;
  r: number;
}
export interface SwarmOut<K> extends SwarmIn<K> {
  y: number;
}

/**
 * Biggest first; each circle takes the nearest vertical offset from the
 * centre line (alternating up/down) that doesn't overlap a placed one, within
 * ±maxOffset. If nothing fits it overlaps at the centre line.
 */
export function swarm<K>(
  input: SwarmIn<K>[],
  cy: number,
  maxOffset: number,
  gap = 1,
): SwarmOut<K>[] {
  const sorted = [...input].sort((a, b) => b.r - a.r || a.x - b.x);
  const placed: SwarmOut<K>[] = [];
  const step = 2;
  for (const c of sorted) {
    let y = cy;
    for (let k = 0; ; k++) {
      const off = Math.ceil(k / 2) * step * (k % 2 ? -1 : 1);
      if (Math.abs(off) > maxOffset) {
        y = cy;
        break;
      }
      const yy = cy + off;
      if (
        !placed.some(
          (p) => (p.x - c.x) ** 2 + (p.y - yy) ** 2 < (p.r + c.r + gap) ** 2,
        )
      ) {
        y = yy;
        break;
      }
    }
    placed.push({ ...c, y });
  }
  return placed;
}
