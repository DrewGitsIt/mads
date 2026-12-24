import { describe, expect, it } from "vitest";
import { fixtureFootprint } from "../demoClient";
import { isBlockItem, layoutStorage, squarify, type Rect } from "./treemap";

const EPS = 1e-6;

function overlaps(a: Rect, b: Rect): boolean {
  return (
    a.x < b.x + b.w - EPS &&
    b.x < a.x + a.w - EPS &&
    a.y < b.y + b.h - EPS &&
    b.y < a.y + a.h - EPS
  );
}

function inside(a: Rect, outer: Rect, tol = EPS): boolean {
  return (
    a.x >= outer.x - tol &&
    a.y >= outer.y - tol &&
    a.x + a.w <= outer.x + outer.w + tol &&
    a.y + a.h <= outer.y + outer.h + tol
  );
}

describe("squarify", () => {
  const values = [500, 300, 120, 80, 80, 40, 10, 5, 1].map((v, i) => ({
    v,
    k: `n${i}`,
  }));
  const rect = { x: 10, y: 20, w: 600, h: 400 };
  const out = squarify(values, rect);

  it("gives every positive value an area proportional to it, filling the rect", () => {
    expect(out).toHaveLength(values.length);
    const total = values.reduce((s, v) => s + v.v, 0);
    for (const r of out)
      expect(r.w * r.h).toBeCloseTo((r.v / total) * rect.w * rect.h, 3);
    expect(out.reduce((s, r) => s + r.w * r.h, 0)).toBeCloseTo(
      rect.w * rect.h,
      3,
    );
  });

  it("never overlaps and stays inside the rect", () => {
    for (const [i, a] of out.entries()) {
      expect(inside(a, rect)).toBe(true);
      for (const b of out.slice(i + 1)) expect(overlaps(a, b)).toBe(false);
    }
  });

  it("is stable: the same input lays out the same", () => {
    expect(squarify(values, rect)).toEqual(out);
  });

  it("drops zero values and handles an empty rect", () => {
    expect(squarify([{ v: 0 }, { v: 5 }], rect)).toHaveLength(1);
    expect(squarify([{ v: 5 }], { x: 0, y: 0, w: 0, h: 100 })).toEqual([]);
  });
});

describe("layoutStorage over the real-machine fixture", () => {
  const fp = fixtureFootprint();
  const W = 1200;
  const H = 700;
  const layout = layoutStorage(fp, W, H);

  it("draws every folder that takes disk — and no checkout, no folderless branch", () => {
    const expected = fp.repos
      .flatMap((r) => r.items.filter(isBlockItem))
      .map((i) => i.id)
      .sort();
    expect(layout.blocks.map((b) => b.item.id).sort()).toEqual(expected);
    expect(layout.blocks.some((b) => b.item.safety === "checkout")).toBe(false);
  });

  it("nests blocks inside their groups and groups inside their repos, without overlap", () => {
    const groups = new Map(layout.groups.map((g) => [g.id, g]));
    for (const b of layout.blocks)
      expect(inside(b, groups.get(b.groupId)!)).toBe(true);
    for (const g of layout.groups) {
      const repo = layout.repos.find((r) => r.repo.path === g.repo.path)!;
      // sub-pixel groups are padded to 1px
      expect(inside(g, repo, 2)).toBe(true);
    }
    for (const [i, a] of layout.blocks.entries())
      for (const b of layout.blocks.slice(i + 1))
        expect(overlaps(a, b)).toBe(false);
  });

  it("sizes repos by their folders' bytes and counts folderless branches", () => {
    const mads = layout.repos.find((r) => r.repo.name === "mads")!;
    const la = layout.repos.find((r) => r.repo.name === "learnanywhere")!;
    expect(la.bytes).toBeGreaterThan(mads.bytes);
    expect((la.w * la.h) / (mads.w * mads.h)).toBeCloseTo(
      la.bytes / mads.bytes,
      3,
    );
    expect(mads.branchOnly).toBe(
      fp.repos[0].items.filter(
        (i) => i.safety !== "checkout" && !isBlockItem(i),
      ).length,
    );
  });

  it("groups by session name, else by owner kind", () => {
    const labels = layout.groups.map((g) => g.label);
    expect(labels).toContain("Android to iOS port");
    expect(labels).toContain("Not mads");
  });

  it("labels a group only when the strip fits", () => {
    for (const g of layout.groups)
      if (g.labelled)
        expect(g.w > 90 && g.h > 40 && g.items.length > 1).toBe(true);
    expect(layout.groups.some((g) => g.labelled)).toBe(true);
  });

  it("does not depend on the order repos arrive in", () => {
    const shuffled = { ...fp, repos: [...fp.repos].reverse() };
    const again = layoutStorage(shuffled, W, H);
    expect(again.blocks.map((b) => [b.item.id, b.x, b.y, b.w, b.h])).toEqual(
      layout.blocks.map((b) => [b.item.id, b.x, b.y, b.w, b.h]),
    );
  });
});
