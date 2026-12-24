// The unfolded lane: a repo's family tree (mockup "learnanywhere, unfolded").
import type { KeyboardEvent, MouseEvent, ReactNode } from "react";
import type { FootprintItem } from "../../router/types";
import { formatBytes } from "../shared/format";
import { SAFETY_LABEL, verdictText } from "../shared/safety";
import {
  chainOf,
  hostRowOf,
  isCheckout,
  labelText,
  shortDate,
  type Root,
  type TipMark,
  type TreeLayout,
  type TreeNode,
} from "./layout";
import { lineColor, tipColor } from "./colors";
import styles from "./HistoryView.module.css";

export interface HoverTarget {
  item: FootprintItem;
  x: number;
  y: number;
}

export interface FamilyTreeProps {
  layout: TreeLayout;
  picks: string[];
  /** part_at of the current comparison, ms. */
  partAt?: number;
  hatchId: string;
  onPick: (branch: string) => void;
  onClear: () => void;
  onHover: (t: HoverTarget | null) => void;
  onToggleOld: () => void;
}

export function tipAriaLabel(item: FootprintItem): string {
  const size = isCheckout(item)
    ? "checked out in the repo folder"
    : formatBytes(item.folder?.bytes);
  const v = verdictText(item);
  return `branch ${item.branch}, ${SAFETY_LABEL[item.safety]}, ${size}, ${v.charAt(0).toLowerCase()}${v.slice(1)}`;
}

export function FamilyTree({
  layout: L,
  picks,
  partAt,
  hatchId,
  onPick,
  onClear,
  onHover,
  onToggleOld,
}: FamilyTreeProps) {
  const X = L.scale.x;
  const y0 = L.y(0);
  const x0 = L.left;
  const xEnd = L.width - L.right;
  const gridTop = L.top - 18;
  const gridBottom = L.axisY - 14;

  const picked = picks
    .map(
      (p) =>
        L.order.find((n) => n.name === p) ??
        L.oldNodes.find((n) => n.name === p),
    )
    .filter((n): n is TreeNode => !!n);
  const lit = new Set<TreeNode>();
  const litRoots = new Set<Root>();
  for (const p of picked) {
    chainOf(p).forEach((c) => lit.add(c));
    litRoots.add(p.root);
  }
  const dimming = picks.length > 0;
  const dimNode = (n: TreeNode) =>
    dimming && !lit.has(n) ? styles.dim : undefined;
  const dimRoot = (r: Root) =>
    dimming && !litRoots.has(r) ? styles.dim : undefined;

  const tipFill = (n: TreeNode, m: TipMark) =>
    m.filled
      ? n.item.safety === "keep"
        ? `url(#${hatchId})`
        : tipColor(n.item.safety)
      : "var(--bg0)";

  const hover = (n: TreeNode) => (e: MouseEvent) =>
    onHover({ item: n.item, x: e.clientX, y: e.clientY });
  const focus = (n: TreeNode) => (e: { currentTarget: Element }) => {
    const r = e.currentTarget.getBoundingClientRect();
    onHover({ item: n.item, x: r.right, y: r.bottom });
  };
  const key = (n: TreeNode) => (e: KeyboardEvent) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      onPick(n.name);
    }
  };

  const tip = (
    n: TreeNode,
    cx: number,
    cy: number,
    m: TipMark,
    extraClass?: string,
  ): ReactNode => {
    // The ⌂ glyph marks a checkout whose label (which carries ⌂) isn't drawn.
    const glyph = m.home && n.onHost;
    const pick = picks.indexOf(n.name);
    const col = tipColor(n.item.safety);
    const stroke =
      pick >= 0
        ? pick
          ? "var(--info)"
          : "var(--accent)"
        : m.filled
          ? "var(--bg0)"
          : col;
    return (
      <g
        key={n.name}
        className={[styles.tip, dimNode(n), extraClass]
          .filter(Boolean)
          .join(" ")}
        role="button"
        tabIndex={0}
        aria-label={tipAriaLabel(n.item)}
        aria-pressed={pick >= 0}
        data-branch={n.name}
        onClick={(e) => {
          e.stopPropagation();
          onPick(n.name);
        }}
        onKeyDown={key(n)}
        onMouseMove={hover(n)}
        onMouseLeave={() => onHover(null)}
        onFocus={focus(n)}
        onBlur={() => onHover(null)}
      >
        <circle
          className={styles.tipMark}
          cx={cx}
          cy={cy}
          r={m.r}
          fill={tipFill(n, m)}
          stroke={stroke}
          strokeWidth={pick >= 0 ? 3 : m.filled ? 1 : 1.6}
        />
        {glyph && (
          <text
            className={styles.home}
            x={cx}
            y={cy - m.r - 3}
            textAnchor="middle"
            aria-hidden
          >
            ⌂
          </text>
        )}
        {pick >= 0 && (
          <text
            className={styles.pickTag}
            x={cx}
            y={cy - m.r - (glyph ? 15 : 5)}
            textAnchor="middle"
            fill={pick ? "var(--info)" : "var(--accent)"}
          >
            {pick ? "B" : "A"}
          </text>
        )}
        <circle
          className={styles.hit}
          cx={cx}
          cy={cy}
          r={Math.max(m.r + 2, 7)}
        />
      </g>
    );
  };

  const grid = L.scale.ticks.map((t) => (
    <g key={t.t}>
      <line
        className={styles.grid}
        x1={t.x}
        x2={t.x}
        y1={gridTop}
        y2={gridBottom}
      />
      <text className={styles.tick} x={t.x} y={L.axisY} textAnchor="middle">
        {t.label}
      </text>
    </g>
  ));

  // Trunks on row 0.
  const trunks: ReactNode[] = [];
  const ms = Number.isFinite(L.mainStart) ? L.mainStart : undefined;
  const xMain = ms !== undefined ? X(ms) : x0;
  if (L.beforeRewrite) {
    const gx = Number.isFinite(L.beforeRewrite.end)
      ? X(L.beforeRewrite.end)
      : xMain;
    trunks.push(
      <line
        key="old"
        className={dimRoot("before_rewrite")}
        x1={x0}
        x2={gx}
        y1={y0}
        y2={y0}
        stroke="var(--text3)"
        strokeWidth={3}
        strokeDasharray="5 4"
      />,
      <text key="old-l" className={styles.trunkSub} x={x0 + 4} y={y0 - 8}>
        before the rewrite
      </text>,
      <text
        key="cut"
        className={styles.cut}
        x={xMain - 4}
        y={y0 + 4}
        textAnchor="end"
      >
        ✂
      </text>,
      <text key="cut-l" className={styles.cutLabel} x={xMain + 4} y={y0 - 8}>
        main rewritten {ms !== undefined ? shortDate(ms) : ""}
      </text>,
    );
  }
  trunks.push(
    <text key="main-l" className={styles.trunkLabel} x={0} y={y0 + 4}>
      main
    </text>,
    <line
      key="main"
      className={dimRoot("central")}
      x1={xMain}
      x2={xEnd}
      y1={y0}
      y2={y0}
      stroke="var(--text2)"
      strokeWidth={3}
    />,
  );
  if (L.clippedYear !== undefined)
    trunks.push(
      <text
        key="clip"
        className={styles.tick}
        x={x0 - 6}
        y={y0 + 4}
        textAnchor="end"
      >
        ◂ {L.clippedYear}
      </text>,
    );

  // Folded pre-rewrite row.
  const folded: ReactNode[] = [];
  if (L.folded && L.beforeRewrite) {
    const yb = L.y(1);
    const xs = L.foldedTips.map((t) => t.x);
    const xa = X(L.beforeRewrite.end);
    const xb = Math.max(xa + 8, ...xs);
    folded.push(
      <path
        key="band"
        className={dimRoot("before_rewrite")}
        d={`M${xa - 8},${y0} C${xa},${y0} ${xa - 8},${yb} ${xa},${yb} L${xb},${yb}`}
        fill="none"
        stroke="var(--text3)"
        strokeWidth={6}
        strokeOpacity={0.35}
        strokeLinecap="round"
      />,
    );
    for (const t of L.foldedTips) folded.push(tip(t.node, t.x, t.y, t.mark));
  }
  const toggle = L.beforeRewrite && L.oldNodes.length > 0 && (
    <g
      className={styles.toggle}
      role="button"
      tabIndex={0}
      aria-expanded={!L.folded}
      onClick={(e) => {
        e.stopPropagation();
        onToggleOld();
      }}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onToggleOld();
        }
      }}
    >
      <text
        x={L.left - 10}
        y={L.folded ? L.y(1) + 4 : y0 + 18}
        textAnchor="end"
      >
        {L.folded
          ? `▸ ${L.oldNodes.length} from before the rewrite`
          : "▾ fold old branches"}
      </text>
    </g>
  );

  // Branch lines, labels, tips.
  const lines: ReactNode[] = [];
  const labels: ReactNode[] = [];
  const tips: ReactNode[] = [];
  for (const n of L.order) {
    const row = L.rows.get(n) ?? 0;
    const y = L.y(row);
    const yh = L.y(hostRowOf(L, n));
    const col = lineColor(n.item.safety);
    const xt = X(n.tip);
    const xf = Math.min(X(n.fork), xt);
    const m = L.marks.get(n)!;
    if (!n.onHost) {
      const xe = Math.max(xt, xf + 6);
      lines.push(
        <path
          key={`b-${n.name}`}
          className={[styles.branch, dimNode(n)].filter(Boolean).join(" ")}
          stroke={col}
          strokeOpacity={0.75}
          d={`M${xf},${yh} C${xf + 6},${yh} ${xf},${y} ${xf + 6},${y} L${xe},${y}`}
        />,
      );
      if (n.rejoin !== undefined) {
        const xr = Math.max(X(n.rejoin), xe + 6);
        lines.push(
          <path
            key={`r-${n.name}`}
            className={[styles.branch, dimNode(n)].filter(Boolean).join(" ")}
            stroke={col}
            strokeOpacity={0.55}
            d={`M${xe},${y} L${xr - 6},${y} C${xr},${y} ${xr - 6},${yh} ${xr},${yh}`}
          />,
        );
      } else if (n.item.verdict.kind === "equivalent") {
        lines.push(
          <path
            key={`e-${n.name}`}
            className={[styles.branch, dimNode(n)].filter(Boolean).join(" ")}
            stroke={col}
            strokeOpacity={0.55}
            strokeDasharray="3 3"
            d={`M${xe},${y} C${xe + 10},${y} ${xe + 4},${y0} ${xe + 14},${y0}`}
          />,
        );
      }
      const text = labelText(n, picks.includes(n.name));
      if (text)
        labels.push(
          <text
            key={`l-${n.name}`}
            className={[
              styles.label,
              n.kids.length >= 3 || isCheckout(n.item) ? styles.labelHost : "",
              dimNode(n),
            ]
              .filter(Boolean)
              .join(" ")}
            x={xf + 10}
            y={y - 5}
          >
            {text}
          </text>,
        );
    }
    const at = L.tips.get(n) ?? { x: xt, y: n.onHost ? yh : y };
    tips.push(tip(n, at.x, at.y, m));
  }

  const part =
    partAt !== undefined && Number.isFinite(partAt) ? (
      <g className={styles.part}>
        <line x1={X(partAt)} x2={X(partAt)} y1={gridTop} y2={gridBottom} />
        <text x={X(partAt) + 4} y={gridTop + 2}>
          part here
        </text>
      </g>
    ) : null;

  return (
    <svg
      className={styles.tree}
      width={L.width}
      height={L.height}
      data-testid="history-tree"
      role="group"
      aria-label="branch family tree"
      onClick={onClear}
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
      {/* Transparent backdrop so clicks on empty space land on the svg. */}
      <rect x={0} y={0} width={L.width} height={L.height} fill="transparent" />
      {grid}
      {trunks}
      {folded.length > 0 && folded[0]}
      {lines}
      {part}
      {labels}
      {folded.slice(1)}
      {tips}
      {toggle}
    </svg>
  );
}
