import { useCallback, useEffect, useRef, useState } from "react";
import { router } from "../../../router/client";
import type { HarnessInventory } from "../../../router/types";

export interface UseHarnesses {
  inventory?: HarnessInventory;
  loading: boolean;
  /** A rescan or pin change in flight. */
  busy: boolean;
  error?: string;
  rescan: () => void;
  pin: (id: string, path: string) => void;
  clearPin: (id: string) => void;
}

/** GET /harnesses plus its rescan and pin actions; each action answers with the new inventory. */
export function useHarnesses(): UseHarnesses {
  const [inventory, setInventory] = useState<HarnessInventory>();
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const mounted = useRef(true);

  const run = useCallback(
    (call: () => Promise<HarnessInventory>, initial = false) => {
      if (initial) setLoading(true);
      else setBusy(true);
      setError(undefined);
      call()
        .then((inv) => mounted.current && setInventory(inv))
        .catch(
          (e: unknown) =>
            mounted.current &&
            setError(e instanceof Error ? e.message : String(e)),
        )
        .finally(() => {
          if (!mounted.current) return;
          setLoading(false);
          setBusy(false);
        });
    },
    [],
  );

  useEffect(() => {
    mounted.current = true;
    run(() => router.getHarnesses(), true);
    return () => {
      mounted.current = false;
    };
  }, [run]);

  return {
    inventory,
    loading,
    busy,
    error,
    rescan: () => run(() => router.rescanHarnesses()),
    pin: (id, path) => run(() => router.pinHarness(id, path)),
    clearPin: (id) => run(() => router.clearHarnessPin(id)),
  };
}
