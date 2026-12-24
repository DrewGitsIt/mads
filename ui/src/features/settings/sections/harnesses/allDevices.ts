/**
 * The All devices view's model (docs/mockups/remote-agents-v2.html): which
 * devices it shows, what each agent × device cell says, and what "Update N"
 * and "Update all" would run. Pure, so the grid and its tests share it.
 */
import type { DeviceRow } from "../../../../router/devices";
import type { Harness, HarnessInventory, HarnessLatest, HarnessUpdateJob } from "../../../../router/types";
import { hostsSessions } from "../paired/model";

/** "self" is this device; anything else is a paired device's name. */
export const SELF = "self";

export interface GridDevice {
  key: string;
  name: string;
  /** What this device may do there: "self", "admin" or "control". */
  level: "self" | "admin" | "control";
  online: boolean;
}

/**
 * The devices the grid shows: this device first, then every paired device
 * that hosts sessions and lets this one control or administer it, by name.
 */
export function gridDevices(rows: DeviceRow[], selfName: string): GridDevice[] {
  const peers = rows
    .filter((r) => r.fingerprint && hostsSessions(r) && (r.remote?.level === "admin" || r.remote?.level === "control"))
    .map((r): GridDevice => ({
      key: r.name,
      name: r.name,
      level: r.remote?.level === "admin" ? "admin" : "control",
      online: r.reachability === "connected",
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
  return [{ key: SELF, name: selfName, level: "self", online: true }, ...peers];
}

/** One device's inventory as the grid holds it: live, or last known. */
export interface DeviceInventory {
  inv?: HarnessInventory;
  /** When inv was read; set on a last-known copy from an earlier visit. */
  asOf?: string;
  error?: string;
  /** The device's mads has no harness routes (404): an older release. */
  unsupported?: boolean;
  loading?: boolean;
}

/** Dotted numeric version order (1.10.0 > 1.9.2); anything after "-" or "+" is ignored. */
export function compareVersions(a: string, b: string): number {
  const parts = (v: string) =>
    v
      .split(/[-+]/)[0]
      .split(".")
      .map((n) => Number.parseInt(n, 10) || 0);
  const pa = parts(a);
  const pb = parts(b);
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const d = (pa[i] ?? 0) - (pb[i] ?? 0);
    if (d !== 0) return d < 0 ? -1 : 1;
  }
  return 0;
}

/**
 * The newest version h's own update can install: its track's (Homebrew, a
 * stable channel) when it follows one, else the newest release. Undefined
 * when that wasn't read, never another track's.
 */
export function newestFor(h: Harness, latest: Record<string, HarnessLatest>): string | undefined {
  const l = latest[h.id];
  return h.update?.track ? l?.tracks?.[h.update.track]?.version : l?.version;
}

const TRACK_NOTES: Record<string, string> = {
  homebrew: "newest in Homebrew",
  "homebrew-latest": "newest in Homebrew",
  stable: "newest on the stable channel",
};

/** What removes_old means for the sessions an update reaches. */
export const REMOVES_OLD_NOTE =
  "Homebrew deletes the old version, so some of their tools (such as rg search) can fail until then.";

export type CellKind = "none" | "current" | "behind" | "unknown";

/** One agent on one device. */
export interface Cell {
  kind: CellKind;
  version?: string;
  /** Why a behind copy isn't counted: its own app updates it, view only, offline. */
  note?: string;
  /** This device may update it with a click. */
  updatable: boolean;
  /** The command that click runs there, the version it should install, and whether it deletes the old one. */
  argv?: string[];
  to?: string;
  removesOld?: boolean;
}

function chosen(h: Harness) {
  return h.copies.find((c) => c.chosen);
}

export function cellOf(
  harness: string,
  device: GridDevice,
  di: DeviceInventory | undefined,
  latest: Record<string, HarnessLatest>,
): Cell {
  const h = di?.inv?.harnesses?.find((x) => x.id === harness);
  const c = h && chosen(h);
  if (!h || !c) return { kind: "none", updatable: false };
  const newest = newestFor(h, latest);
  if (!c.version || !newest) return { kind: "unknown", version: c.version, updatable: false };
  if (compareVersions(c.version, newest) >= 0) {
    // Say why a copy older than the row's newest release isn't behind.
    const release = latest[harness]?.version;
    const track = h.update?.track;
    const older = !!track && !!release && compareVersions(c.version, release) < 0;
    return { kind: "current", version: c.version, updatable: false, note: older ? TRACK_NOTES[track] : undefined };
  }
  const cell: Cell = { kind: "behind", version: c.version, updatable: false };
  if (!device.online) cell.note = "last known";
  else if (device.level === "control") cell.note = "view only";
  else if (h.update?.manual) cell.note = h.update.manual;
  else if (h.update?.argv?.length) {
    cell.updatable = true;
    cell.argv = h.update.argv;
    cell.to = newest;
    cell.removesOld = h.update.removes_old;
  } else cell.note = "no update command";
  return cell;
}

/** The agents the grid lists: every harness mads drives that's installed on any shown device, in catalog order. */
export function gridAgents(
  devices: GridDevice[],
  invs: Record<string, DeviceInventory>,
): { id: string; name: string; adapter: string }[] {
  const seen = new Map<string, { id: string; name: string; adapter: string }>();
  for (const d of devices) {
    for (const h of invs[d.key]?.inv?.harnesses ?? []) {
      if (h.adapter && chosen(h) && !seen.has(h.id))
        seen.set(h.id, { id: h.id, name: h.display_name, adapter: h.adapter });
    }
  }
  return [...seen.values()];
}

/** One update the grid would run. */
export interface PlanItem {
  device: GridDevice;
  harness: string;
  name: string;
  from: string;
  to: string;
  argv: string[];
  removesOld?: boolean;
}

/** Every update this device may run, for one agent (harness set) or the whole grid. */
export function updatePlan(
  devices: GridDevice[],
  invs: Record<string, DeviceInventory>,
  latest: Record<string, HarnessLatest>,
  harness?: string,
): PlanItem[] {
  const out: PlanItem[] = [];
  for (const a of gridAgents(devices, invs)) {
    if (harness && a.id !== harness) continue;
    for (const d of devices) {
      const c = cellOf(a.id, d, invs[d.key], latest);
      if (c.updatable && c.argv && c.version) {
        out.push({
          device: d,
          harness: a.id,
          name: a.name,
          from: c.version,
          to: c.to ?? "",
          argv: c.argv,
          removesOld: c.removesOld,
        });
      }
    }
  }
  return out;
}

export function planKey(device: string, harness: string): string {
  return `${device}/${harness}`;
}

/** A grid update's progress, by planKey. */
export type GridJobs = Record<string, { job?: HarnessUpdateJob; error?: string }>;

/** "4 updated · 1 failed", once a run has results. */
export function runSummary(jobs: GridJobs): { running: number; updated: number; failed: number; same: number } {
  const s = { running: 0, updated: 0, failed: 0, same: 0 };
  for (const { job, error } of Object.values(jobs)) {
    if (error || job?.state === "failed") s.failed++;
    else if (!job || job.state === "running") s.running++;
    else if (job.to_version && job.to_version !== job.from_version) s.updated++;
    else s.same++;
  }
  return s;
}
