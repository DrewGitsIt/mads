import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";
import { availableUpdate } from "./updateNotes";

export type UpdateTone = "ok" | "warn" | "bad" | "muted";

/** A button the About card can show for the current state. */
export type UpdateAction = "download" | "restart_when_idle" | "restart_now" | "later";

export interface UpdateView {
  tone: UpdateTone;
  /** The one-line state: "Update available v0.5.0". */
  text: string;
  /** Release notes, when there are some to offer. */
  notes?: string;
  /** A download in progress. */
  progress?: { done: number; total: number };
  actions: UpdateAction[];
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

/** "restarts when idle (2 working)": the one wording for a pending switch, in the About card and the app banner. */
export function restartsWhenIdleText(working: number): string {
  return working > 0 ? `restarts when idle (${working} working)` : "restarts when idle";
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
    return view({ tone: "muted", text: "Restarting… mads will be back in a moment.", actions: [] });
  }
  if (latest?.dev_build) {
    return view({ tone: "muted", text: latest.detail || "This is a dev build; updates are for releases.", actions: [] });
  }
  if (!status) {
    return view({ tone: "muted", text: checking ? "Checking for updates…" : "Check to see if a newer release is available.", actions: [] });
  }

  const sw = status.supervisor.switch;
  const pending = status.pending_request;
  const target = showVersion(pending?.name ?? sw?.to ?? status.stage.version);

  if (sw?.phase === "switching") {
    return view({ tone: "muted", text: `Restarting to ${target}…`, actions: [] });
  }
  if (pending && !status.supervisor.present && sawSupervised) {
    return view({ tone: "muted", text: `Restarting to ${target}…`, actions: [] });
  }
  if (pending && !status.supervisor.present) {
    return view({
      tone: "warn",
      text: `${target} is ready, but ${UNSUPERVISED}`,
      actions: ["later"],
    });
  }
  if (pending) {
    const n = workingCount(sw?.busy ?? status.busy);
    const text = pending.mode === "now" ? `Restarting to ${target}…` : `${target} ${restartsWhenIdleText(n)}`;
    return view({ tone: "warn", text, actions: pending.mode === "now" ? [] : ["restart_now", "later"] });
  }
  if ((sw?.phase === "rolled_back" || sw?.phase === "failed") && status.stage.phase !== "downloading") {
    const lead =
      sw.phase === "rolled_back"
        ? `The update to ${showVersion(sw.to)} didn't start cleanly, so mads went back to ${showVersion(sw.from) || "the previous version"}.`
        : `The update to ${showVersion(sw.to)} didn't happen.`;
    return view({
      tone: "bad",
      text: sw.detail ? `${lead} ${sw.detail}` : lead,
      actions: status.stage.phase === "staged" ? ["restart_when_idle", "restart_now"] : [],
    });
  }

  const stage = status.stage;
  if (stage.phase === "downloading") {
    return view({
      tone: "warn",
      text: stage.part === "app" ? `Downloading the app for ${showVersion(stage.version)}…` : `Downloading ${showVersion(stage.version)}…`,
      progress: { done: stage.done, total: stage.total },
      actions: [],
    });
  }
  if (stage.phase === "staged" && !status.supervisor.present) {
    // Nothing here would carry out a switch (a source checkout's app.sh):
    // say so instead of offering a restart that does nothing.
    return view({ tone: "warn", text: `${showVersion(stage.version)} is ready, but ${UNSUPERVISED}`, actions: [] });
  }
  if (stage.phase === "staged") {
    return view({
      tone: "ok",
      text: `${showVersion(stage.version)} is ready.`,
      notes: latest?.update_available && latest.latest_version === stage.version ? latest.notes : undefined,
      actions: ["restart_when_idle", "restart_now"],
    });
  }
  if (stage.phase === "failed") {
    return view({
      tone: "bad",
      text: `Download failed: ${stage.detail || "unknown error"}`,
      actions: latest?.update_available ? ["download"] : [],
    });
  }
  if (latest?.update_available) {
    return view({
      tone: "warn",
      text: `Update available ${showVersion(latest.latest_version)}`,
      notes: latest.notes || undefined,
      actions: ["download"],
    });
  }
  if (sw?.phase === "done" && sw.to === status.current_version) {
    // Peers that didn't answer the hello after the switch warn, never block (decision 24).
    const warn = sw.warnings?.length ? ` ${sw.warnings.map((w) => `${w}.`).join(" ")}` : "";
    return view({ tone: warn ? "warn" : "ok", text: `Updated to ${showVersion(sw.to)}.${warn}`, actions: [] });
  }
  if (checking) return view({ tone: "muted", text: "Checking for updates…", actions: [] });
  if (!latest) return view({ tone: "muted", text: "Check to see if a newer release is available.", actions: [] });
  if (latest.detail) return view({ tone: "warn", text: latest.detail, actions: [] });
  return view({ tone: "ok", text: "You’re on the latest release.", actions: [] });
}

/** Why a device without `mads up` can't switch, and what to do (one sentence's end). */
export const UNSUPERVISED =
  "this mads can't switch to it: its services weren't started by `mads up` (a source checkout's scripts/app.sh starts them directly). Quit, then open the installed mads app to finish.";

/** Whether the About card should keep polling /update/status (every 2s). */
export function needsPolling(status: UpdateStatus | null, restarting: boolean): boolean {
  if (restarting) return true;
  if (!status) return false;
  const phase = status.supervisor?.switch?.phase;
  return status.stage?.phase === "downloading" || Boolean(status.pending_request) || phase === "switching" || phase === "waiting_idle";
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
