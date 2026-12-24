// A FakeRouterClient whose Footprint cleanup behaves like the Router's —
// plans from the snapshot, removes what it did — so the demo page and the
// surface tests can walk the whole flow against the real-machine fixture.
import { FakeRouterClient } from "../router/fixtures";
import type {
  Footprint,
  FootprintArchived,
  FootprintCleanupPlan,
  FootprintCleanupRequest,
  FootprintCleanupResult,
  FootprintCleanupStep,
  FootprintItem,
  FootprintSkip,
} from "../router/types";
import fixture from "./fixtures/footprint.fixture.json";
import { fixturePlan, fixtureReceipts } from "./overview/fixtures";
import { artifactBytes } from "./storage/treemap";

export function fixtureFootprint(): Footprint {
  return structuredClone(fixture) as Footprint;
}

function planFor(
  fp: Footprint,
  req: FootprintCleanupRequest,
): FootprintCleanupPlan {
  const actions: FootprintCleanupStep[] = [];
  const skipped: FootprintSkip[] = [];
  const repos = new Set<string>();
  let discards = 0;
  for (const id of req.items) {
    const repo = fp.repos.find((r) => r.items.some((i) => i.id === id));
    const item = repo?.items.find((i) => i.id === id);
    if (!repo || !item) {
      skipped.push({ id, reason: "no longer there" });
      continue;
    }
    const step = (
      bytes: number,
      extra: Partial<FootprintCleanupStep> = {},
    ): FootprintCleanupStep => ({
      id,
      repo: repo.path,
      branch: item.branch,
      folder: item.folder?.path,
      bytes,
      safety: item.safety,
      ...extra,
    });
    if (req.mode === "remove") {
      if (item.safety !== "safe" && item.safety !== "review") {
        skipped.push({
          id,
          reason:
            item.safety === "keep"
              ? "it has work to keep"
              : "it's the checked-out branch",
        });
        continue;
      }
      if (item.safety === "review" && !req.confirm_review) {
        skipped.push({ id, reason: "needs a look first" });
        continue;
      }
      if (item.safety === "review") discards += Math.max(1, item.verdict.ahead);
      actions.push(
        step(Math.max(0, item.folder?.bytes ?? 0), {
          archive_ref: `refs/mads/archive/2026-11-09/${item.branch}`,
        }),
      );
    } else if (req.mode === "clear_artifacts") {
      if (!artifactBytes(item)) {
        skipped.push({ id, reason: "no test output" });
        continue;
      }
      actions.push(
        step(artifactBytes(item), {
          paths: (item.artifacts ?? []).map((a) => a.path),
        }),
      );
    } else {
      if (!item.folder?.rebuildable_bytes || item.folder.primary) {
        skipped.push({ id, reason: "nothing to rebuild" });
        continue;
      }
      actions.push(
        step(item.folder.rebuildable_bytes, { paths: ["node_modules/"] }),
      );
    }
    repos.add(repo.path);
  }
  return {
    mode: req.mode,
    actions,
    skipped,
    bytes: actions.reduce((s, a) => s + a.bytes, 0),
    folders: actions.filter((a) => a.folder).length,
    branches: req.mode === "remove" ? actions.length : 0,
    discards,
    repos: repos.size,
  };
}

function retotal(fp: Footprint) {
  const z = () => ({ bytes: 0, items: 0, folders: 0 });
  const totals = { safe: z(), review: z(), keep: z(), checkout: z() };
  for (const r of fp.repos)
    for (const i of r.items) {
      const t = totals[i.safety];
      t.items++;
      if (i.folder) {
        t.folders++;
        t.bytes += Math.max(0, i.folder.bytes);
      }
    }
  fp.totals = totals;
}

export class FootprintDemoClient extends FakeRouterClient {
  constructor(fp: Footprint = fixtureFootprint()) {
    super();
    this.footprint = fp;
    this.footprintPlan = fixturePlan();
    this.footprintReceipts = fixtureReceipts();
  }

  /** The overview's Clean up: a plan work's members are not in the storage fixture, so the work leaves the plan and becomes a receipt. */
  private cleanWork(
    req: FootprintCleanupRequest,
  ): FootprintCleanupResult | null {
    const bag = this.footprintPlan.bags.find(
      (b) =>
        b.tier === "card" &&
        b.members.length > 0 &&
        b.members.every((m) => req.items.includes(m)),
    );
    if (!bag || req.mode !== "remove") return null;
    const refs = bag.members.map(
      (m) => `refs/mads/archive/2026-12-20/${m.slice(m.lastIndexOf("#") + 1)}`,
    );
    const name = (bag as { name?: string }).name ?? bag.key;
    this.footprintPlan.bags = this.footprintPlan.bags.filter((b) => b !== bag);
    this.footprintReceipts.unshift({
      id:
        this.footprintReceipts.reduce((n, r) => Math.max(n, r.id ?? 0), 0) + 1,
      repo: bag.repo,
      bag_key: bag.key,
      name,
      session_name: bag.owner.session_name ?? "",
      kind: "removed",
      bytes: bag.bytes,
      cleaned_at: new Date().toISOString(),
      archive_refs: refs,
      undoable_until: new Date(
        Date.now() + 30 * 24 * 60 * 60 * 1000,
      ).toISOString(),
    });
    return {
      done: bag.members.map((m, i) => ({
        id: m,
        repo: bag.repo,
        branch: m.slice(m.lastIndexOf("#") + 1),
        bytes: i === 0 ? bag.bytes : 0,
        archive_ref: refs[i],
        safety: "review" as const,
      })),
      skipped: [],
      bytes: bag.bytes,
    };
  }

  async planFootprintCleanup(
    req: FootprintCleanupRequest,
  ): Promise<FootprintCleanupPlan> {
    this.footprintCleanupCalls.push({ plan: true, req });
    if (this.footprintPlanOutcome)
      return structuredClone(this.footprintPlanOutcome);
    return planFor(this.footprint, req);
  }

  async cleanupFootprint(
    req: FootprintCleanupRequest,
  ): Promise<FootprintCleanupResult> {
    this.footprintCleanupCalls.push({ plan: false, req });
    if (this.footprintCleanupOutcome)
      return structuredClone(this.footprintCleanupOutcome);
    const work = this.cleanWork(req);
    if (work) return work;
    const plan = planFor(this.footprint, req);
    const done = new Set(plan.actions.map((a) => a.id));
    for (const repo of this.footprint.repos) {
      if (req.mode === "remove") {
        for (const i of repo.items.filter((x) => done.has(x.id))) {
          this.footprintArchive.unshift(archivedOf(repo.path, i));
        }
        repo.items = repo.items.filter((i) => !done.has(i.id));
      } else {
        for (const i of repo.items) {
          if (!done.has(i.id) || !i.folder) continue;
          if (req.mode === "clear_artifacts") {
            i.folder.bytes -= artifactBytes(i);
            i.artifacts = undefined;
          } else {
            i.folder.bytes -= i.folder.rebuildable_bytes;
            i.folder.rebuildable_bytes = 0;
          }
        }
      }
    }
    retotal(this.footprint);
    return { done: plan.actions, skipped: plan.skipped, bytes: plan.bytes };
  }
}

function archivedOf(repo: string, i: FootprintItem): FootprintArchived {
  return {
    repo,
    branch: i.branch,
    ref: `refs/mads/archive/2026-11-09/${i.branch}`,
    tip: i.tip,
    subject: i.subject,
    archived_at: "2026-11-09T07:05:00.000Z",
    expires_at: "2026-12-09T07:05:00.000Z",
  };
}
