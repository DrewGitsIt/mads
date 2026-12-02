import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../../router/client";
import type { HarnessInventory, HarnessLatest, HarnessUpdateJob } from "../../../router/types";

/** How often a running update's status is read. */
const UPDATE_POLL_MS = 1500;

export interface UseHarnesses {
  inventory?: HarnessInventory;
  loading: boolean;
  /** A rescan or pin change in flight. */
  busy: boolean;
  error?: string;
  /** Newest released version per harness id, once the background check answers. */
  latest: Record<string, HarnessLatest>;
  /** The latest update job per harness id, running or finished. */
  updates: Record<string, HarnessUpdateJob>;
  rescan: () => void;
  pin: (id: string, path: string) => void;
  clearPin: (id: string) => void;
  /** Runs the harness's update command: only ever called from an explicit click. */
  update: (id: string) => void;
}

/**
 * GET /harnesses plus its rescan, pin and update actions. Mounting also asks
 * for the newest released versions in the background (decision 7: opening
 * Settings may check; installing never happens without a click).
 */
export function useHarnesses(): UseHarnesses {
  const [inventory, setInventory] = useState<HarnessInventory>();
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [latest, setLatest] = useState<Record<string, HarnessLatest>>({});
  const [updates, setUpdates] = useState<Record<string, HarnessUpdateJob>>({});
  const mounted = useRef(true);
  const timers = useRef(new Set<number>());

  const run = useCallback((call: () => Promise<HarnessInventory>, initial = false) => {
    if (initial) setLoading(true);
    else setBusy(true);
    setError(undefined);
    call()
      .then((inv) => mounted.current && setInventory(inv))
      .catch((e: unknown) => mounted.current && setError(e instanceof Error ? e.message : String(e)))
      .finally(() => {
        if (!mounted.current) return;
        setLoading(false);
        setBusy(false);
      });
  }, []);

  useEffect(() => {
    mounted.current = true;
    const pending = timers.current;
    run(() => router.getHarnesses(), true);
    // The background check: never blocks the card, and a failure just
    // leaves "update available" unknown.
    router
      .getHarnessLatest()
      .then((l) => mounted.current && setLatest(l && typeof l === "object" ? l : {}))
      .catch(() => {});
    return () => {
      mounted.current = false;
      pending.forEach((t) => window.clearTimeout(t));
      pending.clear();
    };
  }, [run]);

  const poll = useCallback(
    (id: string) => {
      const t = window.setTimeout(() => {
        timers.current.delete(t);
        router
          .getHarnessUpdate(id)
          .then((job) => {
            if (!mounted.current) return;
            setUpdates((u) => ({ ...u, [id]: job }));
            if (job.state === "running") poll(id);
            else run(() => router.getHarnesses());
          })
          .catch((e: unknown) => mounted.current && setError(e instanceof Error ? e.message : String(e)));
      }, UPDATE_POLL_MS);
      timers.current.add(t);
    },
    [run],
  );

  return {
    inventory,
    loading,
    busy,
    error,
    latest,
    updates,
    rescan: () => run(() => router.rescanHarnesses()),
    pin: (id, path) => run(() => router.pinHarness(id, path)),
    clearPin: (id) => run(() => router.clearHarnessPin(id)),
    update: (id) => {
      setError(undefined);
      router
        .startHarnessUpdate(id)
        .then((job) => {
          if (!mounted.current) return;
          setUpdates((u) => ({ ...u, [id]: job }));
          poll(id);
        })
        .catch((e: unknown) => mounted.current && setError(e instanceof Error ? e.message : String(e)));
    },
  };
}
