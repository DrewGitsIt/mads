// Selection rules for the Storage view (docs/FOOTPRINT-DESIGN.md "UI notes"):
// a block toggles alone (safe or look first); a group's label toggles its safe
// blocks only; keep and checkout are never selectable.
import type { FootprintItem } from "../../router/types";
import { isSelectable } from "../shared/safety";

export type Selection = ReadonlySet<string>;

/** Toggles one item; unselectable items leave the selection unchanged. */
export function toggleItem(sel: Selection, item: FootprintItem): Selection {
  if (!isSelectable(item)) return sel;
  const next = new Set(sel);
  if (next.has(item.id)) next.delete(item.id);
  else next.add(item.id);
  return next;
}

/** A group's label: selects all its safe items, or clears them when they're all already selected. */
export function toggleGroup(
  sel: Selection,
  items: readonly FootprintItem[],
): Selection {
  const safe = items.filter((i) => i.safety === "safe");
  if (safe.length === 0) return sel;
  const all = safe.every((i) => sel.has(i.id));
  const next = new Set(sel);
  for (const i of safe) {
    if (all) next.delete(i.id);
    else next.add(i.id);
  }
  return next;
}

/** Drops ids that no longer name a selectable item (after a rescan or a cleanup). */
export function pruneSelection(
  sel: Selection,
  byId: ReadonlyMap<string, FootprintItem>,
): Selection {
  let changed = false;
  const next = new Set<string>();
  for (const id of sel) {
    const item = byId.get(id);
    if (item && isSelectable(item)) next.add(id);
    else changed = true;
  }
  return changed ? next : sel;
}

export function itemBytes(item: FootprintItem): number {
  return Math.max(0, item.folder?.bytes ?? 0);
}
