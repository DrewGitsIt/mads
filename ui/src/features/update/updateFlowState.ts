import type { UpdateStatus } from "../../router/types";
import { showVersion, workingCount } from "../settings/state/updateView";

/**
 * What the window shows about an update that is under way, as a small pure
 * type (docs/RELEASES-DESIGN.md decisions 28-32). It is derived from GET
 * /update/status plus what this window observed. The persistent signals are
 * the Settings dot and the About card; this is only the app-wide part of it:
 * the countdown panel, the remote-update notice and the restarting screen.
 *
 * `by` is the paired device that asked for the update, from the status's
 * request and switch state, so a remote update reads like a local one with
 * one more name.
 */
export type UpdateFlowState =
  | { kind: "none" }
  /** Asked for, waiting for the running sessions and pipeline tasks. */
  | { kind: "waiting"; version: string; working: number; by?: string }
  /** Idle: `mads up` counts `seconds` down from `deadline` (ms since the epoch, NaN when unreadable). */
  | { kind: "countdown"; version: string; deadline: number; seconds: number; by?: string }
  /** The services are switching, or the Router stopped answering mid-switch. */
  | { kind: "restarting"; version: string; by?: string };

/** The name of the paired device that asked for the update the status shows, if one did. */
export function askedBy(status: UpdateStatus | null): string | undefined {
  return status?.pending_request?.by?.name || status?.supervisor?.switch?.by?.name || undefined;
}

/**
 * The flow state the Router's own status implies. `restarting` is this window
 * seeing the Router stop answering mid-switch; `sawSupervised` is whether it
 * saw a switch that `mads up` was carrying out: the supervisor is then only
 * between one version and the next if it is missing now, which is a restart,
 * not a failure to start one.
 */
export function fromUpdateStatus(status: UpdateStatus | null, ctx: { restarting: boolean; sawSupervised?: boolean }): UpdateFlowState {
  if (!status || !status.supervisor) return ctx.restarting ? { kind: "restarting", version: "" } : { kind: "none" };
  const sw = status.supervisor.switch;
  const pending = status.pending_request;
  const version = pending?.name ?? sw?.to ?? status.stage.version ?? "";
  const by = askedBy(status);
  if (ctx.restarting || sw?.phase === "switching" || (pending && pending.mode === "now" && status.supervisor.present)) {
    return { kind: "restarting", version, by };
  }
  // A switch `mads up` was carrying out, with no `mads up` to be seen: it is between
  // versions (the new one hasn't written its state yet), not a mads that was never supervised.
  if (pending && !status.supervisor.present && ctx.sawSupervised) return { kind: "restarting", version, by };
  if (sw?.phase === "countdown" && status.supervisor.present) {
    return { kind: "countdown", version, deadline: Date.parse(sw.deadline ?? ""), seconds: sw.countdown_seconds || 3, by };
  }
  if (pending && status.supervisor.present) {
    return { kind: "waiting", version, working: workingCount(sw?.busy ?? status.busy), by };
  }
  return { kind: "none" };
}

/** Whole seconds left on a countdown, never more than it started with: a clock that disagrees can't stretch it. */
export function countdownLeft(deadline: number, seconds: number, now: number): number {
  if (Number.isNaN(deadline)) return seconds;
  return Math.min(seconds, Math.max(0, Math.ceil((deadline - now) / 1000)));
}

/** Whether the status shows a switch pending or under way. */
export function switchInFlight(status: UpdateStatus | null): boolean {
  const phase = status?.supervisor?.switch?.phase;
  return Boolean(status?.pending_request) || phase === "switching" || phase === "countdown" || phase === "waiting_idle";
}

/** A key naming one request, so dismissing its notice doesn't hide the next one. */
export function requestKey(status: UpdateStatus | null): string {
  const sw = status?.supervisor?.switch;
  const pending = status?.pending_request;
  return `${pending?.name ?? sw?.to ?? ""}@${pending?.requested_at ?? sw?.requested_at ?? ""}`;
}

/** How long after the outcome the window still tells of it: older than this is history, About has it. */
export const OUTCOME_FRESH_MS = 30 * 60_000;

/** What happened to the last switch, said once (the "Updated to vX ✓" and "Couldn't update" notices). */
export interface UpdateOutcome {
  kind: "confirmed" | "rolled_back";
  /** Names this outcome, so one window says it once. */
  key: string;
  version: string;
  /** The version mads is on (the one it went back to, on a rollback). */
  from: string;
  detail?: string;
  /** The notes are known: "What's new" has somewhere to go. */
  whatsNew: boolean;
}

/** The last switch's outcome when it is recent and says something, else null. */
export function updateOutcome(status: UpdateStatus | null, now: number): UpdateOutcome | null {
  const sw = status?.supervisor?.switch;
  if (!status || !sw) return null;
  const at = Date.parse(sw.at);
  if (!Number.isNaN(at) && now - at > OUTCOME_FRESH_MS) return null;
  const key = `${sw.phase}/${sw.to}/${sw.at}`;
  if (sw.phase === "done" && showVersion(sw.to) === showVersion(status.current_version)) {
    const known = status.newest_known;
    const whatsNew = Boolean(known && showVersion(known.version) === showVersion(sw.to) && known.notes?.trim());
    return { kind: "confirmed", key, version: sw.to, from: sw.from ?? "", whatsNew };
  }
  if (sw.phase === "rolled_back" || sw.phase === "failed") {
    return { kind: "rolled_back", key, version: sw.to, from: sw.from || status.current_version, detail: sw.detail || undefined, whatsNew: false };
  }
  return null;
}
