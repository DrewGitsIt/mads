// The side sheet for one owner group (or one repo's folderless branches): one
// line per item with its evidence dots, and the group's actions — Clean up,
// Clear rebuildables (folders you keep), Clear test output (incl. the repo's
// main folder).
import { useEffect } from "react";
import { Button } from "../../components/Button/Button";
import {
  SideSheet,
  SideSheetBody,
  SideSheetFooter,
  SideSheetHeader,
} from "../../components/SideSheet/SideSheet";
import type {
  FootprintCleanupMode,
  FootprintItem,
  FootprintRepo,
} from "../../router/types";
import { swatchStyle } from "../header/FootprintHeader";
import { itemTitle, plural } from "../model";
import { EvidenceDots } from "../shared/EvidenceDots";
import { formatBytes } from "../shared/format";
import { isSelectable, SAFETY_LABEL } from "../shared/safety";
import { artifactBytes } from "../storage/treemap";
import { itemBytes, type Selection } from "./selection";
import styles from "./Cleanup.module.css";

export interface SheetGroup {
  id: string;
  repo: FootprintRepo;
  title: string;
  items: FootprintItem[];
  /** The repo's checkout, when its test output should be offered here. */
  checkout?: FootprintItem;
}

export interface GroupSheetProps {
  group: SheetGroup;
  selection: Selection;
  onToggle: (item: FootprintItem) => void;
  onHover: (h: { item: FootprintItem; x: number; y: number } | null) => void;
  onAction: (mode: FootprintCleanupMode, items: FootprintItem[]) => void;
  onClose: () => void;
}

/** What each action of a sheet applies to. */
export function sheetActions(group: SheetGroup, selection: Selection) {
  const selected = group.items.filter((i) => selection.has(i.id));
  const remove = selected.length
    ? selected
    : group.items.filter((i) => i.safety === "safe");
  const rebuildables = group.items.filter(
    (i) =>
      (i.safety === "keep" || i.safety === "review") &&
      !i.folder?.primary &&
      (i.folder?.rebuildable_bytes ?? 0) > 0,
  );
  const artifacts = [
    ...(group.checkout ? [group.checkout] : []),
    ...group.items,
  ].filter((i) => artifactBytes(i) > 0);
  return { remove, rebuildables, artifacts };
}

export function GroupSheet({
  group,
  selection,
  onToggle,
  onHover,
  onAction,
  onClose,
}: GroupSheetProps) {
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape" && !document.querySelector('[role="alertdialog"]'))
        onClose();
    }
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);

  const { remove, rebuildables, artifacts } = sheetActions(group, selection);
  const bytes = group.items.reduce((s, i) => s + itemBytes(i), 0);
  const sum = (items: FootprintItem[], f: (i: FootprintItem) => number) =>
    items.reduce((s, i) => s + f(i), 0);
  const checkoutArtifacts = group.checkout ? artifactBytes(group.checkout) : 0;

  return (
    <SideSheet width={380} aria-label={group.title} className={styles.sheet}>
      <SideSheetHeader>
        <div className={styles.sheetHead}>
          <div className={styles.sheetTitleWrap}>
            <div className={styles.sheetTitle}>{group.title}</div>
            <div className={styles.sheetSub}>
              {group.repo.name} ·{" "}
              {plural(group.items.length, "branch", "branches")}
              {bytes > 0 ? ` · ${formatBytes(bytes)}` : ""}
            </div>
          </div>
          <button
            type="button"
            className={styles.sheetClose}
            aria-label="Close"
            onClick={onClose}
          >
            ✕
          </button>
        </div>
        {bytes > 0 && (
          <div className={styles.mini} aria-hidden>
            {group.items.map((i) => (
              <span
                key={i.id}
                style={{
                  ...swatchStyle(i.safety),
                  flexGrow: Math.max(itemBytes(i), bytes / 200),
                }}
              />
            ))}
          </div>
        )}
      </SideSheetHeader>
      <SideSheetBody>
        {group.checkout && checkoutArtifacts > 0 && (
          <div className={styles.checkoutLine}>
            Main folder ({group.checkout.branch}) · test output{" "}
            {formatBytes(checkoutArtifacts)}
            <button
              type="button"
              className={styles.linkButton}
              onClick={() => onAction("clear_artifacts", [group.checkout!])}
            >
              Clear
            </button>
          </div>
        )}
        <ul className={styles.lines} aria-label={`${group.title} items`}>
          {group.items.map((item) => {
            const selectable = isSelectable(item);
            const selected = selection.has(item.id);
            return (
              <li
                key={item.id}
                className={styles.line}
                data-selected={selected || undefined}
                onMouseMove={(e) =>
                  onHover({ item, x: e.clientX, y: e.clientY })
                }
                onMouseLeave={() => onHover(null)}
              >
                <button
                  type="button"
                  className={styles.lineButton}
                  disabled={!selectable}
                  aria-pressed={selectable ? selected : undefined}
                  aria-label={`${itemTitle(item)}, ${SAFETY_LABEL[item.safety]}, ${item.folder ? formatBytes(item.folder.bytes) : "no folder"}${selected ? ", selected" : ""}`}
                  onClick={() => onToggle(item)}
                >
                  <span
                    className={styles.lineSwatch}
                    style={swatchStyle(item.safety)}
                  />
                  <span className={styles.lineName}>{itemTitle(item)}</span>
                  {item.safety === "keep" && (
                    <span className={styles.keepTag}>Keep</span>
                  )}
                  <span className={styles.lineSize}>
                    {item.folder ? formatBytes(item.folder.bytes) : ""}
                  </span>
                </button>
                <EvidenceDots item={item} />
              </li>
            );
          })}
        </ul>
      </SideSheetBody>
      <SideSheetFooter>
        <div className={styles.sheetActions}>
          {rebuildables.length > 0 && (
            <Button
              size="sm"
              onClick={() => onAction("clear_rebuildables", rebuildables)}
            >
              Clear rebuildables ·{" "}
              {formatBytes(
                sum(rebuildables, (i) => i.folder?.rebuildable_bytes ?? 0),
              )}
            </Button>
          )}
          {artifacts.length > 0 && (
            <Button
              size="sm"
              onClick={() => onAction("clear_artifacts", artifacts)}
            >
              Clear test output · {formatBytes(sum(artifacts, artifactBytes))}
            </Button>
          )}
          <span className={styles.barSpacer} />
          <Button
            variant="primary"
            size="sm"
            disabled={remove.length === 0}
            onClick={() => onAction("remove", remove)}
          >
            Clean up {remove.length}
            {sum(remove, itemBytes) > 0
              ? ` · ${formatBytes(sum(remove, itemBytes))}`
              : ""}
          </Button>
        </div>
      </SideSheetFooter>
    </SideSheet>
  );
}
