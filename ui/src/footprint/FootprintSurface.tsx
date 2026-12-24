// Footprint: what agents left on this machine (docs/FOOTPRINT-DESIGN.md).
// One surface, two views of the same snapshot — Storage (Blocks treemap,
// default) and History (owned by footprint/history/) — under a shared header,
// with the selection pill, cleanup confirmation, group side sheet, archive
// popover and result toast.
import { useCallback, useMemo, useState, type CSSProperties } from "react";
import { Toast, type ToastTone } from "../components/Toast/Toast";
import { router } from "../router/client";
import type {
  FootprintArchived,
  FootprintBag,
  FootprintCleanupMode,
  FootprintCleanupResult,
  FootprintItem,
} from "../router/types";
import { CleanupDialog } from "./cleanup/CleanupDialog";
import { GroupSheet, type SheetGroup } from "./cleanup/GroupSheet";
import { SelectionPill } from "./cleanup/SelectionPill";
import {
  pruneSelection,
  toggleGroup,
  toggleItem,
  type Selection,
} from "./cleanup/selection";
import { useCleanup } from "./cleanup/useCleanup";
import { resultWording } from "./cleanup/wording";
import { ArchivePopover } from "./header/ArchivePopover";
import {
  FootprintHeader,
  type FootprintViewId,
  type SafetyClass,
} from "./header/FootprintHeader";
import { HistoryView } from "./history/HistoryView";
import { baseName } from "./model";
import { OverviewView, type OverviewToast } from "./overview/OverviewView";
import { useOverview } from "./overview/useOverview";
import { cleanedBytes } from "./overview/wording";
import { HoverCard } from "./shared/HoverCard";
import { SAFETY_COLOR, SAFETY_HATCH, SAFETY_ORDER } from "./shared/safety";
import { StorageView, type HoverTarget } from "./storage/StorageView";
import {
  useFootprint,
  type FootprintClient,
  type Subscribe,
} from "./useFootprint";
import styles from "./FootprintSurface.module.css";

/** localStorage key: the last chosen view. A view preference, so local. */
export const FOOTPRINT_VIEW_KEY = "mads.footprint.view";

function readView(): FootprintViewId {
  try {
    const v = localStorage.getItem(FOOTPRINT_VIEW_KEY);
    return v === "history" || v === "storage" ? v : "overview";
  } catch {
    return "overview";
  }
}

function writeView(v: FootprintViewId) {
  try {
    localStorage.setItem(FOOTPRINT_VIEW_KEY, v);
  } catch {
    // a view preference; losing it is fine
  }
}

const SAFETY_VARS = {
  "--fp-safe": SAFETY_COLOR.safe,
  "--fp-review": SAFETY_COLOR.review,
  "--fp-keep": SAFETY_COLOR.keep,
  "--fp-hatch": SAFETY_HATCH,
} as CSSProperties;

type ToastState = OverviewToast & { tone: ToastTone };

export interface FootprintSurfaceProps {
  client?: FootprintClient;
  /** Event subscription (tests and the demo inject one). */
  subscribe?: Subscribe;
}

export function FootprintSurface({
  client = router,
  subscribe,
}: FootprintSurfaceProps) {
  const { footprint, busy, error, reload } = useFootprint(client, subscribe);
  const [view, setView] = useState<FootprintViewId>(readView);
  const [shown, setShown] = useState<ReadonlySet<SafetyClass>>(
    () => new Set(SAFETY_ORDER),
  );
  const [rawSelection, setSelection] = useState<Selection>(() => new Set());
  const [hover, setHover] = useState<HoverTarget | null>(null);
  const [sheet, setSheet] = useState<SheetGroup | null>(null);
  const [toast, setToast] = useState<ToastState | null>(null);
  // Where an opened card's Storage › / History › points: a work's sheet, a repo's tree.
  const [historyRepo, setHistoryRepo] = useState<string | undefined>();
  const overview = useOverview(client, footprint, view === "overview");

  const byId = useMemo(() => {
    const m = new Map<string, FootprintItem>();
    for (const r of footprint?.repos ?? [])
      for (const i of r.items) m.set(i.id, i);
    return m;
  }, [footprint]);
  // A rescan can drop or reclassify a selected item; only what's still selectable counts.
  const selection = useMemo(
    () => pruneSelection(rawSelection, byId),
    [rawSelection, byId],
  );
  const selectedItems = useMemo(
    () =>
      [...selection]
        .map((id) => byId.get(id))
        .filter((i): i is FootprintItem => !!i),
    [selection, byId],
  );

  // The open sheet follows the snapshot: re-resolve its items by id.
  const liveSheet = useMemo<SheetGroup | null>(() => {
    if (!sheet) return null;
    const repo =
      footprint?.repos.find((r) => r.path === sheet.repo.path) ?? sheet.repo;
    const items = sheet.items
      .map((i) => byId.get(i.id))
      .filter((i): i is FootprintItem => !!i);
    const checkout = sheet.checkout
      ? (byId.get(sheet.checkout.id) ?? undefined)
      : undefined;
    return { ...sheet, repo, items, checkout };
  }, [sheet, footprint, byId]);

  const onError = useCallback(
    (message: string) =>
      setToast({ tone: "bad", title: "Footprint", description: message }),
    [],
  );
  const onResult = useCallback(
    (mode: FootprintCleanupMode, result: FootprintCleanupResult) => {
      setToast(resultWording(mode, result, byId));
      if (mode === "remove") {
        const done = new Set(result.done.map((d) => d.id));
        setSelection((sel) => new Set([...sel].filter((id) => !done.has(id))));
      }
      void reload();
    },
    [byId, reload],
  );
  const flow = useCleanup(client, onResult, onError);

  const onRestored = useCallback(
    (entry: FootprintArchived, branch: string) => {
      setToast({
        tone: "ok",
        title: `Restored ${branch}`,
        description: `Back as a branch in ${baseName(entry.repo)} (no folder).`,
      });
      void reload();
    },
    [reload],
  );

  if (!footprint) {
    return (
      <div className={styles.surface} style={SAFETY_VARS}>
        <div className={styles.loading}>
          {error ? `Couldn't load Footprint: ${error}` : "Loading Footprint…"}
        </div>
      </div>
    );
  }

  const changeView = (v: FootprintViewId) => {
    setView(v);
    writeView(v);
    setHover(null);
    setHistoryRepo(undefined);
  };

  // An opened card's links: Storage opens the work's group sheet, History
  // unfolds the work's repo. Both are one-shot: the choice itself isn't remembered.
  const openIn = (
    v: "storage" | "history",
    bag: FootprintBag,
    name: string,
  ) => {
    changeView(v);
    if (v === "history") {
      setHistoryRepo(bag.repo);
      return;
    }
    const repo = footprint.repos.find((r) => r.path === bag.repo);
    const items = bag.members
      .map((m) => byId.get(m))
      .filter((i): i is FootprintItem => !!i);
    if (repo && items.length)
      setSheet({ id: `work:${bag.key}`, repo, title: name, items });
  };

  return (
    <div
      className={styles.surface}
      style={SAFETY_VARS}
      data-testid="footprint-surface"
    >
      <FootprintHeader
        footprint={footprint}
        busy={busy}
        error={error}
        shown={shown}
        onToggleClass={(k) =>
          setShown((s) => {
            const next = new Set(s);
            if (next.has(k)) next.delete(k);
            else next.add(k);
            return next;
          })
        }
        view={view}
        onView={changeView}
        archive={
          <ArchivePopover
            client={client}
            onRestored={onRestored}
            onError={onError}
          />
        }
        overview={{
          cleanedBytes: overview.receipts
            ? cleanedBytes(overview.receipts)
            : null,
          questions: overview.plan ? overview.cards.length : null,
        }}
      />
      <div className={styles.body}>
        {view === "overview" ? (
          <OverviewView
            client={client}
            footprint={footprint}
            overview={overview}
            onToast={setToast}
            onFootprintChanged={() => void reload()}
            onOpenIn={openIn}
          />
        ) : view === "storage" ? (
          <StorageView
            footprint={footprint}
            selection={selection}
            shown={shown}
            onToggle={(item) => setSelection((s) => toggleItem(s, item))}
            onToggleGroup={(items) =>
              setSelection((s) => toggleGroup(s, items))
            }
            onOpenGroup={(g) => {
              setHover(null);
              setSheet(g);
            }}
            onAction={(mode, items) => void flow.start(mode, items)}
            onHover={setHover}
          />
        ) : (
          <HistoryView
            footprint={footprint}
            client={client}
            initialOpen={historyRepo}
          />
        )}
        {view !== "overview" && (
          <SelectionPill
            items={selectedItems}
            busy={flow.stage.kind !== "idle"}
            onClear={() => setSelection(new Set())}
            onCleanUp={() => void flow.start("remove", selectedItems)}
          />
        )}
      </div>
      {liveSheet && (
        <GroupSheet
          group={liveSheet}
          selection={selection}
          onToggle={(item) => setSelection((s) => toggleItem(s, item))}
          onHover={setHover}
          onAction={(mode, items) => void flow.start(mode, items)}
          onClose={() => setSheet(null)}
        />
      )}
      {hover && (
        <HoverCard
          item={hover.item}
          x={hover.x}
          y={hover.y}
          hint={hoverHint(hover.item)}
        />
      )}
      <CleanupDialog flow={flow} byId={byId} />
      {toast && (
        <Toast
          tone={toast.tone}
          title={toast.title}
          description={toast.description}
          action={toast.action}
          onDismiss={() => setToast(null)}
        />
      )}
    </div>
  );
}

function hoverHint(item: FootprintItem): string {
  if (item.safety === "checkout")
    return "The repo's main folder: never removed.";
  if (item.safety === "keep")
    return "Keep: not selectable. Double-click for its group.";
  return "Click to select · double-click for its group";
}
