// One dot per verdict check, in the contract's order (docs/FOOTPRINT-DESIGN.md
// "UI notes"): a pass is filled (safe color; the review color when the only
// pass is "kept by a branch" and that branch needs a look), a fail is an empty
// ring, a check that didn't apply is dim. Shared with the History view.
import type {
  FootprintCheck,
  FootprintCheckId,
  FootprintItem,
} from "../../router/types";
import { CHECK_LABEL, SAFETY_COLOR } from "./safety";
import styles from "./EvidenceDots.module.css";

export interface EvidenceDotsProps {
  item: FootprintItem;
}

export const CHECK_ORDER: FootprintCheckId[] = [
  "ancestor",
  "landed",
  "patch_id",
  "squash",
  "merge_tree",
  "contained",
];

const STATUS_TEXT: Record<FootprintCheck["status"], string> = {
  pass: "passed",
  fail: "failed",
  na: "not applicable",
};

/** The item's checks in contract order; a check the scan didn't report reads "na". */
export function orderedChecks(item: FootprintItem): FootprintCheck[] {
  return CHECK_ORDER.map(
    (id) =>
      item.verdict.checks.find((c) => c.id === id) ?? {
        id,
        status: "na" as const,
      },
  );
}

export function evidenceLabel(item: FootprintItem): string {
  return orderedChecks(item)
    .map(
      (c) =>
        `${CHECK_LABEL[c.id]}: ${STATUS_TEXT[c.status]}${c.detail ? ` (${c.detail})` : ""}`,
    )
    .join("; ");
}

export function EvidenceDots({ item }: EvidenceDotsProps) {
  const label = evidenceLabel(item);
  return (
    <span
      className={styles.dots}
      role="img"
      aria-label={label}
      title={label}
      data-testid="evidence-dots"
    >
      {orderedChecks(item).map((c) => {
        const tone =
          c.status === "pass"
            ? c.id === "contained" && item.safety === "review"
              ? "review"
              : "safe"
            : undefined;
        return (
          <i
            key={c.id}
            className={styles.dot}
            data-check={c.id}
            data-status={c.status}
            data-tone={tone}
            style={tone ? { background: SAFETY_COLOR[tone] } : undefined}
          >
            {c.status === "pass" ? "✓" : ""}
          </i>
        );
      })}
    </span>
  );
}
