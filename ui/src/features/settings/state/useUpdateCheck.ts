import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../../router/client";
import { getAppBridge } from "../../../platform/appBridge";
import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";
import { installFailureMessage } from "../../update/appUpdateView";
import { needsPolling } from "./updateView";
import { setUpdateStatus } from "./updateStore";

export const UPDATE_POLL_MS = 2000;

export interface UseUpdateCheck {
  currentVersion: string;
  status: UpdateStatus | null;
  /** The newest check made from this view; null until one finishes. */
  result: UpdateCheckResult | null;
  checking: boolean;
  /** The Router stopped answering during a switch; it is restarting. */
  restarting: boolean;
  /** A switch `mads up` was carrying out was seen: its supervisor missing later is a handoff, not a failure. */
  sawSupervised: boolean;
  /** A download or switch request is in flight. */
  acting: boolean;
  error: string | null;
  check: () => void;
  /** Starts the download again (after a failed one). */
  download: () => void;
  /**
   * The one Update button (decision 28): what may prompt (the app package's
   * password) runs now, at the click, then the request goes in to wait for
   * idle (decision 29). Not downloaded yet: downloads first, then does that.
   */
  update: () => void;
  /** Withdraws the request: the update waits no more. */
  cancel: () => void;
}

/**
 * Settings → About's update flow (docs/RELEASES-DESIGN.md decisions 15-16).
 *
 * POST /update/check reaches the release manifest, so this view runs it only
 * when the section opens (once) and on the button; the Update Service's own
 * daily check is not driven from here. GET
 * /update/status is local; it is read on open, after each action, and every
 * 2s only while a download or a switch is in progress. A poll that fails
 * while a switch is under way means the Router is restarting: that is shown
 * as "restarting", and polling continues until it answers.
 */
export function useUpdateCheck(opts: { checkOnOpen?: boolean } = {}): UseUpdateCheck {
  const { checkOnOpen = true } = opts;
  const [currentVersion, setCurrentVersion] = useState("");
  const [status, setStatusState] = useState<UpdateStatus | null>(null);
  const [result, setResult] = useState<UpdateCheckResult | null>(null);
  const [checking, setChecking] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const [acting, setActing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const mounted = useRef(true);
  const started = useRef(false);

  const applyStatus = useCallback((s: UpdateStatus) => {
    // An older Router without the route answers something else; ignore it.
    if (!mounted.current || !s?.stage || !s.supervisor) return;
    setStatusState(s);
    setUpdateStatus(s);
    setRestarting(false);
  }, []);

  const refresh = useCallback(async () => {
    try {
      applyStatus(await router.getUpdateStatus());
    } catch {
      /* the status is a convenience; the check's own result still shows */
    }
  }, [applyStatus]);

  const check = useCallback(() => {
    setChecking(true);
    setError(null);
    router
      .checkForUpdate()
      .then((r) => {
        if (mounted.current) setResult(r);
      })
      .catch((e: unknown) => {
        if (mounted.current) setError(e instanceof Error ? e.message : "Couldn’t reach the Router to check.");
      })
      .then(refresh)
      .finally(() => {
        if (mounted.current) setChecking(false);
      });
  }, [refresh]);

  useEffect(() => {
    mounted.current = true;
    router
      .getVersion()
      .then((info) => {
        if (mounted.current) setCurrentVersion(info.version);
      })
      .catch(() => {});
    if (!started.current) {
      started.current = true;
      if (checkOnOpen) check();
      else void refresh();
    }
    return () => {
      mounted.current = false;
    };
  }, [check, refresh, checkOnOpen]);

  // Poll only while something is in progress.
  const polling = needsPolling(status, restarting);
  const sawSupervised = useRef(false);
  if (status?.supervisor?.present && (status.pending_request || status.supervisor.switch?.phase === "switching" || status.supervisor.switch?.phase === "countdown" || status.supervisor.switch?.phase === "waiting_idle")) sawSupervised.current = true;
  const wasSwitching = useRef(false);
  wasSwitching.current = Boolean(status?.pending_request) || status?.supervisor.switch?.phase === "switching";
  useEffect(() => {
    if (!polling) return;
    const id = setInterval(() => {
      router
        .getUpdateStatus()
        .then(applyStatus)
        .catch(() => {
          if (mounted.current && wasSwitching.current) setRestarting(true);
        });
    }, UPDATE_POLL_MS);
    return () => clearInterval(id);
  }, [polling, applyStatus]);

  const act = useCallback(
    (run: () => Promise<UpdateStatus>) => {
      setActing(true);
      setError(null);
      run()
        .then(applyStatus)
        .catch((e: unknown) => {
          if (mounted.current) setError(e instanceof Error ? e.message : "That didn’t work.");
        })
        .finally(() => {
          if (mounted.current) setActing(false);
        });
    },
    [applyStatus],
  );

  const download = useCallback(() => act(() => router.stageUpdate()), [act]);
  const cancel = useCallback(() => act(() => router.cancelUpdate()), [act]);

  const statusRef = useRef(status);
  statusRef.current = status;
  const wantUpdate = useRef(false);
  const runUpdate = useCallback(async () => {
    setActing(true);
    setError(null);
    try {
      // Before the wait: a prompt that came minutes later, after the countdown, would be a surprise.
      const prepared = await getAppBridge()?.prepareUpdate?.();
      if (prepared && !prepared.ok) {
        if (mounted.current) setError(installFailureMessage(prepared.reason, prepared.message));
        return;
      }
      applyStatus(await router.applyUpdate("when_idle"));
    } catch (e) {
      if (mounted.current) setError(e instanceof Error ? e.message : "That didn’t work.");
    } finally {
      if (mounted.current) setActing(false);
    }
  }, [applyStatus]);
  const update = useCallback(() => {
    if (statusRef.current?.stage.phase === "staged") {
      void runUpdate();
      return;
    }
    // Automatic downloads are off: this click downloads, and the update follows once it is there.
    wantUpdate.current = true;
    download();
  }, [runUpdate, download]);
  const stagePhase = status?.stage.phase;
  useEffect(() => {
    if (!wantUpdate.current) return;
    if (stagePhase === "staged") {
      wantUpdate.current = false;
      void runUpdate();
    } else if (stagePhase === "failed") {
      wantUpdate.current = false;
    }
  }, [stagePhase, runUpdate]);

  return { currentVersion, status, result, checking, restarting, sawSupervised: sawSupervised.current, acting, error, check, download, update, cancel };
}
