import type { UpdateStatus } from "../../router/types";
import { restartsWhenIdleText, showVersion, workingCount } from "../settings/state/updateView";
import { describeAppUpdate, type AppUpdateAction, type AppUpdateState } from "./appUpdateView";

/**
 * What the app-wide update banner is told about the services, as a small
 * pure type. Today it is derived from GET /update/status plus what this
 * window observed (fromUpdateStatus). `by` is the paired device that asked
 * for the update, from the status's request and switch state (`mads up`
 * carries who asked from the request through the switch), so a remote update
 * reads the same as a local one with one more line. It is the same record
 * decision 26's update.* events are written from.
 *
 * The app's own update (appUpdateView.ts) is the banner's second step, told
 * separately: one banner, two steps (describeUpdateBanner).
 */
export type UpdateBannerState =
  | { kind: "none" }
  | { kind: "pending"; version: string; working: number; supervised: boolean; by?: string }
  | { kind: "restarting"; version: string; by?: string }
  /** `reloadKey` is set once the window failed to reload itself: the user finishes it with that key. */
  | { kind: "switched"; version: string; by?: string; reloadKey?: string }
  | { kind: "rolled_back"; version: string; reason?: string; by?: string }
  /** `whatsNew`: the release notes are known and haven't been offered for this version yet. */
  | { kind: "confirmed"; version: string; whatsNew?: boolean };

export type UpdateBannerAction = "later" | "whats_new" | AppUpdateAction;

type Tone = "warn" | "bad" | "info" | "ok";

/** One half of the update: the services, or the app. `tone` says how it is going. */
export interface UpdateStep {
  name: "Services" | "App";
  text: string;
  tone: Tone;
  actions: UpdateBannerAction[];
}

export interface UpdateBannerView {
  tone: Tone;
  title: string;
  /** Who asked, when a paired device did. */
  description?: string;
  steps: UpdateStep[];
  dismissible: boolean;
}

const startedFrom = (by?: string) => (by ? `Started from ${by}.` : undefined);
const capitalize = (t: string) => t.charAt(0).toUpperCase() + t.slice(1);

/** The services' step, or null when there is no update to speak of. */
function servicesStep(state: UpdateBannerState): UpdateStep | null {
  const step = (text: string, tone: Tone, actions: UpdateBannerAction[] = []): UpdateStep => ({ name: "Services", text, tone, actions });
  switch (state.kind) {
    case "none":
      return null;
    case "pending":
      return state.supervised
        ? step(capitalize(restartsWhenIdleText(state.working)), "warn", ["later"])
        : step("Can't switch here: these services weren't started by mads up. Quit, then open the installed mads app to finish.", "warn", ["later"]);
    case "restarting":
      return step("Restarting…", "info");
    case "switched":
      return state.reloadKey
        ? step(`Updated. Press ${state.reloadKey} to reload this window.`, "warn")
        : step("Updated. Reloading this window…", "ok");
    case "rolled_back":
      return step(`Didn't start, so mads went back to the old version${state.reason ? `: ${state.reason}` : ""}.`, "bad");
    case "confirmed":
      return step("Updated.", "ok", state.whatsNew ? ["whats_new"] : []);
  }
}

/** The app's step: what is left for this shell to do, in a line. */
function appStep(app: AppUpdateState, servicesInPlay: boolean): UpdateStep | null {
  const v = describeAppUpdate(app);
  if (!v) return null;
  // The quieter states (an AppImage already downloaded, a link to a newer app) are worth a line only beside an update under way.
  const quiet = app.kind === "ready" && app.mode === "auto";
  if (!v.banner && !(servicesInPlay && (quiet || app.kind === "legacy"))) return null;
  const step = (text: string, tone: Tone): UpdateStep => ({ name: "App", text, tone, actions: v.actions });
  switch (app.kind) {
    case "ready":
      return app.mode === "auto" ? step("Downloaded. It installs once mads has updated.", "info") : step(`${showVersion(app.version)} is ready to install. ${v.description ?? ""}`.trim(), "warn");
    case "installing":
      return step("Installing…", "info");
    case "relaunch":
      return step(`${app.version ? `${showVersion(app.version)} is installed. ` : ""}Relaunch to finish.`, "warn");
    case "relaunching":
      return step("Relaunching…", "info");
    case "reopen":
      return step(`${app.version ? `${showVersion(app.version)} is installed. ` : ""}Quit and reopen mads to finish.`, "warn");
    case "failed":
      return step(`Didn't install: ${app.message}`, "bad");
    case "legacy":
      return step(app.needed ? "This app is too old for this version. It can't update itself." : "A newer app is out. This one can't update itself.", "warn");
    case "needs_newer":
      return step(v.description ?? "This version of mads needs a newer app.", "warn");
    default:
      return step(v.title, v.tone);
  }
}

const RANK: Record<Tone, number> = { ok: 0, info: 1, warn: 2, bad: 3 };

/**
 * The banner's copy for a state: one banner for the whole update, with the
 * services step and (when the shell has one to take) the app step. Every
 * state is a test row.
 */
export function describeUpdateBanner(state: UpdateBannerState, app: AppUpdateState = { kind: "none" }): UpdateBannerView | null {
  const services = servicesStep(state);
  const appPart = appStep(app, services !== null && state.kind !== "confirmed");
  const steps = [services, appPart].filter((s): s is UpdateStep => s !== null);
  if (steps.length === 0) return null;
  const tone = steps.reduce<Tone>((worst, s) => (RANK[s.tone] > RANK[worst] ? s.tone : worst), "ok");
  const by = state.kind === "none" || state.kind === "confirmed" ? undefined : state.by;
  const dismissible =
    state.kind !== "restarting" &&
    state.kind !== "switched" &&
    state.kind !== "confirmed" &&
    app.kind !== "needs_newer" &&
    app.kind !== "installing" &&
    app.kind !== "relaunching" &&
    !(app.kind === "legacy" && app.needed);
  return { tone, title: title(state, app, tone), description: startedFrom(by), steps, dismissible };
}

function title(state: UpdateBannerState, app: AppUpdateState, tone: Tone): string {
  if (state.kind === "none") {
    // The app alone: a services update isn't part of the story.
    if (app.kind === "needs_newer" || (app.kind === "legacy" && app.needed)) return "This version of mads needs a newer app";
    if (app.kind === "reopen") return "Reopen mads to finish updating the app";
    return "Updating the mads app";
  }
  const v = "version" in state && state.version ? ` to ${showVersion(state.version)}` : "";
  if (state.kind === "rolled_back") return `The update${v} didn't work`;
  return tone === "ok" ? `Updated${v}` : `Updating mads${v}`;
}

/**
 * The state the Router's own status implies. `restarting` is this window
 * seeing the Router stop answering mid-switch; `sawInFlight` is whether this
 * window has seen a switch pending or under way (a rollback from long ago, or
 * from before the window opened, is the About card's to show, not a banner).
 * `sawSupervised` is whether it saw one that `mads up` was carrying out:
 * the supervisor is then only between one version and the next if it is
 * missing now, which is a restart, not a failure to start one.
 */
/** The name of the paired device that asked for the update the status shows, if one did. */
export function askedBy(status: UpdateStatus | null): string | undefined {
  return status?.pending_request?.by?.name || status?.supervisor?.switch?.by?.name || undefined;
}

export function fromUpdateStatus(
  status: UpdateStatus | null,
  ctx: { restarting: boolean; sawInFlight: boolean; sawSupervised?: boolean },
): UpdateBannerState {
  if (!status || !status.supervisor) return ctx.restarting ? { kind: "restarting", version: "" } : { kind: "none" };
  const sw = status.supervisor.switch;
  const pending = status.pending_request;
  const version = pending?.name ?? sw?.to ?? status.stage.version ?? "";
  const by = askedBy(status);
  if (ctx.restarting || sw?.phase === "switching" || sw?.phase === "countdown" || (pending && pending.mode === "now" && status.supervisor.present)) {
    return { kind: "restarting", version, by };
  }
  // A switch `mads up` was carrying out, with no `mads up` to be seen: it is between
  // versions (the new one hasn't written its state yet), not a mads that was never supervised.
  if (pending && !status.supervisor.present && ctx.sawSupervised) return { kind: "restarting", version, by };
  if (pending) {
    return {
      kind: "pending",
      version,
      working: workingCount(sw?.busy ?? status.busy),
      supervised: status.supervisor.present,
      by,
    };
  }
  if ((sw?.phase === "rolled_back" || sw?.phase === "failed") && ctx.sawInFlight) {
    return { kind: "rolled_back", version: sw.to ?? "", reason: sw.detail || undefined, by };
  }
  return { kind: "none" };
}

/** Whether the status shows a switch pending or under way. */
export function switchInFlight(status: UpdateStatus | null): boolean {
  const phase = status?.supervisor?.switch?.phase;
  return Boolean(status?.pending_request) || phase === "switching" || phase === "countdown" || phase === "waiting_idle";
}
