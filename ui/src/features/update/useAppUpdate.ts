import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";
import { getAppBridge, inAppShell, type AppInfo, type AppInstallOutcome } from "../../platform/appBridge";
import { router } from "../../router/client";
import type { UpdateStatus } from "../../router/types";
import { setUpdateStatus } from "../settings/state/updateStore";
import {
  deriveAppUpdate,
  describeAppUpdate,
  installFailureMessage,
  NO_LOCAL,
  RELEASES_URL,
  shouldAutoInstall,
  type AppLocal,
  type AppUpdateAction,
  type AppUpdateState,
  type AppUpdateView,
} from "./appUpdateView";

// What this window has done about the app update, and what it knows of the
// shell. Module-level so the app-wide banner and Settings → About, which
// mount separately, tell one story.
let local: AppLocal = NO_LOCAL;
let shell: AppInfo | null | undefined;
let shellLoading = false;
let requiredShellApi = 0;
const tried = new Set<string>();
const listeners = new Set<() => void>();
let snapshot = { local, shell, requiredShellApi };

function emit(): void {
  snapshot = { local, shell, requiredShellApi };
  for (const l of listeners) l();
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

export function resetAppUpdateForTests(): void {
  local = NO_LOCAL;
  shell = undefined;
  shellLoading = false;
  requiredShellApi = 0;
  tried.clear();
  emit();
}

async function loadShell(): Promise<void> {
  if (shell !== undefined || shellLoading) return;
  const bridge = getAppBridge();
  if (!bridge) {
    shell = null;
    emit();
    return;
  }
  shellLoading = true;
  try {
    shell = await bridge.info();
  } catch {
    shell = null;
  }
  shellLoading = false;
  emit();
}

async function loadRequiredShellApi(): Promise<void> {
  try {
    const v = await router.getVersion();
    const n = typeof v.shell_api === "number" ? v.shell_api : 0;
    if (n !== requiredShellApi) {
      requiredShellApi = n;
      emit();
    }
  } catch {
    /* unknown: never a reason to say "needs a newer app" */
  }
}

async function refreshStatus(): Promise<void> {
  try {
    const s = await router.getUpdateStatus();
    if (s?.stage && s.supervisor) setUpdateStatus(s);
  } catch {
    /* the poll will catch up */
  }
}

/** An app without the bridge: the Update Service replaces its file (the answer's error is the reason). */
async function installViaServices(): Promise<AppInstallOutcome> {
  try {
    const s = await router.installAppUpdate();
    if (s?.stage && s.supervisor) setUpdateStatus(s);
    return { ok: true, version: s?.app?.staged_version ?? "" };
  } catch (e) {
    return { ok: false, reason: "failed", message: e instanceof Error ? e.message : "The install didn't start." };
  }
}

async function installStaged(version: string, viaServices: boolean): Promise<void> {
  const bridge = getAppBridge();
  if ((!bridge && !viaServices) || local.installing) return;
  local = { ...local, installing: true, error: null };
  emit();
  try {
    const out = bridge ? await bridge.installStaged() : await installViaServices();
    local = { ...local, installing: false, error: out.ok ? null : { reason: out.reason, message: installFailureMessage(out.reason, out.message), version } };
  } catch (e) {
    local = { ...local, installing: false, error: { reason: "failed", message: e instanceof Error ? e.message : "The install didn't start.", version } };
  }
  emit();
  await refreshStatus(); // the Update Service sees the file on disk: relaunch
}

async function relaunch(): Promise<void> {
  const bridge = getAppBridge();
  if (!bridge) return;
  local = { ...local, relaunching: true };
  emit();
  try {
    await bridge.relaunch();
  } catch {
    local = { ...local, relaunching: false };
    emit();
  }
}

async function downloadApp(): Promise<void> {
  try {
    const s = await router.stageUpdate();
    if (s?.stage && s.supervisor) setUpdateStatus(s);
  } catch {
    /* the status shows what happened */
  }
}

export interface UseAppUpdate {
  /** The running app shell (its own version and kind); null outside the app, undefined until read. */
  shell: AppInfo | null | undefined;
  state: AppUpdateState;
  view: AppUpdateView | null;
  act: (a: AppUpdateAction) => void;
}

/**
 * The app half of the update, for one `status` (the Update Service's
 * /update/status): derive its state, install an AppImage by itself when it
 * is due (shouldAutoInstall), and carry out the actions the view offers.
 */
export function useAppUpdate(status: UpdateStatus | null): UseAppUpdate {
  const snap = useSyncExternalStore(subscribe, () => snapshot, () => snapshot);
  const app = status?.app;
  const servicesVersion = status?.current_version ?? "";

  useEffect(() => {
    void loadShell();
  }, []);
  // The requirement is the running services'; it changes when they switch.
  useEffect(() => {
    void loadRequiredShellApi();
  }, [servicesVersion]);

  const latest = status?.check;
  const state = deriveAppUpdate({
    app,
    shell: snap.shell,
    requiredShellApi: snap.requiredShellApi,
    local: snap.local,
    legacyShell: snap.shell === null && inAppShell(),
    appRelease: latest?.app_update_available && latest.app_release_url ? { url: latest.app_release_url } : null,
  });
  const view = describeAppUpdate(state);

  const stateRef = useRef(state);
  stateRef.current = state;
  const key = app?.staged_version ?? "";
  useEffect(() => {
    if (!key || !shouldAutoInstall({ state, app, servicesVersion, alreadyTried: tried.has(key) })) return;
    tried.add(key);
    void installStaged(key, false);
  });

  const act = useCallback(
    (a: AppUpdateAction) => {
      switch (a) {
        case "install_app":
          tried.add(app?.staged_version ?? "");
          void installStaged(app?.staged_version ?? "", app?.installer === "services");
          break;
        case "relaunch":
          void relaunch();
          break;
        case "download_app":
          void downloadApp();
          break;
        case "get_app":
        case "release_page": {
          const url = describeAppUpdate(stateRef.current)?.releaseUrl ?? app?.release_url ?? RELEASES_URL;
          window.open(url, "_blank", "noreferrer");
          break;
        }
      }
    },
    [app?.staged_version, app?.release_url, app?.installer],
  );

  return { shell: snap.shell, state, view, act };
}
