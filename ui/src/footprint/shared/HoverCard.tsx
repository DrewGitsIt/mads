// The floating card shown on hover over any block, circle or tip (title,
// branch, safety, size, evidence dots, owner, date). Shared with the History
// view. Pointer-events none; positions itself near (x, y) and stays on screen.
import { useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { FootprintItem } from "../../router/types";
import { itemTitle, ownerText, repoNameOfItem } from "../model";
import { EvidenceDots } from "./EvidenceDots";
import { formatBytes, formatShortDate } from "./format";
import {
  REASON_LABEL,
  SAFETY_COLOR,
  SAFETY_HATCH,
  SAFETY_LABEL,
  verdictText,
} from "./safety";
import styles from "./HoverCard.module.css";

export interface HoverCardProps {
  item: FootprintItem;
  /** Viewport coordinates of the pointer; the card positions itself near it and stays on screen. */
  x: number;
  y: number;
  /** Extra line(s) a view adds, e.g. "click to compare" in History. */
  hint?: string;
}

const OFFSET = 16;
const MARGIN = 8;
const WIDTH = 300;

/** Where a card of size w × h goes for a pointer at (x, y): below-right, flipped or clamped to stay in the viewport. */
export function placeCard(
  x: number,
  y: number,
  w: number,
  h: number,
  vw: number,
  vh: number,
): { left: number; top: number } {
  let left = x + OFFSET;
  if (left + w > vw - MARGIN) left = x - OFFSET - w;
  let top = y + OFFSET;
  if (top + h > vh - MARGIN) top = y - OFFSET - h;
  return {
    left: Math.max(MARGIN, Math.min(left, vw - MARGIN - w)),
    top: Math.max(MARGIN, Math.min(top, vh - MARGIN - h)),
  };
}

function reasonsText(item: FootprintItem): string {
  return (item.reasons ?? [])
    .map((r) => {
      const n = item.folder?.dirty ?? 0;
      if (r === "uncommitted" && n > 0)
        return `${n} uncommitted file${n === 1 ? "" : "s"}`;
      return REASON_LABEL[r];
    })
    .join(" · ");
}

export function HoverCard({ item, x, y, hint }: HoverCardProps) {
  const ref = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ w: WIDTH, h: 150 });
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const w = el.offsetWidth || WIDTH;
    const h = el.offsetHeight || 150;
    if (w !== size.w || h !== size.h) setSize({ w, h });
    // Re-measure when the content changes; the size check stops the loop.
  }, [item, hint, size.w, size.h]);
  const pos = placeCard(
    x,
    y,
    size.w,
    size.h,
    window.innerWidth,
    window.innerHeight,
  );
  const reasons = reasonsText(item);
  const where = [repoNameOfItem(item), item.branch, item.folder?.path]
    .filter(Boolean)
    .join(" · ");
  const bytes = item.folder ? formatBytes(item.folder.bytes) : "no folder";

  const card = (
    <div
      ref={ref}
      role="tooltip"
      data-testid="footprint-hover-card"
      className={styles.card}
      style={{ left: pos.left, top: pos.top, width: WIDTH }}
    >
      <div className={styles.title}>{itemTitle(item)}</div>
      <div className={styles.where} title={where}>
        {where}
      </div>
      <div className={styles.row}>
        <span
          className={styles.swatch}
          style={{
            background: SAFETY_COLOR[item.safety],
            backgroundImage: item.safety === "keep" ? SAFETY_HATCH : undefined,
          }}
        />
        <b className={styles.safety}>{SAFETY_LABEL[item.safety]}</b>
        <span className={styles.spacer} />
        <span className={styles.big}>{bytes}</span>
      </div>
      <div className={styles.row}>
        <EvidenceDots item={item} />
        <span>{verdictText(item)}</span>
      </div>
      {reasons && <div className={styles.why}>{reasons}</div>}
      <div className={[styles.row, styles.quiet].join(" ")}>
        {ownerText(item.owner)}
        {item.owner.active ? " · live" : ""} · {formatShortDate(item.tip_at)}
      </div>
      {hint && <div className={styles.hint}>{hint}</div>}
    </div>
  );
  return typeof document === "undefined"
    ? card
    : createPortal(card, document.body);
}
