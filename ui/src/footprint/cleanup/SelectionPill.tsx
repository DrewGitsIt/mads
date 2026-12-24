import type { FootprintItem } from "../../router/types";
import { formatBytes } from "../shared/format";
import { itemBytes } from "./selection";
import styles from "./Cleanup.module.css";

export interface SelectionPillProps {
  items: readonly FootprintItem[];
  busy?: boolean;
  onClear: () => void;
  onCleanUp: () => void;
}

/** "N selected · X · Clean up…", floating over the canvas while anything is selected. */
export function SelectionPill({
  items,
  busy,
  onClear,
  onCleanUp,
}: SelectionPillProps) {
  if (items.length === 0) return null;
  const bytes = items.reduce((s, i) => s + itemBytes(i), 0);
  return (
    <div
      className={styles.pill}
      role="region"
      aria-label="Selection"
      data-testid="footprint-pill"
    >
      <span>
        <b>{items.length}</b> selected · <b>{formatBytes(bytes)}</b>
      </span>
      <button
        type="button"
        className={styles.pillClear}
        aria-label="Clear selection"
        onClick={onClear}
      >
        ✕
      </button>
      <button
        type="button"
        className={styles.pillGo}
        disabled={busy}
        onClick={onCleanUp}
      >
        Clean up…
      </button>
    </div>
  );
}
