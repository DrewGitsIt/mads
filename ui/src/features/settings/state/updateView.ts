import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";
import { availableUpdate } from "./updateNotes";

export type UpdateTone = "ok" | "warn" | "bad" | "muted";

/** What the one primary button does: update (download first if need be, then wait for idle), or retry a failed download. */
export type UpdateAction = "update" | "retry_download";

export interface UpdateView {
  tone: UpdateTone;
  /** The card's headline: "v0.5.0 is ready to install". */
  text: string;
  /** "Downloaded", beside the headline. */
  chip?: string;
  /** Release notes, when there are some to offer. */
  notes?: string;
  /** A download in progress, with its line ("Downloading v0.5.0… 62% of 205 MB"). */
  progress?: { done: number; total: number; text: string };
  /** After the click: the spinner row (waiting for sessions, or about to restart). */
  wait?: { text: string; hint?: string };
  /** The one primary button. */
  primary?: { label: string; action: UpdateAction; disabled?: boolean };
  /** The ghost Cancel that withdraws a request. */
  cancel?: boolean;
  /** decision 18: a new app version exists; link to its release page. */
  appNotice?: { url: string };
}

export interface UpdateViewInput {
  /** The last GET /update/status, or null before the first one answers. */
  status: UpdateStatus | null;
  /** The result of a check made in this view; fresher than status.check once it exists. */
  check: UpdateCheckResult | null;
  checking: boolean;
  /** The Router stopped answering while a switch was under way: it is restarting. */
  restarting: boolean;
  /** This view saw `mads up` carry a switch out: its absence now is a handoff between versions, not a mads never started by it. */
  sawSupervised?: boolean;
}

/** v-prefix a bare version for display ("0.5.0" and "v0.5.0" both read "v0.5.0"). */
export function showVersion(v: string | undefined): string {
  if (!v) return "";
  return v.startsWith("v") ? v : `v${v}`;
}

/** How many things a pending switch is waiting on. */
export function workingCount(b: { turns: number; pipeline_tasks: number } | undefined): number {
  return b ? b.turns + b.pipeline_tasks : 0;
}

/** "Waiting for 2 sessions to finish…": what a request that hasn't started yet is waiting on. */
export function waitingText(working: number): string {
  return working > 0 ? `Waiting for ${working} ${working === 1 ? "session" : "sessions"} to finish…` : "Getting ready to restart…";
}

/** The second line under it. */
export const WAITING_HINT = "mads updates as soon as they're idle.";

/** "Downloading v0.5.0… 62% of 205 MB". */
export function downloadingText(stage: { part?: string; version?: string; done: number; total: number }): string {
  const what = stage.part === "app" ? `the app for ${showVersion(stage.version)}` : showVersion(stage.version);
  if (stage.total <= 0) return `Downloading ${what}…`;
  const pct = Math.min(100, Math.floor((stage.done / stage.total) * 100));
  return `Downloading ${what}… ${pct}% of ${Math.max(1, Math.round(stage.total / 1_000_000))} MB`;
}

/**
 * Settings → About's update state as copy and buttons. Pure, so every state
 * the update flow can reach is a test row. Order matters: what is happening
 * right now (restarting, a switch, a download) outranks what is merely
 * available, which outranks the last check's verdict.
 */
export function describeUpdate({ status, check, checking, restarting, sawSupervised }: UpdateViewInput): UpdateView {
  const latest = check ?? status?.check ?? null;
  const app = latest?.app_update_available && latest.app_release_url ? { url: latest.app_release_url } : undefined;
  const view = (v: Omit<UpdateView, "appNotice">): UpdateView => (app ? { ...v, appNotice: app } : v);

  if (restarting) {
    return view({ tone: "muted", text: "Restarting… mads will be back in a moment." });
  }
  if (latest?.dev_build) {
    return view({ tone: "muted", text: latest.detail || "This is a dev build; updates are for releases." });
  }
  if (!status) {
    return view({ tone: "muted", text: checking ? "Checking for updates…" : "Check to see if a newer release is available." });
  }

  const sw = status.supervisor.switch;
  const pending = status.pending_request;
  const target = showVersion(pending?.name ?? sw?.to ?? status.stage.version);
  const staged = status.stage.phase === "staged";
  // The release's notes, when the last check is about the version in play.
  const notesFor = (version: string | undefined) => (latest?.update_available && latest.latest_version === version ? latest.notes || undefined : undefined);
  const updateButton = (disabled?: boolean) => ({ label: `Update to ${target || showVersion(latest?.latest_version)}`, action: "update" as const, disabled });
  const by = pending?.by?.name || sw?.by?.name;

  if (sw?.phase === "switching") {
    return view({ tone: "muted", text: `Restarting to ${target}…` });
  }
  if (pending && !status.supervisor.present && sawSupervised) {
    return view({ tone: "muted", text: `Restarting to ${target}…` });
  }
  if (pending && !status.supervisor.present) {
    return view({ tone: "warn", text: `${target} is ready, but ${UNSUPERVISED}`, cancel: true });
  }
  if (sw?.phase === "countdown" || (pending && pending.mode === "now")) {
    // Idle: the countdown panel has the seconds; this card says what is happening.
    return view({
      tone: "muted",
      text: by ? `${by} is updating this device to ${target}.` : `${target} is ready to install`,
      chip: "Downloaded",
      wait: { text: "Everything is idle.", hint: "mads restarts in a moment." },
      cancel: pending?.mode !== "now",
    });
  }
  if (pending) {
    return view({
      tone: "warn",
      text: by ? `${by} is updating this device to ${target}.` : `${target} is ready to install`,
      chip: "Downloaded",
      wait: { text: waitingText(workingCount(sw?.busy ?? status.busy)), hint: WAITING_HINT },
      cancel: true,
    });
  }
  if ((sw?.phase === "rolled_back" || sw?.phase === "failed") && status.stage.phase !== "downloading") {
    const lead =
      sw.phase === "rolled_back"
        ? `The update to ${showVersion(sw.to)} didn't start cleanly, so mads went back to ${showVersion(sw.from) || "the previous version"}.`
        : `The update to ${showVersion(sw.to)} didn't happen.`;
    return view({
      tone: "bad",
      text: sw.detail ? `${lead} ${sw.detail}` : lead,
      primary: staged && status.supervisor.present ? updateButton() : undefined,
    });
  }

  const stage = status.stage;
  if (stage.phase === "downloading") {
    return view({
      tone: "warn",
      text: `${showVersion(stage.version)} is available`,
      progress: { done: stage.done, total: stage.total, text: downloadingText(stage) },
      notes: notesFor(stage.version),
      primary: { label: `Update to ${showVersion(stage.version)}`, action: "update", disabled: true },
    });
  }
  if (staged && !status.supervisor.present) {
    // Nothing here would carry out a switch (a source checkout's app.sh):
    // say so instead of offering an update that does nothing.
    return view({ tone: "warn", text: `${showVersion(stage.version)} is ready, but ${UNSUPERVISED}` });
  }
  if (staged) {
    return view({
      tone: "ok",
      text: `${showVersion(stage.version)} is ready to install`,
      chip: "Downloaded",
      notes: notesFor(stage.version),
      primary: { label: `Update to ${showVersion(stage.version)}`, action: "update" },
    });
  }
  if (stage.phase === "failed") {
    return view({
      tone: "bad",
      text: `Download failed: ${stage.detail || "unknown error"}`,
      primary: latest?.update_available && status.supervisor.present ? { label: "Try again", action: "retry_download" } : undefined,
    });
  }
  if (latest?.update_available) {
    const v = showVersion(latest.latest_version);
    if (!status.supervisor.present) {
      return view({ tone: "warn", text: `${v} is available, but ${UNSUPERVISED}`, notes: latest.notes || undefined });
    }
    // Not downloaded (automatic downloads are off): the click downloads, then updates.
    return view({
      tone: "warn",
      text: `${v} is available`,
      notes: latest.notes || undefined,
      primary: { label: `Update to ${v}`, action: "update" },
    });
  }
  if (sw?.phase === "done" && sw.to === status.current_version) {
    // Peers that didn't answer the hello after the switch warn, never block (decision 24).
    const warn = sw.warnings?.length ? ` ${sw.warnings.map((w) => `${w}.`).join(" ")}` : "";
    return view({ tone: warn ? "warn" : "ok", text: `Updated to ${showVersion(sw.to)}.${warn}` });
  }
  if (checking) return view({ tone: "muted", text: "Checking for updates…" });
  if (!latest) return view({ tone: "muted", text: "Check to see if a newer release is available." });
  if (latest.detail) return view({ tone: "warn", text: latest.detail });
  return view({ tone: "ok", text: "You’re on the latest release." });
}

/** Why a device without `mads up` can't switch, and what to do (one sentence's end). */
export const UNSUPERVISED =
  "this mads can't switch to it: its services weren't started by `mads up` (a source checkout's scripts/app.sh starts them directly). Quit, then open the installed mads app to finish.";

/** Whether the About card should keep polling /update/status (every 2s). */
export function needsPolling(status: UpdateStatus | null, restarting: boolean): boolean {
  if (restarting) return true;
  if (!status) return false;
  const phase = status.supervisor?.switch?.phase;
  return status.stage?.phase === "downloading" || Boolean(status.pending_request) || phase === "switching" || phase === "countdown" || phase === "waiting_idle";
}

/** What the Settings rail's dot says: `pending` (accent) is a staged update or a switch under way; `available` (info) is one that is out but not downloaded. */
export interface UpdateIndicator {
  hint: string;
  tone: "pending" | "available";
}

/**
 * The global indicator: a staged update is waiting, a switch is pending, or
 * a newer release is available to download. Not dismissible: it goes when the
 * state does (downloaded, installed). Null for nothing to show.
 */
export function updateIndicator(status: UpdateStatus | null | undefined): UpdateIndicator | null {
  if (!status) return null;
  if (status.pending_request) return { tone: "pending", hint: `Update ${showVersion(status.pending_request.name)} restarts when idle` };
  if (status.stage?.phase === "staged") return { tone: "pending", hint: `Update ${showVersion(status.stage.version)} is ready` };
  const available = availableUpdate(status);
  if (available) return { tone: "available", hint: `Update ${showVersion(available.version)} available` };
  return null;
}
