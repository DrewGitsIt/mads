import { showVersion, workingCount } from "../../state/updateView";
import type { Envelope } from "../../../../router/types";
import type { RemoteUpdate } from "../../../../router/updateRemote";
import type { DeviceRow } from "../../../../router/devices";
import type { UpdateOffer } from "./model";

/**
 * Updating another device from here (docs/RELEASES-DESIGN.md R6, decisions
 * 25 and 26), as pure functions so every state is a test row: whether the
 * button shows, what the host's own events say happened (foldUpdateEvents),
 * and the one progress line made of the request's long-poll, those events and
 * the device's hello version (remoteProgress).
 */

/** This device holds admin on the row's device (what its last hello said). */
export function canUpdateRemotely(row: DeviceRow): boolean {
  return Boolean(row.fingerprint) && row.remote?.level === "admin" && row.reachability === "connected";
}

/** Whether the "Update to vX" button shows: an offer, and admin there. */
export function showUpdateButton(row: DeviceRow, offer: UpdateOffer | null): offer is UpdateOffer {
  return offer !== null && Boolean(row.fingerprint) && row.remote?.level === "admin";
}

/** The device's own update episode, as its log tells it. */
export interface HostEpisode {
  target: string;
  stage: "requested" | "staged" | "waiting" | "switched" | "rolled_back";
  /** update.waiting: how many things the switch waits on. */
  working: number;
  /** update.rolled_back. */
  reason?: string;
  /** Who asked, when the log says (an admin sees it). */
  by?: string;
  /** When its newest event was written. */
  at: string;
}

interface Payload {
  version?: string;
  from?: string;
  to?: string;
  reason?: string;
  busy?: { turns: number; pipeline_tasks: number };
  by?: { device?: string; name?: string };
}

/**
 * The newest episode in a device's update.* events (oldest first, any
 * order tolerated by seq): it starts at an update.requested and each later
 * milestone for the same version moves it on. null when there is none.
 */
export function foldUpdateEvents(events: Envelope[]): HostEpisode | null {
  const sorted = [...events].sort((a, b) => a.seq - b.seq);
  let ep = null as HostEpisode | null;
  for (const env of sorted) {
    const p = (env.payload ?? {}) as Payload;
    const by = p.by?.name || undefined;
    switch (env.type) {
      case "update.requested":
        ep = { target: p.version ?? "", stage: "requested", working: 0, by, at: env.timestamp };
        break;
      case "update.staged":
        if (!ep || ep.target !== p.version) ep = { target: p.version ?? "", stage: "staged", working: 0, by, at: env.timestamp };
        else if (ep.stage === "requested") ep = { ...ep, stage: "staged", at: env.timestamp };
        break;
      case "update.waiting":
        if (!ep || ep.target !== p.version) ep = { target: p.version ?? "", stage: "waiting", working: workingCount(p.busy), by, at: env.timestamp };
        else ep = { ...ep, stage: "waiting", working: workingCount(p.busy), at: env.timestamp };
        break;
      case "update.switched":
        ep = { target: p.to ?? "", stage: "switched", working: 0, by: by ?? ep?.by, at: env.timestamp };
        break;
      case "update.rolled_back":
        ep = { target: p.to ?? "", stage: "rolled_back", working: 0, reason: p.reason, by: by ?? ep?.by, at: env.timestamp };
        break;
    }
  }
  return ep;
}

export type RemoteProgress =
  | { kind: "idle" }
  | { kind: "asking"; target: string }
  | { kind: "downloading"; target: string; done: number; total: number }
  | { kind: "staged"; target: string }
  | { kind: "requested"; target: string }
  | { kind: "waiting"; target: string; working: number }
  | { kind: "restarting"; target: string }
  | { kind: "updated"; target: string }
  | { kind: "rolled_back"; target: string; reason?: string }
  | { kind: "failed"; target: string; reason: string }
  | { kind: "cancelled"; target: string };

export interface ProgressInput {
  /** The version being updated to: this request's, else what the log says. */
  target: string;
  /** The request's long-poll view; null when none was started in this window. */
  view: RemoteUpdate | null;
  /** The device's newest episode for that target, from its events. */
  episode: HostEpisode | null;
  /** The device's version as its last hello said, and whether it answers. */
  version?: string;
  connected: boolean;
  /** Date.now(): an outcome the log tells of long ago (and this window didn't start) is history, not progress. */
  now: number;
}

/** How long a finished episode from the log is still worth a line. */
export const OUTCOME_FRESH_MS = 30 * 60_000;

/**
 * The one progress line's state. The host's log outranks the live view for
 * how it ended (it survives the restart); the hello version settles "updated"
 * when an event was missed.
 */
export function remoteProgress({ target, view, episode, version, connected, now }: ProgressInput): RemoteProgress {
  if (!target) return { kind: "idle" };
  let ep = episode && episode.target === target ? episode : null;
  const finished = ep && (ep.stage === "switched" || ep.stage === "rolled_back");
  if (ep && finished && !view && now - Date.parse(ep.at) > OUTCOME_FRESH_MS) ep = null;
  if (version === target && (view || ep)) return { kind: "updated", target };
  if (ep?.stage === "switched") return { kind: "updated", target };
  if (ep?.stage === "rolled_back") return { kind: "rolled_back", target, reason: ep.reason };
  if (view?.state === "failed") return { kind: "failed", target, reason: view.reason || "The update didn't start." };
  if (view?.state === "cancelled") return { kind: "cancelled", target };
  if (ep?.stage === "waiting") return connected ? { kind: "waiting", target, working: ep.working } : { kind: "restarting", target };
  if (view?.state === "switch_requested" || ep?.stage === "staged") {
    // Asked, and either nothing more was written yet or the device is gone:
    // it is switching (or about to), and its Router restarts.
    if (view?.state === "switch_requested" && !connected) return { kind: "restarting", target };
    return view?.state === "switch_requested" ? { kind: "requested", target } : { kind: "staged", target };
  }
  if (view?.state === "staged") return { kind: "staged", target };
  if (view?.state === "downloading") return { kind: "downloading", target, done: view.done ?? 0, total: view.total ?? 0 };
  if (view || ep) return { kind: "asking", target };
  return { kind: "idle" };
}

/** Whether the progress is still moving (the button stays off, the poll runs). */
export function inProgress(p: RemoteProgress): boolean {
  switch (p.kind) {
    case "asking":
    case "downloading":
    case "staged":
    case "requested":
    case "waiting":
    case "restarting":
      return true;
    default:
      return false;
  }
}

export interface ProgressLine {
  tone: "info" | "ok" | "bad" | "muted";
  text: string;
}

const mb = (n: number) => `${(n / (1024 * 1024)).toFixed(1)} MB`;

/** The line under the Update button; null for idle. */
export function progressLine(p: RemoteProgress, peer: string): ProgressLine | null {
  switch (p.kind) {
    case "idle":
      return null;
    case "asking":
      return { tone: "info", text: `Asking ${peer} to update to ${showVersion(p.target)}…` };
    case "downloading": {
      const pct = p.total > 0 ? Math.min(99, Math.floor((p.done / p.total) * 100)) : 0;
      return { tone: "info", text: p.total > 0 ? `${peer} is downloading ${showVersion(p.target)}: ${pct}% of ${mb(p.total)}` : `${peer} is downloading ${showVersion(p.target)}…` };
    }
    case "staged":
      return { tone: "info", text: `${showVersion(p.target)} is ready on ${peer}.` };
    case "requested":
      return { tone: "info", text: `Asked ${peer} to switch to ${showVersion(p.target)} when it's idle.` };
    case "waiting":
      return {
        tone: "info",
        text: p.working > 0 ? `Waiting for ${peer} to be idle (${p.working} working) to switch to ${showVersion(p.target)}.` : `${peer} will switch to ${showVersion(p.target)} when it's idle.`,
      };
    case "restarting":
      return { tone: "info", text: `${peer} is restarting to ${showVersion(p.target)}…` };
    case "updated":
      return { tone: "ok", text: `${peer} updated to ${showVersion(p.target)}.` };
    case "rolled_back":
      return { tone: "bad", text: `${peer} couldn't switch to ${showVersion(p.target)} and went back${p.reason ? `: ${p.reason}` : "."}` };
    case "failed":
      return { tone: "bad", text: `Couldn't update ${peer}: ${p.reason}` };
    case "cancelled":
      return { tone: "muted", text: `Stopped before ${peer} was asked to switch.` };
  }
}

/** The confirm dialog's text. */
export function confirmCopy(peer: string, target: string): { title: string; description: string; confirm: string } {
  return {
    title: `Update ${peer} to ${showVersion(target)}?`,
    description: `${peer} downloads and checks ${showVersion(target)}, then installs it when it's idle. Its user can cancel it during the countdown on ${peer}.`,
    confirm: `Update to ${showVersion(target)}`,
  };
}

/** The message for a refusal's code, over the host's own words. */
export function refusalText(code: string, message: string, peer: string): string {
  switch (code) {
    case "dev_build":
      return `${peer} runs a development build, which isn't updated this way.`;
    case "not_supervised":
      return `${peer} can't switch versions: its services weren't started by mads up (a source checkout's scripts/app.sh starts them directly). Open the installed mads app on ${peer} first.`;
    case "not_offered":
      return `${peer}'s own check doesn't offer that release. Check for updates on ${peer} (Settings → About), or update this device first.`;
    case "update_in_progress":
      return `Another device is already updating ${peer}.`;
    case "not_admin":
      return `This device may no longer administer ${peer}.`;
    default:
      return message || `${peer} couldn't start the update.`;
  }
}
