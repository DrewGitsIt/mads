import { ConfirmDialog } from "../../components/ConfirmDialog/ConfirmDialog";
import type { FootprintItem } from "../../router/types";
import type { CleanupFlow } from "./useCleanup";
import { planWording } from "./wording";
import styles from "./Cleanup.module.css";

export interface CleanupDialogProps {
  flow: CleanupFlow;
  byId: ReadonlyMap<string, FootprintItem>;
}

/** The confirmation every Footprint delete goes through, worded from the Router's plan. */
export function CleanupDialog({ flow, byId }: CleanupDialogProps) {
  const { stage } = flow;
  if (stage.kind !== "confirm" && stage.kind !== "running") return null;
  const w = planWording(stage.plan, byId);
  const running = stage.kind === "running";
  return (
    <ConfirmDialog
      open
      title={w.title}
      confirmLabel={running ? "Working…" : w.confirmLabel}
      confirmDisabled={w.empty || running}
      onConfirm={() => void flow.confirm()}
      onCancel={flow.cancel}
      description={
        <div
          className={styles.dialogBody}
          data-testid="footprint-cleanup-dialog"
        >
          <p>{w.summary}</p>
          {w.archive && <p className={styles.quiet}>{w.archive}</p>}
          {w.discards && <p className={styles.warnBox}>{w.discards}</p>}
          {w.dependents && <p className={styles.callout}>{w.dependents}</p>}
          {w.skipped.length > 0 && (
            <div>
              <p className={styles.quiet}>Won't touch {w.skipped.length}:</p>
              <ul className={styles.skipped}>
                {w.skipped.map((s) => (
                  <li key={s}>{s}</li>
                ))}
              </ul>
            </div>
          )}
        </div>
      }
    />
  );
}
