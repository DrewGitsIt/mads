import type { Envelope } from "../../../../router/types";

/** The paired device's name in a relayed actor, "device:<name>/<short fingerprint>". */
export function deviceNameOf(actor: string | undefined): string | undefined {
  const m = /^device:(.*)\/[^/]+$/.exec(actor ?? "");
  return m?.[1] || undefined;
}

/**
 * Which paired device last updated each harness here, and to what version,
 * from this device's harness.update_done milestones (written under the asking
 * device's actor). A harness updated locally since isn't attributed: callers
 * match `to` against the version running now.
 */
export function remoteUpdates(events: Envelope[]): Map<string, { by: string; to?: string; seq: number }> {
  const out = new Map<string, { by: string; to?: string; seq: number }>();
  for (const env of events) {
    if (env.type !== "harness.update_done") continue;
    const by = deviceNameOf(env.actor);
    const p = env.payload as { harness?: string; to_version?: string; from_version?: string } | undefined;
    if (!by || !p?.harness || !p.to_version || p.to_version === p.from_version) continue;
    const prev = out.get(p.harness);
    if (!prev || env.seq > prev.seq) out.set(p.harness, { by, to: p.to_version, seq: env.seq });
  }
  return out;
}
