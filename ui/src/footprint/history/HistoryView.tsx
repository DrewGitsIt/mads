// History view of the Footprint surface (docs/FOOTPRINT-DESIGN.md, mockup
// docs/mockups/footprint-ancestry.html "learnanywhere, unfolded, Sequence"):
// each repo is a lane; one lane unfolds into its family tree; click two tips
// to compare them.
import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { RouterClient } from "../../router/client";
import type { Footprint, FootprintRepo } from "../../router/types";
import { formatBytes } from "../shared/format";
import { HoverCard } from "../shared/HoverCard";
import { CompareStrip, type CompareState } from "./CompareStrip";
import { FamilyTree, type HoverTarget } from "./FamilyTree";
import { Keys } from "./Keys";
import { defaultOpen, laneOrder, repoBytes } from "./lanes";
import {
  buildTree,
  footprintEvents,
  GUTTER,
  layoutTree,
  maxFolderBytes,
  RIGHT_PAD,
  timeDomain,
  timeScale,
  type Axis,
} from "./layout";
import { MiniSwarm } from "./MiniSwarm";
import styles from "./HistoryView.module.css";

export interface HistoryViewProps {
  footprint: Footprint;
  client: Pick<RouterClient, "compareFootprint">;
  /** Repo (path or name) unfolded at first render; defaults to the busiest repo with a real tree. */
  initialOpen?: string;
}

const FALLBACK_WIDTH = 960;

function useWidth(ref: React.RefObject<HTMLElement>) {
  const [w, setW] = useState(0);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    setW(el.clientWidth);
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver((entries) => {
      const cw = Math.floor(entries[0]?.contentRect.width ?? 0);
      setW((prev) => (Math.abs(prev - cw) >= 1 ? cw : prev));
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [ref]);
  return w > 0 ? w : FALLBACK_WIDTH;
}

export function HistoryView({
  footprint,
  client,
  initialOpen,
}: HistoryViewProps) {
  const lanes = useMemo(() => laneOrder(footprint.repos), [footprint.repos]);
  const [open, setOpen] = useState<string | null>(() => {
    const hit =
      initialOpen &&
      footprint.repos.find(
        (r) => r.path === initialOpen || r.name === initialOpen,
      );
    return hit ? hit.path : defaultOpen(footprint.repos);
  });
  const [axis, setAxis] = useState<Axis>("sequence");
  const [oldOpen, setOldOpen] = useState(false);
  const [picks, setPicks] = useState<string[]>([]);
  const [hover, setHover] = useState<HoverTarget | null>(null);
  const [compare, setCompare] = useState<CompareState>({ status: "idle" });
  const [retry, setRetry] = useState(0);
  const lanesRef = useRef<HTMLDivElement>(null);
  const width = useWidth(lanesRef);
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, "");

  const openRepo: FootprintRepo | undefined = footprint.repos.find(
    (r) => r.path === open,
  );
  const now = useMemo(() => {
    const t = Date.parse(footprint.scanned_at);
    return Number.isFinite(t) ? t : Date.now();
  }, [footprint.scanned_at]);
  const maxBytes = useMemo(() => maxFolderBytes(footprint), [footprint]);
  const domain = useMemo(
    () => timeDomain(footprintEvents(footprint), now),
    [footprint, now],
  );
  const miniScale = useMemo(
    () => timeScale(domain, GUTTER, Math.max(GUTTER + 40, width - RIGHT_PAD)),
    [domain, width],
  );

  const tree = useMemo(
    () => (openRepo ? buildTree(openRepo.items, openRepo.central.local) : null),
    [openRepo],
  );
  const layout = useMemo(
    () =>
      openRepo && tree
        ? layoutTree(openRepo, tree, {
            axis,
            oldOpen,
            width,
            domain,
            now,
            maxBytes,
          })
        : null,
    [openRepo, tree, axis, oldOpen, width, domain, now, maxBytes],
  );

  // A new snapshot can drop the picked branches or the open repo.
  const livePicks = useMemo(
    () => (tree ? picks.filter((p) => tree.byName.has(p)) : []),
    [picks, tree],
  );
  const [a, b] = livePicks;

  useEffect(() => {
    if (!openRepo || !a || !b) {
      setCompare({ status: "idle" });
      return;
    }
    let cancelled = false;
    setCompare({ status: "loading" });
    client.compareFootprint(openRepo.path, a, b).then(
      (data) => !cancelled && setCompare({ status: "ok", data }),
      (err: unknown) =>
        !cancelled &&
        setCompare({
          status: "error",
          message: err instanceof Error ? err.message : String(err),
        }),
    );
    return () => {
      cancelled = true;
    };
  }, [client, openRepo, a, b, retry]);

  const pick = useCallback((name: string) => {
    setPicks((p) =>
      p.length >= 2
        ? [name]
        : p.includes(name)
          ? p.filter((x) => x !== name)
          : [...p, name],
    );
  }, []);
  const clear = useCallback(() => setPicks([]), []);
  const toggleLane = (repo: FootprintRepo) => {
    setOpen((o) => (o === repo.path ? null : repo.path));
    setPicks([]);
    setOldOpen(false);
    setHover(null);
  };
  const toggleOld = useCallback(() => {
    setOldOpen((v) => !v);
    setPicks([]);
  }, []);

  const hint = hover
    ? livePicks.length === 1 && livePicks[0] === hover.item.branch
      ? "click to unpick A"
      : livePicks.length === 1 && openRepo?.items.includes(hover.item)
        ? "click to pick B"
        : openRepo?.items.includes(hover.item)
          ? "click to compare"
          : "click the repo name to unfold"
    : undefined;

  const partAt =
    compare.status === "ok" && compare.data.part_at
      ? Date.parse(compare.data.part_at)
      : undefined;

  return (
    <div
      className={styles.root}
      data-testid="footprint-history"
      onKeyDown={(e) => {
        if (e.key === "Escape" && livePicks.length) clear();
      }}
    >
      <div className={styles.lanes} ref={lanesRef}>
        {lanes.map((repo) => {
          const isOpen = repo.path === open && !!layout;
          return (
            <section
              key={repo.path}
              className={`${styles.lane} ${isOpen ? styles.laneOpen : ""}`}
              data-testid="history-lane"
              data-repo={repo.name}
            >
              <div className={styles.laneHead}>
                <button
                  type="button"
                  className={styles.laneName}
                  aria-expanded={isOpen}
                  onClick={() => toggleLane(repo)}
                  title={repo.path}
                >
                  <span className={styles.caret} aria-hidden>
                    {repo.items.length ? (isOpen ? "▾" : "▸") : ""}
                  </span>
                  {repo.name}
                </button>
                <span className={styles.laneSub}>
                  {formatBytes(repoBytes(repo))} · {repo.items.length} branch
                  {repo.items.length === 1 ? "" : "es"}
                  {repo.error ? (
                    <span className={styles.laneError}> · {repo.error}</span>
                  ) : null}
                </span>
                {isOpen && (
                  <span className={styles.tools}>
                    <span className={styles.hint}>
                      click two tips to compare
                    </span>
                    <span className={styles.seg} role="group" aria-label="axis">
                      <button
                        type="button"
                        aria-pressed={axis === "sequence"}
                        onClick={() => setAxis("sequence")}
                      >
                        Sequence
                      </button>
                      <button
                        type="button"
                        aria-pressed={axis === "time"}
                        onClick={() => setAxis("time")}
                      >
                        Time
                      </button>
                    </span>
                  </span>
                )}
              </div>
              {isOpen && layout ? (
                <>
                  <FamilyTree
                    layout={layout}
                    picks={livePicks}
                    partAt={partAt}
                    hatchId={`fp-hatch-${uid}`}
                    onPick={pick}
                    onClear={clear}
                    onHover={setHover}
                    onToggleOld={toggleOld}
                  />
                  <Keys />
                  <CompareStrip
                    a={a ? tree!.byName.get(a)!.item : undefined}
                    b={b ? tree!.byName.get(b)!.item : undefined}
                    state={compare}
                    onRetry={() => setRetry((n) => n + 1)}
                  />
                </>
              ) : repo.items.length ? (
                <MiniSwarm
                  items={repo.items}
                  scale={miniScale}
                  width={width}
                  left={GUTTER}
                  right={RIGHT_PAD}
                  maxBytes={maxBytes}
                  hatchId={`fp-hatch-${uid}-${lanes.indexOf(repo)}`}
                  onHover={setHover}
                />
              ) : null}
            </section>
          );
        })}
      </div>
      {hover && (
        <HoverCard item={hover.item} x={hover.x} y={hover.y} hint={hint} />
      )}
    </div>
  );
}
