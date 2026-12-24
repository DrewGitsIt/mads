// The Footprint surface's shared header (docs/FOOTPRINT-DESIGN.md
// "Decisions", mockup V1): one number (bytes safe to clean up), one meter
// (safe / look first / keep by disk, keep hatched), a legend that dims each
// class, the freshness line, the view switch and "Recently cleaned".
import type { ReactNode } from "react";
import { SegmentedControl } from "../../components/SegmentedControl/SegmentedControl";
import type { Footprint } from "../../router/types";
import {
  formatAbsoluteStamp,
  formatRelativeStamp,
  useRelativeNow,
} from "../../utils/relativeTime";
import { formatBytes } from "../shared/format";
import {
  SAFETY_COLOR,
  SAFETY_HATCH,
  SAFETY_LABEL,
  SAFETY_ORDER,
} from "../shared/safety";
import { plural } from "../model";
import styles from "./FootprintHeader.module.css";

export type SafetyClass = (typeof SAFETY_ORDER)[number];
export type FootprintViewId = "overview" | "storage" | "history";

/** What the overview's hero says; null numbers while the plan and receipts are loading. */
export interface OverviewSummary {
  cleanedBytes: number | null;
  questions: number | null;
}

export interface FootprintHeaderProps {
  footprint: Footprint;
  busy: boolean;
  error: string | null;
  shown: ReadonlySet<SafetyClass>;
  onToggleClass: (k: SafetyClass) => void;
  view: FootprintViewId;
  onView: (v: FootprintViewId) => void;
  /** The "Recently cleaned" popover. */
  archive: ReactNode;
  /** The hero for the Overview view (bytes cleaned up this week, questions waiting). */
  overview?: OverviewSummary;
}

export function swatchStyle(k: SafetyClass | "checkout") {
  return {
    background: SAFETY_COLOR[k],
    backgroundImage: k === "keep" ? SAFETY_HATCH : undefined,
  };
}

/** Repos whose last fetch (or scan) failed, one line each, for the freshness line's hover. */
export function fetchProblems(footprint: Footprint): string[] {
  const out: string[] = [];
  for (const r of footprint.repos) {
    if (r.error) out.push(`${r.name}: ${r.error}`);
    else if (r.central.fetch_error)
      out.push(`${r.name}: couldn't fetch (${r.central.fetch_error})`);
  }
  return out;
}

export function freshnessText(
  footprint: Footprint,
  busy: boolean,
  now: number,
): string {
  if (busy) {
    const remotes = footprint.repos.filter(
      (r) => r.central.source !== "local_only",
    ).length;
    return remotes > 0 ? `fetching ${plural(remotes, "remote")}…` : "scanning…";
  }
  const stamp = formatRelativeStamp(footprint.scanned_at, now);
  if (!stamp) return "not scanned yet";
  if (stamp === "now") return "updated just now";
  if (/^\d+m$/.test(stamp)) return `updated ${stamp} ago`;
  return `updated ${stamp}`;
}

export function FootprintHeader({
  footprint,
  busy,
  error,
  shown,
  onToggleClass,
  view,
  onView,
  archive,
  overview,
}: FootprintHeaderProps) {
  const now = useRelativeNow();
  const { totals } = footprint;
  const problems = fetchProblems(footprint);
  const meterLabel = SAFETY_ORDER.map(
    (k) => `${SAFETY_LABEL[k]} ${formatBytes(totals[k].bytes)}`,
  ).join(", ");

  return (
    <header className={styles.header}>
      <div className={styles.bar}>
        <SegmentedControl<FootprintViewId>
          aria-label="Footprint view"
          value={view}
          onChange={onView}
          options={[
            { value: "overview", label: "Overview" },
            { value: "storage", label: "Storage" },
            { value: "history", label: "History" },
          ]}
        />
        <span className={styles.barSpacer} />
        {archive}
      </div>
      {view === "overview" ? (
        <div className={styles.top}>
          <div className={styles.hero} data-testid="footprint-hero">
            {overview?.cleanedBytes == null
              ? "…"
              : formatBytes(overview.cleanedBytes)}
            <small>
              cleaned up this week
              {overview?.questions != null && (
                <>
                  {" · "}
                  <b>{overview.questions}</b>{" "}
                  {overview.questions === 1 ? "question" : "questions"} for you
                </>
              )}
            </small>
          </div>
          <div className={styles.legend}>
            <span
              className={styles.fresh}
              tabIndex={problems.length ? 0 : undefined}
              title={formatAbsoluteStamp(footprint.scanned_at)}
              data-testid="footprint-freshness"
            >
              {busy && <span className={styles.spin} aria-hidden />}
              {freshnessText(footprint, busy, now)}
              {problems.length > 0 && (
                <span className={styles.warn}>
                  {" "}
                  · {problems.length} couldn't fetch
                </span>
              )}
              {error && <span className={styles.warn}> · {error}</span>}
              {problems.length > 0 && (
                <span className={styles.problems} role="tooltip">
                  {problems.map((p) => (
                    <span key={p}>{p}</span>
                  ))}
                </span>
              )}
            </span>
          </div>
        </div>
      ) : (
        <div className={styles.top}>
          <div className={styles.hero} data-testid="footprint-hero">
            {formatBytes(totals.safe.bytes)}
            <small>
              safe to clean up ·{" "}
              {plural(totals.safe.items, "branch", "branches")}
            </small>
          </div>
          <div
            className={styles.meter}
            role="img"
            aria-label={`Disk: ${meterLabel}`}
          >
            {SAFETY_ORDER.map((k) => (
              <span
                key={k}
                data-k={k}
                style={{
                  ...swatchStyle(k),
                  flexGrow: totals[k].bytes,
                  opacity: shown.has(k) ? 1 : 0.25,
                }}
              />
            ))}
          </div>
          <div className={styles.legend}>
            {SAFETY_ORDER.map((k) => (
              <button
                key={k}
                type="button"
                className={styles.legendItem}
                aria-pressed={shown.has(k)}
                title={
                  shown.has(k)
                    ? `Dim ${SAFETY_LABEL[k]}`
                    : `Show ${SAFETY_LABEL[k]}`
                }
                onClick={() => onToggleClass(k)}
              >
                <span className={styles.swatch} style={swatchStyle(k)} />
                {SAFETY_LABEL[k]}
                <span className={styles.n}>
                  {formatBytes(totals[k].bytes)} · {totals[k].items}
                </span>
              </button>
            ))}
            <span
              className={styles.fresh}
              tabIndex={problems.length ? 0 : undefined}
              title={formatAbsoluteStamp(footprint.scanned_at)}
              data-testid="footprint-freshness"
            >
              {busy && <span className={styles.spin} aria-hidden />}
              {freshnessText(footprint, busy, now)}
              {problems.length > 0 && (
                <span className={styles.warn}>
                  {" "}
                  · {problems.length} couldn't fetch
                </span>
              )}
              {error && <span className={styles.warn}> · {error}</span>}
              {problems.length > 0 && (
                <span className={styles.problems} role="tooltip">
                  {problems.map((p) => (
                    <span key={p}>{p}</span>
                  ))}
                </span>
              )}
            </span>
          </div>
        </div>
      )}
      {footprint.notes && footprint.notes.length > 0 && (
        <ul className={styles.notes} aria-label="Notes">
          {footprint.notes.map((n) => (
            <li key={n}>{n}</li>
          ))}
        </ul>
      )}
    </header>
  );
}
