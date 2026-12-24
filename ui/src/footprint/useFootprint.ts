import { useCallback, useEffect, useRef, useState } from "react";
import { coalesce } from "../router/coalesce";
import { subscribeToEvents } from "../router/events";
import type { RouterClient } from "../router/client";
import type { Envelope, Footprint } from "../router/types";

export type FootprintClient = Pick<
  RouterClient,
  | "getFootprint"
  | "refreshFootprint"
  | "compareFootprint"
  | "planFootprintCleanup"
  | "cleanupFootprint"
  | "listFootprintArchive"
  | "restoreFootprintArchive"
  | "undoFootprintReceipt"
  | "getFootprintPlan"
  | "listFootprintReceipts"
  | "keepFootprintWork"
  | "askFootprintSession"
>;

export type Subscribe = (
  params: { types: string[] },
  onEvent: (env: Envelope) => void,
) => () => void;

/** How often GET /footprint is re-asked while a scan runs (the fallback for a missed footprint.updated). */
export const FOOTPRINT_POLL_MS = 2000;

export interface FootprintState {
  footprint: Footprint | null;
  /** A refresh was asked for and its snapshot hasn't come back yet, or the snapshot says scanning. */
  busy: boolean;
  /** Load or refresh failure, for a quiet line in the header. */
  error: string | null;
  /** Re-reads the snapshot (after a cleanup, a restore, an event). */
  reload: () => Promise<void>;
  /** Asks the Router to fetch remotes and rescan; the snapshot follows. */
  refresh: () => Promise<void>;
}

function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/**
 * The Footprint snapshot, kept current: the last snapshot at once, then a
 * fetch + rescan (POST /footprint/refresh). Re-reads on `footprint.updated`,
 * and — in case that event never arrives (an older Router, a dropped stream)
 * — polls every FOOTPRINT_POLL_MS while the snapshot says `scanning`.
 */
export function useFootprint(
  client: FootprintClient,
  subscribe: Subscribe = subscribeToEvents,
): FootprintState {
  const [footprint, setFootprint] = useState<Footprint | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const alive = useRef(true);
  // Only the newest read may land: an older, slower response must not
  // overwrite a newer snapshot.
  const seq = useRef(0);

  const reload = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const fp = await client.getFootprint();
      if (alive.current && mine === seq.current) {
        setFootprint(fp);
        setError(null);
      }
    } catch (e) {
      if (alive.current && mine === seq.current) setError(message(e));
    }
  }, [client]);

  const refresh = useCallback(async () => {
    setRefreshing(true);
    try {
      await client.refreshFootprint(true);
    } catch (e) {
      if (alive.current) setError(message(e));
    }
    await reload();
    if (alive.current) setRefreshing(false);
  }, [client, reload]);

  useEffect(() => {
    alive.current = true;
    void reload().then(() => (alive.current ? refresh() : undefined));
    return () => {
      alive.current = false;
    };
  }, [reload, refresh]);

  // The event stream replays its whole history on connect, and every scan,
  // cleanup and restore logs a footprint.updated, so a burst of them is the
  // norm at page load. Collapse a burst into one read (router/coalesce.ts).
  useEffect(() => {
    const reads = coalesce(reload);
    const unsubscribe = subscribe({ types: ["footprint.updated"] }, () =>
      reads.request(),
    );
    return () => {
      reads.cancel();
      unsubscribe();
    };
  }, [subscribe, reload]);

  // Every new snapshot that still says `scanning` re-arms the timer.
  useEffect(() => {
    if (!footprint?.scanning) return;
    const timer = setTimeout(() => void reload(), FOOTPRINT_POLL_MS);
    return () => clearTimeout(timer);
  }, [footprint, reload]);

  return {
    footprint,
    busy: refreshing || !!footprint?.scanning,
    error,
    reload,
    refresh,
  };
}
