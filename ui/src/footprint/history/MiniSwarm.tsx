// A folded lane: V2-style mini swarm on the shared Time axis — one circle per
// item at its tip time, area = folder bytes, ring when no folder.
import { useMemo } from "react";
import type { FootprintItem } from "../../router/types";
import { tipColor } from "./colors";
import { swarm, tipMark, type XScale } from "./layout";
import type { HoverTarget } from "./FamilyTree";
import styles from "./HistoryView.module.css";

export interface MiniSwarmProps {
  items: FootprintItem[];
  scale: XScale;
  width: number;
  left: number;
  right: number;
  maxBytes: number;
  hatchId: string;
  onHover: (t: HoverTarget | null) => void;
}

export const MINI_H = 34;
const MINI_MAX_R = 9;

export function MiniSwarm({
  items,
  scale,
  width,
  left,
  right,
  maxBytes,
  hatchId,
  onHover,
}: MiniSwarmProps) {
  const cy = MINI_H / 2;
  const placed = useMemo(
    () =>
      swarm(
        items.map((it) => {
          const m = tipMark(it, maxBytes, MINI_MAX_R);
          return {
            key: { it, m },
            x: scale.x(Date.parse(it.tip_at)),
            r: m.home ? 3 : m.filled ? Math.max(2.5, m.r) : 2.5,
          };
        }),
        cy,
        MINI_H / 2 - 4,
      ),
    [items, scale, maxBytes, cy],
  );
  return (
    <svg
      className={styles.mini}
      width={width}
      height={MINI_H}
      aria-hidden
      data-testid="history-mini"
    >
      <defs>
        <pattern
          id={hatchId}
          width={6}
          height={6}
          patternUnits="userSpaceOnUse"
          patternTransform="rotate(135)"
        >
          <rect width={6} height={6} fill={tipColor("keep")} />
          <rect width={2} height={6} fill="rgba(255,255,255,.18)" />
        </pattern>
      </defs>
      <line
        x1={left}
        x2={width - right}
        y1={cy}
        y2={cy}
        stroke="var(--line)"
        strokeDasharray="2 4"
      />
      {placed.map(({ key: { it, m }, x, y, r }) => {
        const col = tipColor(it.safety);
        const fill = m.filled
          ? it.safety === "keep"
            ? `url(#${hatchId})`
            : col
          : "var(--bg0)";
        return (
          <circle
            key={it.id}
            cx={x}
            cy={y}
            r={r}
            fill={fill}
            stroke={m.filled ? "var(--bg0)" : col}
            strokeWidth={m.filled ? 1 : 1.3}
            onMouseMove={(e) =>
              onHover({ item: it, x: e.clientX, y: e.clientY })
            }
            onMouseLeave={() => onHover(null)}
          />
        );
      })}
    </svg>
  );
}
