// Compare strip under the unfolded lane: A | only A / shared / only B | B.
import type { FootprintCompare, FootprintItem } from "../../router/types";
import { formatBytes, formatShortDate } from "../shared/format";
import { SAFETY_LABEL } from "../shared/safety";
import { isCheckout } from "./layout";
import styles from "./HistoryView.module.css";

export type CompareState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ok"; data: FootprintCompare }
  | { status: "error"; message: string };

export interface CompareStripProps {
  a?: FootprintItem;
  b?: FootprintItem;
  state: CompareState;
  onRetry: () => void;
}

function Side({ item, tag }: { item: FootprintItem; tag: "a" | "b" }) {
  const size = isCheckout(item)
    ? "checked out"
    : formatBytes(item.folder?.bytes);
  return (
    <div
      className={`${styles.side} ${tag === "b" ? styles.sideB : ""}`}
      data-testid={`compare-${tag}`}
    >
      <span
        className={`${styles.tag} ${tag === "a" ? styles.tagA : styles.tagB}`}
      >
        {tag.toUpperCase()}
      </span>
      <span className={styles.sideName} title={item.subject}>
        {item.subject || item.branch}
      </span>
      <span className={styles.sideMeta}>
        {item.branch} · {SAFETY_LABEL[item.safety]} · {size}
      </span>
    </div>
  );
}

export function CompareStrip({ a, b, state, onRetry }: CompareStripProps) {
  if (!a)
    return (
      <div className={styles.compare} data-testid="compare-strip">
        <div className={styles.compareEmpty}>
          Click a tip to start a comparison, then another to compare. Click
          empty space to clear.
        </div>
      </div>
    );
  let mid;
  if (!b) mid = <div className={styles.partNote}>pick B</div>;
  else if (state.status === "error")
    mid = (
      <div className={styles.compareError} role="alert">
        Couldn't compare: {state.message}{" "}
        <button type="button" className={styles.linkButton} onClick={onRetry}>
          Retry
        </button>
      </div>
    );
  else if (state.status !== "ok")
    mid = <div className={styles.partNote}>comparing…</div>;
  else {
    const d = state.data;
    mid = (
      <>
        <div className={styles.bar} aria-hidden>
          <span
            style={{ flex: d.only_a || 0.001, background: "var(--accent)" }}
          />
          <span style={{ flex: d.shared || 0.001, background: "var(--bg4)" }} />
          <span
            style={{ flex: d.only_b || 0.001, background: "var(--info)" }}
          />
        </div>
        <div className={styles.nums} data-testid="compare-counts">
          <span>{d.only_a} only in A</span>
          <span>{d.shared} shared</span>
          <span>{d.only_b} only in B</span>
        </div>
        <div className={styles.partNote}>
          {d.part_at
            ? `part ${formatShortDate(d.part_at)}`
            : "no shared history"}{" "}
          · counts exclude main's history
        </div>
      </>
    );
  }
  return (
    <div
      className={styles.compare}
      data-testid="compare-strip"
      aria-live="polite"
    >
      <Side item={a} tag="a" />
      <div className={styles.mid}>{mid}</div>
      {b ? <Side item={b} tag="b" /> : <div />}
    </div>
  );
}
