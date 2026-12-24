import { useCallback, useState } from "react";
import type {
  FootprintCleanupMode,
  FootprintCleanupPlan,
  FootprintCleanupRequest,
  FootprintCleanupResult,
  FootprintItem,
} from "../../router/types";
import type { FootprintClient } from "../useFootprint";

export type CleanupStage =
  | { kind: "idle" }
  | { kind: "planning"; req: FootprintCleanupRequest }
  | {
      kind: "confirm";
      req: FootprintCleanupRequest;
      plan: FootprintCleanupPlan;
    }
  | {
      kind: "running";
      req: FootprintCleanupRequest;
      plan: FootprintCleanupPlan;
    };

export interface CleanupFlow {
  stage: CleanupStage;
  /** Plans a cleanup of `items` and opens the confirmation; review items set confirm_review. */
  start: (
    mode: FootprintCleanupMode,
    items: readonly FootprintItem[],
  ) => Promise<void>;
  confirm: () => Promise<void>;
  cancel: () => void;
}

/**
 * Plan → confirm → execute (docs/FOOTPRINT-DESIGN.md: every delete asks).
 * The Router re-verifies at both steps; the caller hears the result (or a
 * failure) and re-reads the snapshot.
 */
export function useCleanup(
  client: Pick<FootprintClient, "planFootprintCleanup" | "cleanupFootprint">,
  onResult: (
    mode: FootprintCleanupMode,
    result: FootprintCleanupResult,
  ) => void,
  onError: (message: string) => void,
): CleanupFlow {
  const [stage, setStage] = useState<CleanupStage>({ kind: "idle" });

  const start = useCallback(
    async (mode: FootprintCleanupMode, items: readonly FootprintItem[]) => {
      if (items.length === 0) return;
      const req: FootprintCleanupRequest = {
        mode,
        items: items.map((i) => i.id),
      };
      if (mode === "remove" && items.some((i) => i.safety === "review"))
        req.confirm_review = true;
      setStage({ kind: "planning", req });
      try {
        const plan = await client.planFootprintCleanup(req);
        setStage({ kind: "confirm", req, plan });
      } catch (e) {
        setStage({ kind: "idle" });
        onError(e instanceof Error ? e.message : String(e));
      }
    },
    [client, onError],
  );

  const confirm = useCallback(async () => {
    if (stage.kind !== "confirm") return;
    const { req, plan } = stage;
    setStage({ kind: "running", req, plan });
    try {
      const result = await client.cleanupFootprint(req);
      setStage({ kind: "idle" });
      onResult(req.mode, result);
    } catch (e) {
      setStage({ kind: "idle" });
      onError(e instanceof Error ? e.message : String(e));
    }
  }, [client, stage, onResult, onError]);

  const cancel = useCallback(() => setStage({ kind: "idle" }), []);

  return { stage, start, confirm, cancel };
}
