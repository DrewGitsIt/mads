import type { UpdateStatus } from "../../router/types";
import { restartsWhenIdleText, showVersion, workingCount } from "../settings/state/updateView";
import { describeAppUpdate, type AppUpdateAction, type AppUpdateState } from "./appUpdateView";

/**
 * What the app-wide update banner is told, as a small pure type. Today it is
 * derived from GET /update/status plus what this window observed
 * (fromUpdateStatus). `by` is the paired device that asked for the update,
 * from the status's request and switch state (`mads up` carries who asked
 * from the request through the switch), so a remote update reads the same as
 * a local one with one more line. It is the same record decision 26's
 * update.* events are written from.
 */
export type UpdateBannerState =
  | { kind: "none" }
  | { kind: "pending"; version: string; working: number; supervised: boolean; by?: string }
  | { kind: "restarting"; version: string; by?: string }
  /** `reloadKey` is set once the window failed to reload itself: the user finishes it with that key. */
  | { kind: "switched"; version: string; by?: string; reloadKey?: string }
  | { kind: "rolled_back"; version: string; reason?: string; by?: string }
  | { kind: "confirmed"; version: string }
  /** The Electron app's own update (appUpdateView.ts): ready, installing, relaunch, failed, or needed. */
  | { kind: "app"; app: AppUpdateState };

export type UpdateBannerAction = "restart_now" | "later" | AppUpdateAction;

export interface UpdateBannerView {
  tone: "warn" | "bad" | "info" | "ok";
  title: string;
  description?: string;
  actions: UpdateBannerAction[];
  dismissible: boolean;
}

const stagedBy = (by?: string) => (by ? `Staged by ${by}.` : undefined);

/** The banner's copy and buttons for a state; null for none. Every state is a test row. */
export function describeUpdateBanner(state: UpdateBannerState): UpdateBannerView | null {
  switch (state.kind) {
    case "none":
      return null;
    case "pending": {
      const v = showVersion(state.version);
      if (!state.supervised) {
        return {
          tone: "warn",
          title: `mads ${v} ready`,
          description: [`Restart mads to finish (its services weren't started by mads up).`, stagedBy(state.by)].filter(Boolean).join(" "),
          actions: ["later"],
          dismissible: true,
        };
      }
      return {
        tone: "warn",
        title: `mads ${v} ready — ${restartsWhenIdleText(state.working)}`,
        description: stagedBy(state.by),
        actions: ["restart_now", "later"],
        dismissible: true,
      };
    }
    case "restarting":
      return {
        tone: "info",
        title: state.version ? `Updating mads to ${showVersion(state.version)}…` : "Updating mads…",
        description: stagedBy(state.by),
        actions: [],
        dismissible: false,
      };
    case "switched": {
      const done = state.version ? `Updated to ${showVersion(state.version)}` : "Updated";
      if (state.reloadKey) {
        return {
          tone: "warn",
          title: `${done} — press ${state.reloadKey} to finish`,
          description: ["This window couldn't reload itself.", stagedBy(state.by)].filter(Boolean).join(" "),
          actions: [],
          dismissible: false,
        };
      }
      return {
        tone: "ok",
        title: `${done} — reloading`,
        description: stagedBy(state.by),
        actions: [],
        dismissible: false,
      };
    }
    case "rolled_back":
      return {
        tone: "bad",
        title: `Update to ${showVersion(state.version)} failed and was rolled back${state.reason ? `: ${state.reason}` : ""}`,
        description: stagedBy(state.by),
        actions: [],
        dismissible: true,
      };
    case "confirmed":
      return { tone: "ok", title: `Updated to ${showVersion(state.version)}`, actions: [], dismissible: false };
    case "app": {
      const v = describeAppUpdate(state.app);
      if (!v || !v.banner) return null;
      return {
        tone: v.tone,
        title: v.title,
        description: v.description,
        actions: v.actions,
        // An app the services can't work without stays until it is dealt with.
        dismissible: state.app.kind !== "needs_newer" && state.app.kind !== "installing" && state.app.kind !== "relaunching",
      };
    }
  }
}

/**
 * What the banner shows: a services switch (pending, restarting, switched,
 * rolled back, confirmed) outranks the app's own update, which shows once
 * the services are settled, and always when the services can't work without it.
 */
export function withAppUpdate(state: UpdateBannerState, app: AppUpdateState): UpdateBannerState {
  if (app.kind === "none") return state;
  if (app.kind === "needs_newer" && state.kind !== "restarting" && state.kind !== "switched") return { kind: "app", app };
  if (state.kind === "none" || state.kind === "confirmed") return describeAppUpdate(app)?.banner ? { kind: "app", app } : state;
  return state;
}

/**
 * The state the Router's own status implies. `restarting` is this window
 * seeing the Router stop answering mid-switch; `sawInFlight` is whether this
 * window has seen a switch pending or under way (a rollback from long ago, or
 * from before the window opened, is the About card's to show, not a banner).
 */
/** The name of the paired device that asked for the update the status shows, if one did. */
export function askedBy(status: UpdateStatus | null): string | undefined {
  return status?.pending_request?.by?.name || status?.supervisor?.switch?.by?.name || undefined;
}

export function fromUpdateStatus(
  status: UpdateStatus | null,
  ctx: { restarting: boolean; sawInFlight: boolean },
): UpdateBannerState {
  if (!status || !status.supervisor) return ctx.restarting ? { kind: "restarting", version: "" } : { kind: "none" };
  const sw = status.supervisor.switch;
  const pending = status.pending_request;
  const version = pending?.name ?? sw?.to ?? status.stage.version ?? "";
  const by = askedBy(status);
  if (ctx.restarting || sw?.phase === "switching" || (pending && pending.mode === "now" && status.supervisor.present)) {
    return { kind: "restarting", version, by };
  }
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
  return Boolean(status?.pending_request) || phase === "switching" || phase === "waiting_idle";
}
