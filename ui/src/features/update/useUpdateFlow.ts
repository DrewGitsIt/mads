import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../router/client";
import { subscribeToBusHealth } from "../../router/events";
import { getUpdateStatus, setUpdateStatus, useUpdateStatusSnapshot } from "../settings/state/updateStore";
import { needsPolling } from "../settings/state/updateView";
import { getAppBridge } from "../../platform/appBridge";
import { isEditingText, RELOAD_STUCK_MS, reloadKeyHint, reloadReason, reloadWaitMs, servicesChanged, type ReloadReason } from "./reloadPolicy";
import { readKey, writeKey } from "./updateToast";
import { useAppUpdate } from "./useAppUpdate";
import { useBusyTerminals } from "./useBusyTerminals";
import type { AppUpdateAction, AppUpdateState } from "./appUpdateView";
import {
  askedBy,
  countdownLeft,
  fromUpdateStatus,
  requestKey,
  switchInFlight,
  updateOutcome,
  type UpdateFlowState,
  type UpdateOutcome,
} from "./updateFlowState";

/** When the last preload-error reload happened, so a chunk that stays missing can't loop. */
export const PRELOAD_RELOAD_KEY = "mads.preloadReloadAt";
/** The last outcome ("Updated to vX", a rollback) this browser profile has told of, so a reload or a relaunch doesn't tell it twice. */
export const OUTCOME_KEY = "mads.update.outcome";
const PRELOAD_LOOP_GUARD_MS = 30_000;
const RECHECK_THROTTLE_MS = 3000;
/** While a request is pending or a switch is under way: the countdown needs to be seen within a second. */
export const FLOW_POLL_MS = 1000;
/** Otherwise, how often a visible window rereads the local status, so an update asked for from another device is noticed. */
export const IDLE_POLL_MS = 5000;
const COUNTDOWN_TICK_MS = 250;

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
 * useUpdateFlow.
 */
function reloadWindow(): void {
  const bridge = getAppBridge();
  if (bridge?.reload) {
    void bridge.reload().catch(() => window.location.reload());
    return;
  }
  window.location.reload();
}

export interface UseUpdateFlow {
  /** What the status says is happening: waiting, counting down, restarting. */
  flow: UpdateFlowState;
  /** Whole seconds left, while the flow is a countdown. */
  left: number | null;
  /** The notice for this flow (a remote update, the countdown) was dismissed or answered. */
  flowHidden: boolean;
  hideFlow: () => void;
  /** Dock terminals with something running, while counting down (the app relaunch ends them). */
  busyTerminals: number;
  /** The window's "Cancel" on the countdown: withdraws the request. */
  cancelCountdown: () => void;
  /** The services changed under this window and it is about to reload (`reloadKey` once it couldn't). */
  switched: { version: string; by?: string; reloadKey?: string } | null;
  /** What just happened to the update ("Updated to vX", a rollback), until dismissed. */
  outcome: UpdateOutcome | null;
  dismissOutcome: () => void;
  /** The app's own half, for the states that still need saying (it needs a newer app, it can't relaunch). */
  app: AppUpdateState;
  appAct: (a: AppUpdateAction) => void;
}

/**
 * The app-wide update flow's source (docs/RELEASES-DESIGN.md decisions 28-32).
 *
 * Follows /update/status (every second while a request is pending or a switch
 * is under way, every few seconds otherwise: local reads) and turns it into
 * the countdown, the remote-update notice and the restarting screen. It
 * answers the countdown ("proceed" when it reaches zero). It also detects
 * that the services were switched under this window: the version /version
 * reports differs from the one the window booted against. It re-reads that
 * when the event stream comes back after a drop, when the window regains
 * focus, and while a switch is being polled; a failed lazy chunk
 * (vite:preloadError) also means the old bundle is gone. A change schedules a
 * reload (reloadWaitMs: a few seconds, longer while the user is typing).
 */
export function useUpdateFlow(opts: { reload?: () => void } = {}): UseUpdateFlow {
  const reload = opts.reload ?? reloadWindow;
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  const status = useUpdateStatusSnapshot();
  const statusRef = useRef(status);
  statusRef.current = status;
  const [restarting, setRestarting] = useState(false);
  const [switched, setSwitched] = useState<Switched | null>(null);
  const [reloadStuck, setReloadStuck] = useState(false);
  const [outcome, setOutcome] = useState<UpdateOutcome | null>(null);
  const [hidden, setHidden] = useState<readonly string[]>([]);
  const [now, setNow] = useState(() => Date.now());
  const sawSupervised = useRef(false);
  const restartingRef = useRef(false);
  const switchedRef = useRef<Switched | null>(null);
  const answered = useRef(new Set<string>());
  const lastKeyAt = useRef<number | null>(null);
  const lastCheckAt = useRef(0);

  if (switchInFlight(status) && status?.supervisor?.present) sawSupervised.current = true;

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

  // Boot baseline.
  useEffect(() => {
    void checkVersion();
  }, [checkVersion]);

  // The re-read triggers: the stream coming back, the window coming back, a dead chunk.
  useEffect(() => {
    const recheck = () => {
      const at = Date.now();
      if (at - lastCheckAt.current < RECHECK_THROTTLE_MS) return;
      lastCheckAt.current = at;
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

  // Follow the status: closely while something is pending or under way, loosely
  // (a local read) otherwise, so an update another device asked for is noticed.
  const inFlight = needsPolling(status, restarting);
  useEffect(() => {
    const id = setInterval(
      () => {
        if (!inFlight && document.visibilityState === "hidden") return;
        router
          .getUpdateStatus()
          .then((s) => {
            if (!s?.stage || !s.supervisor) return;
            const wasRestarting = restartingRef.current;
            // Not on every idle read: nothing re-renders for an answer that says what it did.
            if (JSON.stringify(s) !== JSON.stringify(getUpdateStatus())) setUpdateStatus(s);
            restartingRef.current = false;
            setRestarting(false);
            if (wasRestarting) void checkVersion();
          })
          .catch(() => {
            if (switchInFlight(statusRef.current) || restartingRef.current) {
              restartingRef.current = true;
              setRestarting(true);
            }
          });
      },
      inFlight ? FLOW_POLL_MS : IDLE_POLL_MS,
    );
    return () => clearInterval(id);
  }, [inFlight, checkVersion]);

  // Any status read (this hook's poll, About's, the indicator's) that comes
  // from services of another version means the switch already happened. A
  // fast switch fits between two polls without one failing, so "a poll
  // failed, then answered" is not enough to notice it (rc.6 to rc.7 test).
  const statusVersion = status?.current_version ?? "";
  useEffect(() => {
    if (statusVersion && bootVersion && statusVersion !== bootVersion) void checkVersion();
  }, [statusVersion, checkVersion]);

  // The reload itself: after a short delay, and not under someone's typing.
  useEffect(() => {
    if (!switched) return;
    let timer: number;
    let stuckTimer: number | undefined;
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
      reloadRef.current();
      // A reload replaces this page, and this timer with it. Still here
      // afterwards means the shell refused: say how to finish by hand.
      stuckTimer = window.setTimeout(() => setReloadStuck(true), RELOAD_STUCK_MS);
    };
    timer = window.setTimeout(tick, 0);
    return () => {
      window.clearTimeout(timer);
      window.clearTimeout(stuckTimer);
    };
  }, [switched]);

  const appUpdate = useAppUpdate(status);

  const flow = fromUpdateStatus(status, { restarting, sawSupervised: sawSupervised.current });

  // The countdown: seconds from the deadline; at zero this window answers "proceed".
  const counting = flow.kind === "countdown";
  useEffect(() => {
    if (!counting) return;
    setNow(Date.now());
    const id = setInterval(() => setNow(Date.now()), COUNTDOWN_TICK_MS);
    return () => clearInterval(id);
  }, [counting]);
  const left = flow.kind === "countdown" ? countdownLeft(flow.deadline, flow.seconds, now) : null;
  const appKind = appUpdate.state.kind;
  const busyTerminals = useBusyTerminals(counting && (appKind === "ready" || appKind === "installing" || appKind === "relaunch"));
  const key = requestKey(status);
  useEffect(() => {
    if (left !== 0 || answered.current.has(key)) return;
    answered.current.add(key);
    router
      .answerUpdateCountdown("proceed")
      .then((s) => s?.stage && s.supervisor && setUpdateStatus(s))
      .catch(() => {
        /* `mads up` goes ahead at the deadline without an answer */
      });
  }, [left, key]);

  const cancelCountdown = useCallback(() => {
    const k = requestKey(statusRef.current);
    answered.current.add(k);
    setHidden((h) => [...h, `countdown/${k}`]);
    router
      .answerUpdateCountdown("cancel")
      .then((s) => s?.stage && s.supervisor && setUpdateStatus(s))
      .catch(() => {});
  }, []);

  const flowNoticeKey = `${flow.kind === "countdown" ? "countdown" : "waiting"}/${key}`;
  const hideFlow = useCallback(() => setHidden((h) => [...h, flowNoticeKey]), [flowNoticeKey]);

  // What just happened, told once per browser profile. Not while the window is
  // about to reload (the new one tells it), and not while a switch is under way.
  const reloading = switched !== null || servicesChanged(bootVersion, status?.current_version ?? null);
  useEffect(() => {
    if (outcome || reloading || flow.kind !== "none") return;
    const o = updateOutcome(status, Date.now());
    if (!o || readKey(OUTCOME_KEY) === o.key) return;
    writeKey(OUTCOME_KEY, o.key);
    setOutcome(o);
  }, [status, outcome, reloading, flow.kind]);
  const dismissOutcome = useCallback(() => setOutcome(null), []);

  return {
    flow,
    left,
    flowHidden: hidden.includes(flowNoticeKey),
    hideFlow,
    busyTerminals,
    cancelCountdown,
    switched: switched ? { version: switched.version, by: switched.by, ...(reloadStuck ? { reloadKey: reloadKeyHint(window.navigator.platform) } : {}) } : null,
    outcome,
    dismissOutcome,
    app: appUpdate.state,
    appAct: appUpdate.act,
  };
}
