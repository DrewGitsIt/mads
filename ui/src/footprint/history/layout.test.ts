import { describe, expect, it } from "vitest";
import type { Footprint, FootprintItem } from "../../router/types";
import fixture from "../fixtures/footprint.fixture.json";
import { defaultOpen, hasTree, laneOrder } from "./lanes";
import {
  assignRows,
  buildTree,
  chainOf,
  FOLDED_SHARE,
  labelText,
  layoutTree,
  maxFolderBytes,
  sequenceScale,
  swarm,
  TICK_GAP,
  timeDomain,
  timeScale,
  tipMark,
  type TreeNode,
} from "./layout";

const fp = fixture as unknown as Footprint;
const repoNamed = (name: string) => fp.repos.find((r) => r.name === name)!;
const H = 3_600_000;
const DAY = 24 * H;
const T0 = Date.parse("2026-11-01T12:00:00Z");
const iso = (t: number) => new Date(t).toISOString();

function item(
  branch: string,
  host: string,
  fork: number,
  tip: number,
  extra: Partial<FootprintItem["history"]> & {
    safety?: FootprintItem["safety"];
    bytes?: number;
    primary?: boolean;
  } = {},
): FootprintItem {
  const { safety = "safe", bytes, primary, ...hist } = extra;
  return {
    id: `/r#${branch}`,
    branch,
    tip: branch.padEnd(40, "0"),
    tip_at: iso(tip),
    moved_at: iso(tip),
    subject: `subject of ${branch}`,
    folder:
      bytes === undefined
        ? undefined
        : {
            path: `/r-${branch}`,
            bytes,
            rebuildable_bytes: 0,
            dirty: 0,
            primary,
          },
    owner: { kind: "none" },
    verdict: { kind: "in_main", checks: [], ahead: 0 },
    safety,
    history: { host, fork_at: iso(fork), ...hist },
  };
}

describe("buildTree: host chains", () => {
  it("links hosts by name; '' and unknown names are central; @before_rewrite is the old trunk", () => {
    const t = buildTree([
      item("feat", "", T0, T0 + H),
      item("sub", "feat", T0 + H, T0 + 2 * H),
      item("orphan", "no-such-branch", T0, T0 + H),
      item("old", "@before_rewrite", T0 - 40 * DAY, T0 - 39 * DAY),
      item("old-kid", "old", T0 - 39 * DAY, T0 - 38 * DAY),
    ]);
    const n = (s: string) => t.byName.get(s)!;
    expect(n("sub").host).toBe(n("feat"));
    expect(n("feat").kids).toEqual([n("sub")]);
    expect(n("orphan").host).toBeNull();
    expect(n("orphan").root).toBe("central");
    expect(n("old").root).toBe("before_rewrite");
    expect(n("old-kid").root).toBe("before_rewrite");
    expect(chainOf(n("sub")).map((x) => x.name)).toEqual(["sub", "feat"]);
  });

  it("guards cycles (and self-hosting) by falling back to central", () => {
    const t = buildTree([
      item("a", "b", T0, T0 + H),
      item("b", "c", T0, T0 + H),
      item("c", "a", T0, T0 + H),
      item("self", "self", T0, T0 + H),
    ]);
    for (const n of t.nodes) expect(chainOf(n).length).toBeLessThanOrEqual(3);
    expect(t.nodes.filter((n) => !n.host).length).toBeGreaterThanOrEqual(2);
    expect(t.byName.get("self")!.host).toBeNull();
    for (const n of t.nodes) expect(n.root).toBe("central");
  });

  it("draws the central branch's local counterpart as a dot on the main line", () => {
    const t = buildTree(
      [item("main", "", T0, T0 + H), item("feat", "main", T0, T0 + H)],
      "main",
    );
    const main = t.nodes.find((n) => n.name === "main")!;
    expect(main.onHost).toBe(true);
    expect(main.host).toBeNull();
    const rows = assignRows(t.nodes.filter((n) => !n.host));
    expect(rows.get(main)).toBe(0);
  });

  it("marks fast-forward and same-tip branches as dots on the host", () => {
    const t = buildTree([
      item("h", "", T0, T0 + H),
      item("ff", "h", T0, T0 + H, { fast_forward: true }),
      item("same", "h", T0 + H, T0 + H, { same_as: "h" }),
    ]);
    expect(t.byName.get("ff")!.onHost).toBe(true);
    expect(t.byName.get("same")!.onHost).toBe(true);
    expect(t.byName.get("h")!.onHost).toBe(false);
  });
});

describe("assignRows: DFS rows", () => {
  it("puts each subtree contiguously right under its host; dots share the host's row", () => {
    const t = buildTree([
      item("a", "", T0, T0 + 5 * H),
      item("a1", "a", T0 + H, T0 + 2 * H),
      item("a1x", "a1", T0 + H, T0 + 2 * H),
      item("a2", "a", T0 + 3 * H, T0 + 4 * H),
      item("aff", "a", T0 + 2 * H, T0 + 2 * H, { fast_forward: true }),
      item("b", "", T0 + 2 * H, T0 + 6 * H),
      item("bsame", "b", T0 + 6 * H, T0 + 6 * H, { same_as: "b" }),
    ]);
    const rows = assignRows(t.nodes.filter((n) => !n.host));
    const r = (s: string) => rows.get(t.byName.get(s)!)!;
    expect([r("a"), r("a1"), r("a1x"), r("a2"), r("b")]).toEqual([
      1, 2, 3, 4, 5,
    ]);
    expect(r("aff")).toBe(r("a"));
    expect(r("bsame")).toBe(r("b"));
  });

  it("subtrees are contiguous for the real mads tree (old branches unfolded)", () => {
    const t = buildTree(repoNamed("mads").items);
    const rows = assignRows(t.nodes.filter((n) => !n.host));
    const subtreeRows = (n: TreeNode): number[] => [
      rows.get(n)!,
      ...n.kids.flatMap(subtreeRows),
    ];
    for (const n of t.nodes) {
      if (n.onHost) continue;
      const rs = [...new Set(subtreeRows(n))].sort((a, b) => a - b);
      expect(rs[rs.length - 1] - rs[0] + 1).toBe(rs.length);
      expect(rs[0]).toBe(rows.get(n));
    }
  });
});

describe("sequenceScale", () => {
  it("spaces unique events evenly and gives events in the same minute the same x", () => {
    const s = sequenceScale(
      [T0, T0 + 20_000, T0 + DAY, T0 + 2 * DAY, T0 + 30 * DAY],
      0,
      300,
    );
    expect(s.x(T0)).toBe(0);
    expect(s.x(T0 + 20_000)).toBe(0);
    expect(s.x(T0 + DAY)).toBeCloseTo(100);
    expect(s.x(T0 + 2 * DAY)).toBeCloseTo(200);
    expect(s.x(T0 + 30 * DAY)).toBeCloseTo(300);
    expect(s.x(T0 + 16 * DAY)).toBeCloseTo(250);
    expect(s.x(T0 - 99 * DAY)).toBe(0);
  });

  it("labels ticks only where the date changes and at least TICK_GAP apart", () => {
    const ev = [0, 1, 2, 3, 30, 31, 60].map((h) => T0 + h * H);
    const s = sequenceScale(ev, 0, 600);
    const xs = s.ticks.map((t) => t.x);
    for (let i = 1; i < xs.length; i++)
      expect(xs[i] - xs[i - 1]).toBeGreaterThanOrEqual(TICK_GAP);
    expect(new Set(s.ticks.map((t) => t.label)).size).toBe(s.ticks.length);
    expect(s.ticks.length).toBe(3);
  });

  it("weights shrink a slot", () => {
    const s = sequenceScale(
      [T0, { t: T0 + H, w: 0.2 }, { t: T0 + 2 * H, w: 0.2 }, T0 + 3 * H],
      0,
      100,
    );
    // gaps: (1+.2)/2, .2, (.2+1)/2 = .6, .2, .6 → total 1.4
    expect(s.x(T0 + H)).toBeCloseTo((0.6 / 1.4) * 100);
    expect(s.x(T0 + 2 * H)).toBeCloseTo((0.8 / 1.4) * 100);
  });
});

describe("time axis", () => {
  const now = Date.parse("2026-11-09T07:00:00Z");
  it("clamps the domain to 8 weeks back and ≥ 2 weeks long", () => {
    const [d0, d1] = timeDomain([now - 400 * DAY, now - DAY], now);
    expect(d0).toBe(now - 56 * DAY);
    expect(d1).toBeGreaterThan(now);
    const [s0] = timeDomain([now - 2 * H], now);
    expect(s0).toBe(now - 14 * DAY);
  });

  it("clamps times outside the domain and ticks weekly", () => {
    const s = timeScale([now - 56 * DAY, now], 100, 900);
    expect(s.x(now - 400 * DAY)).toBe(100);
    expect(s.x(now + 9 * DAY)).toBe(900);
    expect(s.ticks.length).toBeGreaterThanOrEqual(7);
    for (let i = 1; i < s.ticks.length; i++)
      expect(Math.round((s.ticks[i].t - s.ticks[i - 1].t) / DAY)).toBe(7);
  });

  it("reports the year when main's start is clipped", () => {
    const L = layoutTree(
      repoNamed("goose-trace"),
      buildTree(repoNamed("goose-trace").items),
      { axis: "time", oldOpen: false, width: 1000, now, maxBytes: 1 },
    );
    expect(L.clippedYear).toBe(2024);
  });
});

describe("layoutTree on the fixture", () => {
  const now = Date.parse(fp.scanned_at);
  const maxBytes = maxFolderBytes(fp);
  const mads = repoNamed("mads");

  it("folds the pre-rewrite subtree into row 1 by default", () => {
    const tree = buildTree(mads.items);
    const L = layoutTree(mads, tree, {
      axis: "sequence",
      oldOpen: false,
      width: 1200,
      now,
      maxBytes,
    });
    expect(L.folded).toBe(true);
    expect(L.oldNodes.length).toBe(95);
    expect(L.foldedTips.length).toBe(95);
    expect(L.order.every((n) => n.root === "central")).toBe(true);
    expect(Math.min(...[...L.rows.values()])).toBe(0);
    for (const n of L.order)
      if (!n.onHost) expect(L.rows.get(n)).toBeGreaterThanOrEqual(2);
    // The folded row takes at most about FOLDED_SHARE of the axis.
    const span = L.width - L.left - L.right;
    expect(
      Math.max(...L.foldedTips.map((t) => t.x)) - L.left,
    ).toBeLessThanOrEqual(span * (FOLDED_SHARE + 0.05));
    const open = layoutTree(mads, tree, {
      axis: "sequence",
      oldOpen: true,
      width: 1200,
      now,
      maxBytes,
    });
    expect(open.folded).toBe(false);
    expect(open.order.length).toBe(mads.items.length);
    expect(open.nRows).toBeGreaterThan(L.nRows);
  });

  it("lays out mads in under 30 ms", () => {
    const t0 = performance.now();
    const tree = buildTree(mads.items);
    layoutTree(mads, tree, {
      axis: "sequence",
      oldOpen: true,
      width: 1200,
      now,
      maxBytes,
    });
    layoutTree(mads, tree, {
      axis: "time",
      oldOpen: false,
      width: 1200,
      now,
      maxBytes,
    });
    expect(performance.now() - t0).toBeLessThan(30);
  });

  it("never lets a same-tip dot cover its host's tip", () => {
    const la = repoNamed("learnanywhere");
    const L = layoutTree(la, buildTree(la.items), {
      axis: "sequence",
      oldOpen: false,
      width: 1200,
      now,
      maxBytes,
    });
    const host = [...L.tips.entries()].find(([n]) => n.name === "ios-port")![1];
    const dot = [...L.tips.entries()].find(
      ([n]) => n.name === "worktree-agent-a8cd28ca04ffbd221",
    )![1];
    expect(dot.y).toBe(host.y);
    expect(Math.abs(dot.x - host.x)).toBeGreaterThan(4);
    expect(dot.x).toBeLessThanOrEqual(1200);
  });
});

describe("labels and marks", () => {
  it("labels hosts with ≥3 kids, the checkout (⌂) and picked branches only", () => {
    const t = buildTree([
      item("host", "", T0, T0 + 9 * H),
      item("k1", "host", T0, T0 + H),
      item("k2", "host", T0, T0 + H),
      item("k3", "host", T0, T0 + H),
      item("co", "", T0, T0 + H, {
        safety: "checkout",
        bytes: 9e9,
        primary: true,
      }),
      item("plain", "", T0, T0 + H),
    ]);
    const n = (s: string) => t.byName.get(s)!;
    expect(labelText(n("host"), false)).toBe("host · 3");
    expect(labelText(n("co"), false)).toBe("⌂ co");
    expect(labelText(n("plain"), false)).toBeNull();
    expect(labelText(n("plain"), true)).toBe("plain");
  });

  it("sizes tips by folder bytes; rings for no folder; checkout never sized", () => {
    expect(tipMark(item("x", "", T0, T0), 100)).toEqual({
      r: 3,
      filled: false,
      home: false,
    });
    expect(tipMark(item("x", "", T0, T0, { bytes: 100 }), 100).r).toBe(11);
    expect(tipMark(item("x", "", T0, T0, { bytes: 25 }), 100).r).toBeCloseTo(
      5.5,
    );
    expect(tipMark(item("x", "", T0, T0, { bytes: 1 }), 100).r).toBe(3.5);
    expect(
      tipMark(
        item("x", "", T0, T0, {
          bytes: 9e12,
          primary: true,
          safety: "checkout",
        }),
        100,
      ),
    ).toEqual({ r: 4.5, filled: false, home: true });
  });

  it("swarm keeps circles apart when it can", () => {
    const out = swarm(
      [0, 1, 2].map((k) => ({ key: k, x: 50, r: 3 })),
      10,
      20,
    );
    for (let i = 0; i < out.length; i++)
      for (let j = i + 1; j < out.length; j++)
        expect(
          Math.hypot(out[i].x - out[j].x, out[i].y - out[j].y),
        ).toBeGreaterThanOrEqual(6);
  });
});

describe("lanes", () => {
  it("orders lanes by bytes then item count and opens the busiest real tree", () => {
    const order = laneOrder(fp.repos).map((r) => r.name);
    expect(order[0]).toBe("learnanywhere");
    expect(order.at(-1)).toBe("murphy-agent");
    expect(defaultOpen(fp.repos)).toBe(repoNamed("mads").path);
    expect(hasTree(repoNamed("signal-twin"))).toBe(false);
    expect(hasTree(repoNamed("learnanywhere"))).toBe(true);
  });
});
