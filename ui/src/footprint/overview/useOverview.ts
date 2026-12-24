import { useCallback, useEffect, useRef, useState } from "react";
import type { RouterClient } from "../../router/client";
import type {
  Footprint,
  FootprintBag,
  FootprintPlan,
  FootprintReceipt,
} from "../../router/types";
import { WEEK_MS } from "./wording";

export type OverviewClient = Pick<
  RouterClient,
  | "getFootprintPlan"
  | "listFootprintReceipts"
  | "keepFootprintWork"
  | "askFootprintSession"
  | "cleanupFootprint"
  | "restoreFootprintArchive"
  | "undoFootprintReceipt"
>;

/** How often the plan is re-read while any card is waiting on a session's reply. */
export const ASK_POLL_MS = 5000;

export interface OverviewState {
  plan: FootprintPlan | null;
  receipts: FootprintReceipt[] | null;
  error: string | null;
  /** The cards: every bag the plan wants answered. */
  cards: FootprintBag[];
  reload: () => Promise<void>;
}

/** The plan's "Needs you" cards. */
export function cardsOf(plan: FootprintPlan | null): FootprintBag[] {
  return (plan?.bags ?? []).filter((b) => b.tier === "card" && b.card);
}

/**
 * The overview's data: GET /footprint/plan and GET /footprint/receipts (this
 * week). It re-reads whenever `footprint` is a new snapshot, which is how
 * footprint.updated reaches it (useFootprint already coalesces those), and
 * every ASK_POLL_MS while a card is waiting for a reply, stopping when none is.
 */
export function useOverview(
  client: OverviewClient,
  footprint: Footprint | null,
  enabled: boolean,
): OverviewState {
  const [plan, setPlan] = useState<FootprintPlan | null>(null);
  const [receipts, setReceipts] = useState<FootprintReceipt[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const alive = useRef(true);
  const seq = useRef(0);

  const reload = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const since = new Date(Date.now() - WEEK_MS).toISOString();
      const [p, r] = await Promise.all([
        client.getFootprintPlan(),
        client.listFootprintReceipts(since),
      ]);
      if (alive.current && mine === seq.current) {
        setPlan(p);
        setReceipts(r);
        setError(null);
      }
    } catch (e) {
      if (alive.current && mine === seq.current)
        setError(e instanceof Error ? e.message : String(e));
    }
  }, [client]);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  useEffect(() => {
    if (enabled) void reload();
  }, [enabled, footprint, reload]);

  const waiting = cardsOf(plan).some(
    (b) => b.card?.ask_state?.status === "waiting",
  );
  useEffect(() => {
    if (!enabled || !waiting) return;
    const timer = setInterval(() => void reload(), ASK_POLL_MS);
    return () => clearInterval(timer);
  }, [enabled, waiting, reload]);

  return { plan, receipts, error, cards: cardsOf(plan), reload };
}
