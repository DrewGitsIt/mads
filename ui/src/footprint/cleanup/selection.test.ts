import { describe, expect, it } from "vitest";
import type { FootprintItem, FootprintSafety } from "../../router/types";
import { pruneSelection, toggleGroup, toggleItem } from "./selection";

function item(id: string, safety: FootprintSafety): FootprintItem {
  return {
    id,
    branch: id,
    tip: "t",
    tip_at: "2026-11-01T00:00:00Z",
    moved_at: "2026-11-01T00:00:00Z",
    subject: id,
    owner: { kind: "unknown" },
    verdict: { kind: "in_main", checks: [], ahead: 0 },
    safety,
    history: { host: "", fork_at: "2026-11-01T00:00:00Z" },
  };
}

const safe1 = item("r#s1", "safe");
const safe2 = item("r#s2", "safe");
const review = item("r#rv", "review");
const keep = item("r#k", "keep");
const checkout = item("r#main", "checkout");

describe("selection rules", () => {
  it("a block toggles alone; safe and look-first are selectable", () => {
    let sel = toggleItem(new Set(), safe1);
    sel = toggleItem(sel, review);
    expect([...sel].sort()).toEqual(["r#rv", "r#s1"]);
    expect([...toggleItem(sel, safe1)]).toEqual(["r#rv"]);
  });

  it("keep and checkout are never selectable", () => {
    const sel = new Set<string>();
    expect(toggleItem(sel, keep)).toBe(sel);
    expect(toggleItem(sel, checkout)).toBe(sel);
  });

  it("a group's label selects only its safe items, then clears them", () => {
    const group = [safe1, review, keep, safe2];
    const on = toggleGroup(new Set(), group);
    expect([...on].sort()).toEqual(["r#s1", "r#s2"]);
    const withReview = toggleItem(on, review);
    expect([...toggleGroup(withReview, group)]).toEqual(["r#rv"]);
  });

  it("a group with no safe items changes nothing", () => {
    const sel = new Set(["x"]);
    expect(toggleGroup(sel, [review, keep])).toBe(sel);
  });

  it("drops items that vanished or became unselectable after a rescan", () => {
    const sel = new Set(["r#s1", "r#k", "gone"]);
    const byId = new Map([safe1, keep].map((i) => [i.id, i]));
    expect([...pruneSelection(sel, byId)]).toEqual(["r#s1"]);
    const clean = new Set(["r#s1"]);
    expect(pruneSelection(clean, byId)).toBe(clean);
  });
});
