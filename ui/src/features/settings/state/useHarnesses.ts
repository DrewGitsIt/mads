import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../../router/client";
import type { HarnessInventory, HarnessLatest, HarnessUpdateAction, HarnessUpdateJob } from "../../../router/types";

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
    run(() => router.getHarnesses(), true);
    // The background check: never blocks the card, and a failure just
    // leaves "update available" unknown.
    router
      .getHarnessLatest()
      .then((l) => mounted.current && setLatest(l && typeof l === "object" ? l : {}))
      .catch(() => {});
    return () => {
      mounted.current = false;
    };
  }, [run]);

  // Long-polls the update action: the Router answers when it changes (or
  // after its long-poll window), so no timer is needed between reads.
  const follow = useCallback(
    (id: string, action: HarnessUpdateAction) => {
      router
        .getHarnessUpdate(id, action.id, action.version)
        .then((next) => {
          if (!mounted.current) return;
          setUpdates((u) => ({ ...u, [id]: next.job }));
          if (next.ended) run(() => router.getHarnesses());
          else follow(id, next);
        })
        .catch((e: unknown) => mounted.current && setError(e instanceof Error ? e.message : String(e)));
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
        .then((action) => {
          if (!mounted.current) return;
          setUpdates((u) => ({ ...u, [id]: action.job }));
          follow(id, action);
        })
        .catch((e: unknown) => mounted.current && setError(e instanceof Error ? e.message : String(e)));
    },
  };
}
