import { deviceNameOf } from "../../settings/sections/harnesses/remoteUpdatedBy";
import type { Envelope, HarnessChangedPayload, SessionProvisioningPayload } from "../../../router/types";

/** What this session's agent started with: its latest provider_ready. */
export interface SessionHarnessStart {
  seq: number;
  provider: string;
  path: string;
  version?: string;
}

/** The harness this session runs has changed since it started. */
export interface HarnessDrift {
  change: HarnessChangedPayload["change"];
  startedVersion?: string;
  startedPath: string;
  nowVersion?: string;
  nowPath?: string;
  /** The paired device that updated it, when one did (its harness.update_done). */
  by?: string;
}

/**
 * The session's latest start, from its session.provisioning events. A start
 * that recorded no harness (a provider outside the catalog, or one whose
 * binary couldn't be identified) means there's nothing to compare: undefined,
 * even if an earlier start recorded one.
 */
export function latestHarnessStart(events: Envelope[]): SessionHarnessStart | undefined {
  let latest: { seq: number; p: SessionProvisioningPayload } | undefined;
  for (const env of events) {
    if (env.type !== "session.provisioning") continue;
    const p = env.payload as SessionProvisioningPayload | undefined;
    if (p?.step !== "provider_ready") continue;
    if (!latest || env.seq > latest.seq) latest = { seq: env.seq, p };
  }
  if (!latest?.p.provider || !latest.p.harness_path) return undefined;
  return { seq: latest.seq, provider: latest.p.provider, path: latest.p.harness_path, version: latest.p.harness_version };
}

/**
 * Whether the harness changed after the session started: the last
 * harness.changed for its provider logged after its provider_ready, unless
 * that change lands back on exactly what the session runs (switched away
 * and back).
 */
export function harnessDrift(start: SessionHarnessStart | undefined, events: Envelope[]): HarnessDrift | undefined {
  if (!start) return undefined;
  let last: { seq: number; p: HarnessChangedPayload } | undefined;
  for (const env of events) {
    if (env.type !== "harness.changed" || env.seq <= start.seq) continue;
    const p = env.payload as HarnessChangedPayload | undefined;
    if (!p || p.adapter !== start.provider) continue;
    if (!last || env.seq > last.seq) last = { seq: env.seq, p };
  }
  if (!last) return undefined;
  const p = last.p;
  // Who asked, when a paired device's update produced this change.
  let by: string | undefined;
  for (const env of events) {
    if (env.type !== "harness.update_done" || env.seq <= start.seq) continue;
    const u = env.payload as { harness?: string; to_version?: string } | undefined;
    if (u?.harness === start.provider && u.to_version === p.version) by = deviceNameOf(env.actor) ?? by;
  }
  if (p.change !== "removed" && p.path === start.path && (p.version ?? "") === (start.version ?? "")) return undefined;
  return {
    change: p.change,
    startedPath: start.path,
    startedVersion: start.version,
    nowPath: p.path,
    nowVersion: p.version,
    ...(by ? { by } : {}),
  };
}

/** The banner's words for a drift, given the harness's display name. */
export function driftMessage(name: string, d: HarnessDrift): { title: string; description: string; canRestart: boolean } {
  const started = d.startedVersion ? `${name} ${d.startedVersion}` : d.startedPath;
  if (d.change === "removed") {
    return {
      title: `${name} was removed from this device`,
      description: `This session's agent keeps running ${started} until it stops; it can't restart until ${name} is installed again.`,
      canRestart: false,
    };
  }
  const now = d.nowVersion ? `${name} ${d.nowVersion}` : d.nowPath;
  return {
    title:
      d.change === "switched"
        ? `mads now runs ${now}`
        : `${name} was updated to ${d.nowVersion ?? "a new build"}${d.by ? ` by ${d.by}` : ""}`,
    description: `This session started on ${started} and keeps running it until the agent restarts.`,
    canRestart: true,
  };
}
