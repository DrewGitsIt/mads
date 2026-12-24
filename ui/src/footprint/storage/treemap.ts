// Storage view layout (docs/FOOTPRINT-DESIGN.md "UI notes", mockup
// docs/mockups/footprint-visual.html "V1 · Blocks"): a nested squarified
// treemap, repo → owner group → folder, area = bytes on disk. Pure; the
// view memoizes it per (footprint, size).
import type {
  FootprintItem,
  FootprintRepo,
  Footprint,
  FootprintSafety,
} from "../../router/types";

export interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** Ordering of blocks inside a group: safe first, then look first, keep. */
const SAFETY_RANK: Record<FootprintSafety, number> = {
  safe: 0,
  review: 1,
  keep: 2,
  checkout: 3,
};

/**
 * Squarified treemap (Bruls, Huizing, van Wijk) — a port of the mockup's
 * `squarify`. Lays `list` (values `v`, already in the order to place them,
 * normally descending) into `rect`; zero/negative values are dropped. Area
 * of each output rect is proportional to its value.
 */
export function squarify<T extends { v: number }>(
  list: readonly T[],
  rect: Rect,
): (T & Rect)[] {
  const out: (T & Rect)[] = [];
  let { x, y, w, h } = rect;
  const items = list.filter((i) => i.v > 0);
  const total = items.reduce((s, i) => s + i.v, 0);
  if (!total || w <= 0 || h <= 0) return out;
  const scale = (w * h) / total;
  let rest = items.map((item) => ({ item, a: item.v * scale }));
  while (rest.length) {
    const short = Math.min(w, h);
    let row: typeof rest = [];
    let worst = Infinity;
    let sum = 0;
    let max = 0;
    let min = Infinity;
    for (const it of rest) {
      const s = sum + it.a;
      const mx = Math.max(max, it.a);
      const mn = Math.min(min, it.a);
      const ratio = Math.max(
        (short * short * mx) / (s * s),
        (s * s) / (short * short * mn),
      );
      if (ratio > worst) break;
      row = [...row, it];
      worst = ratio;
      sum = s;
      max = mx;
      min = mn;
    }
    const thick = sum / short;
    let off = 0;
    // The last row takes what's left exactly, so float error can't leave a sliver.
    const last = row.length === rest.length;
    for (const [i, it] of row.entries()) {
      const len = last && i === row.length - 1 ? short - off : it.a / thick;
      const t = last ? (w >= h ? w : h) : thick;
      out.push(
        w >= h
          ? { ...it.item, x, y: y + off, w: t, h: len }
          : { ...it.item, x: x + off, y, w: len, h: t },
      );
      off += len;
    }
    if (w >= h) {
      x += thick;
      w -= thick;
    } else {
      y += thick;
      h -= thick;
    }
    rest = rest.slice(row.length);
  }
  return out;
}

/** The owner group an item belongs to in the Storage view. */
export function groupLabel(item: FootprintItem): string {
  if (item.owner.session_name) return item.owner.session_name;
  switch (item.owner.kind) {
    case "session":
      return "Session";
    case "subagent":
      return "Subagents";
    case "task":
      return "Tasks";
    case "unknown":
      return "Not mads";
    case "none":
      return "Branches";
  }
}

/** Items drawn as blocks: folders that take disk and aren't the repo's checkout. */
export function isBlockItem(item: FootprintItem): boolean {
  return (
    item.safety !== "checkout" &&
    !!item.folder &&
    !item.folder.missing &&
    item.folder.bytes > 0
  );
}

/** Non-checkout items with no block: branches with no folder (or none measured yet). */
export function branchOnlyItems(repo: FootprintRepo): FootprintItem[] {
  return repo.items.filter((i) => i.safety !== "checkout" && !isBlockItem(i));
}

export function checkoutItem(repo: FootprintRepo): FootprintItem | undefined {
  return repo.items.find((i) => i.safety === "checkout");
}

export function artifactBytes(item: FootprintItem): number {
  return (item.artifacts ?? []).reduce((s, a) => s + a.bytes, 0);
}

export interface RepoBox extends Rect {
  repo: FootprintRepo;
  /** Bytes of the repo's blocks. */
  bytes: number;
  branchOnly: number;
}

export interface GroupBox extends Rect {
  id: string;
  repo: FootprintRepo;
  label: string;
  items: FootprintItem[];
  /** Safety of the group's first (largest, safest) block; colors its label strip. */
  lead: FootprintSafety;
  /** Whether the label strip is drawn (only when it fits). */
  labelled: boolean;
}

export interface BlockBox extends Rect {
  item: FootprintItem;
  groupId: string;
}

export interface StorageLayout {
  repos: RepoBox[];
  groups: GroupBox[];
  blocks: BlockBox[];
}

export const REPO_LABEL_H = 22;
export const GROUP_LABEL_H = 18;
export const GAP = 3;

export function groupId(repo: FootprintRepo, label: string): string {
  return `${repo.path}|${label}`;
}

/** Stable order: by value descending, then by key, so equal sizes never swap between renders. */
function byValue<T>(v: (t: T) => number, k: (t: T) => string) {
  return (a: T, b: T) =>
    v(b) - v(a) || (k(a) < k(b) ? -1 : k(a) > k(b) ? 1 : 0);
}

/** Groups of a repo's block items, largest first. */
export function repoGroups(
  repo: FootprintRepo,
): { id: string; label: string; items: FootprintItem[]; bytes: number }[] {
  const map = new Map<string, FootprintItem[]>();
  for (const item of repo.items) {
    if (!isBlockItem(item)) continue;
    const label = groupLabel(item);
    const list = map.get(label);
    if (list) list.push(item);
    else map.set(label, [item]);
  }
  return [...map]
    .map(([label, items]) => ({
      id: groupId(repo, label),
      label,
      items: items.sort(
        (a, b) =>
          SAFETY_RANK[a.safety] - SAFETY_RANK[b.safety] ||
          (b.folder?.bytes ?? 0) - (a.folder?.bytes ?? 0) ||
          (a.id < b.id ? -1 : 1),
      ),
      bytes: items.reduce((s, i) => s + (i.folder?.bytes ?? 0), 0),
    }))
    .sort(
      byValue(
        (g) => g.bytes,
        (g) => g.label,
      ),
    );
}

/** The whole Storage view's geometry for a canvas of width × height. */
export function layoutStorage(
  footprint: Footprint,
  width: number,
  height: number,
): StorageLayout {
  const out: StorageLayout = { repos: [], groups: [], blocks: [] };
  const repos = footprint.repos
    .map((repo) => {
      const groups = repoGroups(repo);
      return { repo, groups, v: groups.reduce((s, g) => s + g.bytes, 0) };
    })
    .filter((r) => r.v > 0)
    .sort(
      byValue(
        (r) => r.v,
        (r) => r.repo.path,
      ),
    );

  for (const R of squarify(repos, { x: 0, y: 0, w: width, h: height })) {
    out.repos.push({
      repo: R.repo,
      x: R.x,
      y: R.y,
      w: R.w,
      h: R.h,
      bytes: R.v,
      branchOnly: branchOnlyItems(R.repo).length,
    });
    const inner = {
      x: R.x + GAP,
      y: R.y + REPO_LABEL_H,
      w: R.w - 2 * GAP,
      h: R.h - REPO_LABEL_H - GAP,
    };
    const glist = R.groups.map((g) => ({ ...g, v: g.bytes }));
    for (const g of squarify(glist, inner)) {
      const gx = g.x + GAP / 2;
      const gy = g.y + GAP / 2;
      // A group too small to see still gets a (1px) box, so its blocks stay
      // reachable by keyboard and screen reader.
      const gw = Math.max(1, g.w - GAP);
      const gh = Math.max(1, g.h - GAP);
      const labelled = gw > 90 && gh > 40 && g.items.length > 1;
      const top = labelled ? GROUP_LABEL_H : 0;
      out.groups.push({
        id: g.id,
        repo: R.repo,
        label: g.label,
        items: g.items,
        lead: g.items[0].safety,
        labelled,
        x: gx,
        y: gy,
        w: gw,
        h: gh,
      });
      const blocks = squarify(
        g.items.map((item) => ({ item, v: item.folder?.bytes ?? 0 })),
        { x: gx, y: gy + top, w: gw, h: gh - top },
      );
      for (const b of blocks)
        out.blocks.push({
          item: b.item,
          groupId: g.id,
          x: b.x,
          y: b.y,
          w: b.w,
          h: b.h,
        });
    }
  }
  return out;
}
