import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../router/client";
import { subscribeToBusHealth } from "../../router/events";
import { setUpdateStatus, useUpdateStatusSnapshot } from "../settings/state/updateStore";
import { needsPolling } from "../settings/state/updateView";
import { UPDATE_POLL_MS } from "../settings/state/useUpdateCheck";
import { getAppBridge } from "../../platform/appBridge";
import { isEditingText, RELOAD_STUCK_MS, reloadKeyHint, reloadReason, reloadWaitMs, servicesChanged, type ReloadReason } from "./reloadPolicy";
import { openUpdateNotes } from "./openUpdateNotes";
import { readKey, whatsNewOffered, WHATS_NEW_KEY, writeKey } from "./updateToast";
import { useAppUpdate } from "./useAppUpdate";
import type { AppUpdateState } from "./appUpdateView";
import { askedBy, fromUpdateStatus, switchInFlight, type UpdateBannerAction, type UpdateBannerState } from "./updateBannerState";

/** Set just before an update reload, read once after it: the "Updated to vX" confirmation. */
export const UPDATED_FLAG_KEY = "mads.updatedTo";
/** When the last preload-error reload happened, so a chunk that stays missing can't loop. */
export const PRELOAD_RELOAD_KEY = "mads.preloadReloadAt";
const PRELOAD_LOOP_GUARD_MS = 30_000;
const CONFIRMED_MS = 6000;
/** With "What's new" on offer the confirmation stays long enough to reach for it. */
const WHATS_NEW_MS = 20_000;
const RECHECK_THROTTLE_MS = 3000;

// The Router version this window booted against. Module-level so a remount
// (StrictMode, a surface swap) doesn't re-baseline against a switched Router.
let bootVersion: string | null = null;
export function resetBootVersionForTests(): void {
  bootVersion = null;
}

interface Switched {
  version: string;
  at: number;
  reason: ReloadReason;
  /** The paired device that asked for it, from the last status this window read. */
  by?: string;
}

/**
 * Reloads this window. In the app, main reloads it when the shell can
 * (window.mads.app.reload); otherwise the page does, which a shell from
 * before the will-navigate fix silently cancels — hence the stuck check in
 * useUpdateBanner.
 */
function reloadWindow(): void {
  const bridge = getAppBridge();
  if (bridge?.reload) {
    void bridge.reload().catch(() => window.location.reload());
    return;
  }
  window.location.reload();
}

export interface UseUpdateBanner {
  /** The services' half. */
  state: UpdateBannerState;
  /** The app's half; both show in the one banner. */
  app: AppUpdateState;
  act: (a: UpdateBannerAction) => void;
}

/**
 * The app-wide update banner's source (docs/RELEASES-DESIGN.md decision 23).
 *
 * Detects that the services were switched under this window: the version
 * /version reports differs from the one the window booted against. It
 * re-reads that when the event stream comes back after a drop, when the
 * window regains focus, and while a switch is being polled; a failed lazy
 * chunk (vite:preloadError) also means the old bundle is gone. No timer
 * checks anything remote: /version and /update/status are local reads.
 * A change schedules a reload (reloadWaitMs: a few seconds, longer while the
 * user is typing).
 */
export function useUpdateBanner(opts: { reload?: () => void } = {}): UseUpdateBanner {
  const reload = opts.reload ?? reloadWindow;
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  const status = useUpdateStatusSnapshot();
  const statusRef = useRef(status);
  statusRef.current = status;
  const [restarting, setRestarting] = useState(false);
  const [switched, setSwitched] = useState<Switched | null>(null);
  const [reloadStuck, setReloadStuck] = useState(false);
  const [confirmed, setConfirmed] = useState<string | null>(null);
  // The version whose "What's new" this confirmation offers (once per version).
  const [whatsNewFor, setWhatsNewFor] = useState<string | null>(null);
  const sawInFlight = useRef(false);
  const sawSupervised = useRef(false);
  const restartingRef = useRef(false);
  const switchedRef = useRef<Switched | null>(null);
  const lastKeyAt = useRef<number | null>(null);
  const lastCheckAt = useRef(0);

  if (switchInFlight(status)) sawInFlight.current = true;
  if (switchInFlight(status) && status?.supervisor?.present) sawSupervised.current = true;
  if (restarting) sawInFlight.current = true;

  const markSwitched = useCallback((version: string, reason: ReloadReason) => {
    if (switchedRef.current) return;
    if (reason === "preload") {
      // A chunk that is still missing after a reload would loop forever.
      const last = Number(window.sessionStorage.getItem(PRELOAD_RELOAD_KEY) ?? 0);
      if (Date.now() - last < PRELOAD_LOOP_GUARD_MS) return;
    }
    const s = { version, at: Date.now(), reason, by: askedBy(statusRef.current) };
    switchedRef.current = s;
    setSwitched(s);
  }, []);

  const readStatus = useCallback(async () => {
    try {
      const s = await router.getUpdateStatus();
      if (!s?.stage || !s.supervisor) return;
      setUpdateStatus(s);
      restartingRef.current = false;
      setRestarting(false);
    } catch {
      /* the Router is down or too old for the route */
    }
  }, []);

  const checkVersion = useCallback(
    async (preloadError = false) => {
      let current: string | null = null;
      try {
        current = (await router.getVersion()).version || null;
      } catch {
        /* unreachable: no verdict */
      }
      if (bootVersion === null && current && !preloadError) {
        bootVersion = current;
        return;
      }
      const reason = reloadReason({ boot: bootVersion, current, preloadError });
      // A dead chunk at an unchanged version is not "Updated to vX".
      if (reason) markSwitched(servicesChanged(bootVersion, current) ? (current ?? "") : "", reason);
    },
    [markSwitched],
  );

  // Boot baseline, and the post-reload confirmation.
  useEffect(() => {
    const flagged = window.sessionStorage.getItem(UPDATED_FLAG_KEY);
    if (flagged) {
      window.sessionStorage.removeItem(UPDATED_FLAG_KEY);
      setConfirmed(flagged);
    }
    void checkVersion();
  }, [checkVersion]);

  // The confirmation clears itself; longer when it carries "What's new".
  useEffect(() => {
    if (!confirmed) return;
    const t = window.setTimeout(() => setConfirmed(null), whatsNewFor === confirmed ? WHATS_NEW_MS : CONFIRMED_MS);
    return () => window.clearTimeout(t);
  }, [confirmed, whatsNewFor]);

  // Offer "What's new" once per version, as soon as the status says what the notes are.
  useEffect(() => {
    if (!confirmed || whatsNewFor === confirmed) return;
    if (!whatsNewOffered(confirmed, status, readKey(WHATS_NEW_KEY))) return;
    writeKey(WHATS_NEW_KEY, confirmed);
    setWhatsNewFor(confirmed);
  }, [confirmed, status, whatsNewFor]);

  // The re-read triggers: the stream coming back, the window coming back, a dead chunk.
  useEffect(() => {
    const recheck = () => {
      const now = Date.now();
      if (now - lastCheckAt.current < RECHECK_THROTTLE_MS) return;
      lastCheckAt.current = now;
      void checkVersion();
      void readStatus();
    };
    let wasLive: boolean | null = null;
    const unsubHealth = subscribeToBusHealth((h) => {
      const live = h.state === "live";
      if (live && wasLive === false) {
        lastCheckAt.current = 0;
        recheck();
      }
      wasLive = live;
    });
    const onVisible = () => {
      if (document.visibilityState === "visible") recheck();
    };
    const onPreloadError = (e: Event) => {
      e.preventDefault();
      void checkVersion(true);
    };
    const onKey = () => {
      lastKeyAt.current = Date.now();
    };
    window.addEventListener("focus", recheck);
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("vite:preloadError", onPreloadError);
    window.addEventListener("keydown", onKey, true);
    return () => {
      unsubHealth();
      window.removeEventListener("focus", recheck);
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("vite:preloadError", onPreloadError);
      window.removeEventListener("keydown", onKey, true);
    };
  }, [checkVersion, readStatus]);

  // While a switch is pending or under way, follow it (a local read, as in About).
  const polling = needsPolling(status, restarting);
  useEffect(() => {
    if (!polling) return;
    const id = setInterval(() => {
      router
        .getUpdateStatus()
        .then((s) => {
          if (!s?.stage || !s.supervisor) return;
          const wasRestarting = restartingRef.current;
          setUpdateStatus(s);
          restartingRef.current = false;
          setRestarting(false);
          if (wasRestarting) void checkVersion();
        })
        .catch(() => {
          if (switchInFlight(status) || restartingRef.current) {
            restartingRef.current = true;
            setRestarting(true);
          }
        });
    }, UPDATE_POLL_MS);
    return () => clearInterval(id);
  }, [polling, status, checkVersion]);

  // Any status read (this hook's poll, About's, the indicator's) that comes
  // from services of another version means the switch already happened. A
  // fast switch fits between two polls without one failing, so "a poll
  // failed, then answered" is not enough to notice it (rc.6 to rc.7 test).
  const statusVersion = status?.current_version ?? "";
  useEffect(() => {
    if (statusVersion && bootVersion && statusVersion !== bootVersion) void checkVersion();
  }, [statusVersion, checkVersion]);

  // The reload itself: after the banner delay, and not under someone's typing.
  useEffect(() => {
    if (!switched) return;
    let timer: number;
    const tick = () => {
      const wait = reloadWaitMs({
        now: Date.now(),
        switchedAt: switched.at,
        lastKeyAt: lastKeyAt.current,
        editing: isEditingText(document.activeElement),
      });
      if (wait > 0) {
        timer = window.setTimeout(tick, wait);
        return;
      }
      if (switched.reason === "preload") window.sessionStorage.setItem(PRELOAD_RELOAD_KEY, String(Date.now()));
      if (switched.version) window.sessionStorage.setItem(UPDATED_FLAG_KEY, switched.version);
      reloadRef.current();
      // A reload replaces this page, and this timer with it. Still here
      // afterwards means the shell refused: say how to finish by hand.
      stuckTimer = window.setTimeout(() => setReloadStuck(true), RELOAD_STUCK_MS);
    };
    let stuckTimer: number | undefined;
    timer = window.setTimeout(tick, 0);
    return () => {
      window.clearTimeout(timer);
      window.clearTimeout(stuckTimer);
    };
  }, [switched]);

  const appUpdate = useAppUpdate(status);
  const appAct = appUpdate.act;
  const act = useCallback(
    (a: UpdateBannerAction) => {
      if (a === "whats_new") {
        setConfirmed(null);
        return openUpdateNotes();
      }
      if (a !== "restart_now" && a !== "later") return appAct(a);
      const run = a === "restart_now" ? router.applyUpdate("now") : router.cancelUpdate();
      run.then((s) => s?.stage && setUpdateStatus(s)).catch(() => {});
    },
    [appAct],
  );

  let state: UpdateBannerState;
  if (switched) state = {
      kind: "switched",
      version: switched.version,
      by: switched.by,
      ...(reloadStuck ? { reloadKey: reloadKeyHint(window.navigator.platform) } : {}),
    };
  else {
    state = fromUpdateStatus(status, { restarting, sawInFlight: sawInFlight.current, sawSupervised: sawSupervised.current });
    if (state.kind === "none" && confirmed) state = { kind: "confirmed", version: confirmed, ...(whatsNewFor === confirmed ? { whatsNew: true } : {}) };
  }
  return { state, app: appUpdate.state, act };
}
