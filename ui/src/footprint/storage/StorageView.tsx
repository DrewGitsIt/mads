// The Storage view: mockup "V1 · Blocks" (docs/mockups/footprint-visual.html).
// Nested squarified treemap repo → owner group → folder, area = bytes. Labels
// only where they fit; everything else is on hover. Click a block to select
// it, click a group's label to select its safe blocks, double-click a block
// (or the group's › button) for the group's side sheet.
import {
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import type {
  Footprint,
  FootprintCleanupMode,
  FootprintItem,
  FootprintRepo,
} from "../../router/types";
import type { SafetyClass } from "../header/FootprintHeader";
import { itemTitle, plural } from "../model";
import { formatBytes } from "../shared/format";
import { isSelectable, SAFETY_COLOR, SAFETY_LABEL } from "../shared/safety";
import type { Selection } from "../cleanup/selection";
import type { SheetGroup } from "../cleanup/GroupSheet";
import {
  artifactBytes,
  branchOnlyItems,
  checkoutItem,
  GROUP_LABEL_H,
  isBlockItem,
  layoutStorage,
  type BlockBox,
  type GroupBox,
} from "./treemap";
import styles from "./StorageView.module.css";

export interface HoverTarget {
  item: FootprintItem;
  x: number;
  y: number;
}

export interface StorageViewProps {
  footprint: Footprint;
  selection: Selection;
  shown: ReadonlySet<SafetyClass>;
  onToggle: (item: FootprintItem) => void;
  onToggleGroup: (items: FootprintItem[]) => void;
  onOpenGroup: (group: SheetGroup) => void;
  onAction: (mode: FootprintCleanupMode, items: FootprintItem[]) => void;
  onHover: (h: HoverTarget | null) => void;
}

/** The sheet for a repo's folderless branches (+ its main folder's test output). */
export function repoSheet(repo: FootprintRepo): SheetGroup {
  const co = checkoutItem(repo);
  return {
    id: `${repo.path}|@branches`,
    repo,
    title: `${repo.name}: branches without folders`,
    items: branchOnlyItems(repo),
    checkout: co && artifactBytes(co) > 0 ? co : undefined,
  };
}

export function groupSheet(g: GroupBox): SheetGroup {
  return { id: g.id, repo: g.repo, title: g.label, items: g.items };
}

function useSize<T extends HTMLElement>() {
  const ref = useRef<T>(null);
  const [size, setSize] = useState({ w: 0, h: 0 });
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => {
      const w = Math.floor(el.clientWidth);
      const h = Math.floor(el.clientHeight);
      setSize((s) => (s.w === w && s.h === h ? s : { w, h }));
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  return [ref, size] as const;
}

/** The block nearest `from` in an arrow key's direction (geometric roving focus). */
export function nextBlock(
  blocks: readonly BlockBox[],
  from: number,
  key: string,
): number {
  const a = blocks[from];
  if (!a) return from;
  const ax = a.x + a.w / 2;
  const ay = a.y + a.h / 2;
  let best = from;
  let bestScore = Infinity;
  blocks.forEach((b, i) => {
    if (i === from) return;
    const dx = b.x + b.w / 2 - ax;
    const dy = b.y + b.h / 2 - ay;
    const along =
      key === "ArrowRight"
        ? dx
        : key === "ArrowLeft"
          ? -dx
          : key === "ArrowDown"
            ? dy
            : -dy;
    const across =
      key === "ArrowRight" || key === "ArrowLeft" ? Math.abs(dy) : Math.abs(dx);
    if (along <= 0.5) return;
    const score = along + across * 2;
    if (score < bestScore) {
      bestScore = score;
      best = i;
    }
  });
  return best;
}

function blockLabel(item: FootprintItem, selected: boolean): string {
  const bytes = item.folder ? formatBytes(item.folder.bytes) : "no folder";
  const sel = isSelectable(item)
    ? selected
      ? ", selected"
      : ""
    : ", not selectable";
  return `${itemTitle(item)} (${item.branch}), ${bytes}, ${SAFETY_LABEL[item.safety]}${sel}`;
}

export function StorageView({
  footprint,
  selection,
  shown,
  onToggle,
  onToggleGroup,
  onOpenGroup,
  onAction,
  onHover,
}: StorageViewProps) {
  const [canvasRef, size] = useSize<HTMLDivElement>();
  const layout = useMemo(
    () => layoutStorage(footprint, size.w, size.h),
    [footprint, size.w, size.h],
  );
  const groupsById = useMemo(
    () => new Map(layout.groups.map((g) => [g.id, g])),
    [layout],
  );
  const [hotGroup, setHotGroup] = useState<string | null>(null);
  const blockRefs = useRef<(HTMLButtonElement | null)[]>([]);

  const elsewhere = useMemo(
    () =>
      footprint.repos.filter((r) => {
        if (r.items.some(isBlockItem)) return false;
        const co = checkoutItem(r);
        return (
          branchOnlyItems(r).length > 0 || (co ? artifactBytes(co) > 0 : false)
        );
      }),
    [footprint],
  );

  function onCanvasKey(e: KeyboardEvent<HTMLDivElement>) {
    const idx = Number((e.target as HTMLElement).dataset.idx);
    if (Number.isNaN(idx)) return;
    if (e.key.startsWith("Arrow")) {
      e.preventDefault();
      blockRefs.current[nextBlock(layout.blocks, idx, e.key)]?.focus();
    } else if (e.key === "o") {
      const g = groupsById.get(layout.blocks[idx].groupId);
      if (g) onOpenGroup(groupSheet(g));
    }
  }

  const noBlocks = layout.blocks.length === 0 && size.w > 0;

  return (
    <div className={styles.view}>
      <div
        ref={canvasRef}
        className={styles.canvas}
        onKeyDown={onCanvasKey}
        data-testid="footprint-canvas"
      >
        {noBlocks && (
          <div className={styles.empty}>
            {footprint.scanning && footprint.repos.length === 0
              ? "Looking through your repos…"
              : "No extra folders are taking disk. Branches without folders are listed below."}
          </div>
        )}
        {layout.repos.map((R) => {
          const co = checkoutItem(R.repo);
          const coBytes = co ? artifactBytes(co) : 0;
          const hasSheet = R.branchOnly > 0 || coBytes > 0;
          return (
            <div
              key={R.repo.path}
              className={styles.repo}
              style={{ left: R.x, top: R.y, width: R.w, height: R.h }}
            >
              <div className={styles.repoLabel} style={{ maxWidth: R.w - 4 }}>
                <button
                  type="button"
                  className={styles.repoName}
                  disabled={!hasSheet}
                  title={
                    hasSheet
                      ? `Branches without folders in ${R.repo.name}`
                      : R.repo.path
                  }
                  onClick={() => onOpenGroup(repoSheet(R.repo))}
                >
                  {R.repo.name}
                  <span>
                    {formatBytes(R.bytes)}
                    {R.branchOnly
                      ? ` · +${plural(R.branchOnly, "branch", "branches")}`
                      : ""}
                  </span>
                </button>
                {co && coBytes > 0 && R.w > 320 && (
                  <button
                    type="button"
                    className={styles.artifacts}
                    title={`Test output in ${co.folder?.path ?? R.repo.path}`}
                    onClick={() => onAction("clear_artifacts", [co])}
                  >
                    test output {formatBytes(coBytes)} · Clear
                  </button>
                )}
              </div>
            </div>
          );
        })}
        {layout.blocks.map((b, i) => {
          const { item } = b;
          const selected = selection.has(item.id);
          const selectable = isSelectable(item);
          const cls = [
            styles.block,
            styles[item.safety],
            selected && styles.selected,
            !shown.has(item.safety as SafetyClass) && styles.dimmed,
            !selectable && styles.locked,
          ]
            .filter(Boolean)
            .join(" ");
          return (
            <button
              key={item.id}
              ref={(el) => {
                blockRefs.current[i] = el;
              }}
              type="button"
              data-idx={i}
              data-id={item.id}
              data-safety={item.safety}
              className={cls}
              style={{
                left: b.x + 1,
                top: b.y + 1,
                width: Math.max(1, b.w - 2),
                height: Math.max(1, b.h - 2),
              }}
              aria-pressed={selectable ? selected : undefined}
              aria-disabled={!selectable || undefined}
              aria-label={blockLabel(item, selected)}
              onClick={() => onToggle(item)}
              onDoubleClick={() => {
                const g = groupsById.get(b.groupId);
                if (g) onOpenGroup(groupSheet(g));
              }}
              onMouseMove={(e) => onHover({ item, x: e.clientX, y: e.clientY })}
              onMouseLeave={() => onHover(null)}
              onBlur={() => onHover(null)}
            >
              {item.safety === "keep" && b.w > 46 && b.h > 20 && (
                <span className={styles.keepText}>Keep</span>
              )}
            </button>
          );
        })}
        {layout.groups.map((g) => (
          <div
            key={g.id}
            className={[
              styles.group,
              hotGroup === g.id && styles.hot,
              g.lead === "keep" && styles.dark,
            ]
              .filter(Boolean)
              .join(" ")}
            style={{
              left: g.x,
              top: g.y,
              width: g.w,
              height: g.h,
              background: g.labelled
                ? `linear-gradient(${SAFETY_COLOR[g.lead]} 0 ${GROUP_LABEL_H}px, transparent ${GROUP_LABEL_H}px)`
                : undefined,
            }}
          >
            {g.labelled && (
              <span
                className={styles.groupStrip}
                onMouseEnter={() => setHotGroup(g.id)}
                onMouseLeave={() => setHotGroup(null)}
              >
                <button
                  type="button"
                  className={styles.groupLabel}
                  title={`Select the Safe items of ${g.label}`}
                  aria-label={`Select the Safe items of ${g.label} (${plural(g.items.length, "item")})`}
                  onClick={() => onToggleGroup(g.items)}
                >
                  {g.label} · {g.items.length}
                </button>
                <button
                  type="button"
                  className={styles.groupOpen}
                  title={`Open ${g.label}`}
                  aria-label={`Open ${g.label}`}
                  onClick={() => onOpenGroup(groupSheet(g))}
                >
                  ›
                </button>
              </span>
            )}
          </div>
        ))}
      </div>
      {elsewhere.length > 0 && (
        <div
          className={styles.elsewhere}
          aria-label="Repos without extra folders"
        >
          {elsewhere.map((r) => {
            const n = branchOnlyItems(r).length;
            const co = checkoutItem(r);
            const coBytes = co ? artifactBytes(co) : 0;
            return (
              <button
                key={r.path}
                type="button"
                className={styles.elsewhereItem}
                onClick={() => onOpenGroup(repoSheet(r))}
              >
                <b>{r.name}</b>
                {n > 0 && ` +${plural(n, "branch", "branches")}`}
                {coBytes > 0 && ` · test output ${formatBytes(coBytes)}`}
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}
