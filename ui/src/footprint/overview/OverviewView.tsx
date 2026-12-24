// The Footprint overview (docs/FOOTPRINT-DESIGN.md, UI): two sections,
// Needs you and Cleaned up. No checkboxes, no batch actions: each card's own
// button is the decision, so Clean up here archives straight away and
// answers with an Undo toast rather than a confirmation.
import { useCallback, useMemo, useState } from "react";
import { Button } from "../../components/Button/Button";
import { Dialog } from "../../components/Dialog/Dialog";
import type { ToastTone } from "../../components/Toast/Toast";
import { requestOpenSession } from "../../appNavigation";
import type {
  Footprint,
  FootprintBag,
  FootprintItem,
  FootprintReceipt,
} from "../../router/types";
import { useRelativeNow } from "../../utils/relativeTime";
import { baseName, plural } from "../model";
import { formatBytes } from "../shared/format";
import type { OverviewClient, OverviewState } from "./useOverview";
import { WorkCard } from "./WorkCard";
import {
  WEEK_MS,
  groupReceipts,
  receiptLine,
  undoable,
  undoRefusalText,
  workName,
} from "./wording";
import styles from "./Overview.module.css";

export interface OverviewToast {
  tone: ToastTone;
  title: string;
  description?: string;
  action?: { label: string; onClick: () => void };
}

export interface OverviewViewProps {
  client: OverviewClient;
  footprint: Footprint;
  overview: OverviewState;
  onToast: (t: OverviewToast) => void;
  /** Re-reads the snapshot (a cleanup or restore changed it). */
  onFootprintChanged: () => void;
  /** Storage › / History › on an opened card. */
  onOpenIn: (
    view: "storage" | "history",
    bag: FootprintBag,
    name: string,
  ) => void;
}

const idOf = (b: { repo: string; key: string }) => `${b.repo}\u0000${b.key}`;
const receiptId = (r: FootprintReceipt) =>
  `${r.repo}\u0000${r.bag_key}\u0000${r.cleaned_at}`;
const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

export function OverviewView({
  client,
  footprint,
  overview,
  onToast,
  onFootprintChanged,
  onOpenIn,
}: OverviewViewProps) {
  const now = useRelativeNow();
  const [openId, setOpenId] = useState<string | null>(null);
  const [asking, setAsking] = useState<ReadonlySet<string>>(new Set());
  const [acting, setActing] = useState<ReadonlySet<string>>(new Set());
  const [undoing, setUndoing] = useState<ReadonlySet<string>>(new Set());
  const [told, setTold] = useState<{
    session: string;
    sessionId?: string;
  } | null>(null);

  const byId = useMemo(() => {
    const m = new Map<string, FootprintItem>();
    for (const r of footprint.repos) for (const i of r.items) m.set(i.id, i);
    return m;
  }, [footprint]);

  const { plan, receipts, cards, reload, error } = overview;
  const openBag = openId ? cards.find((b) => idOf(b) === openId) : undefined;

  const mark = (set: ReadonlySet<string>, id: string, on: boolean) => {
    const next = new Set(set);
    if (on) next.add(id);
    else next.delete(id);
    return next;
  };
  const refresh = useCallback(() => {
    void reload();
    onFootprintChanged();
  }, [reload, onFootprintChanged]);

  const restoreAll = useCallback(
    async (label: string, refs: { repo: string; ref: string }[]) => {
      try {
        for (const r of refs)
          await client.restoreFootprintArchive(r.repo, r.ref);
        onToast({
          tone: "ok",
          title: `Restored ${label}`,
          description: "Back as a branch (no folder).",
        });
      } catch (e) {
        onToast({
          tone: "bad",
          title: `Couldn't restore ${label}`,
          description: message(e),
        });
      }
      refresh();
    },
    [client, onToast, refresh],
  );

  // The card's Clean up writes a receipt (the Router does, when it knows the
  // work), so its toast Undo is the row's Undo: find that receipt and undo it.
  // Without one (work the plan didn't list) it falls back to restoring each tip.
  const undoCleanup = async (
    bag: FootprintBag,
    name: string,
    refs: { repo: string; ref: string }[],
  ) => {
    try {
      const list = await client.listFootprintReceipts(
        new Date(Date.now() - WEEK_MS).toISOString(),
      );
      const hit = list.find(
        (r) =>
          r.repo === bag.repo &&
          r.bag_key === bag.key &&
          !r.undone_at &&
          r.id != null,
      );
      if (hit?.id != null) {
        await undoReceipt(hit);
        return;
      }
    } catch {
      // fall through to the per-tip restore
    }
    await restoreAll(name, refs);
  };

  const cleanUp = async (bag: FootprintBag, name: string) => {
    const id = idOf(bag);
    setActing((s) => mark(s, id, true));
    try {
      // The card is the decision: no second confirmation. Review items are
      // included on purpose (the meta line already warned about uncommitted
      // changes); every tip is archived for 30 days.
      // discard_uncommitted only when the card said so ("Clean up discards it"): the user's
      // decision covers exactly what the meta line warned about.
      const discard = (bag.warnings ?? []).some((w) => /uncommitted/i.test(w));
      const res = await client.cleanupFootprint({
        mode: "remove",
        items: bag.members,
        confirm_review: true,
        // ...and only the state the card was drawn from: what changed since is skipped by the Router.
        ...(discard
          ? {
              discard_uncommitted: true,
              uncommitted_fingerprints: bag.uncommitted ?? {},
            }
          : {}),
      });
      const discarded = res.done.reduce(
        (n, d) => n + (d.discards_uncommitted ?? 0),
        0,
      );
      const refs = res.done
        .filter((d) => d.archive_ref)
        .map((d) => ({ repo: d.repo, ref: d.archive_ref! }));
      if (res.done.length === 0) {
        onToast({
          tone: "warn",
          title: `Couldn't clean up ${name}`,
          description: res.skipped[0]?.reason ?? "Nothing was removed.",
        });
      } else {
        onToast({
          tone: "ok",
          title: `Cleaned up ${name}`,
          description:
            discarded > 0
              ? `${formatBytes(res.bytes)} freed · ${plural(discarded, "uncommitted change")} discarded · Undo restores the branches`
              : `${formatBytes(res.bytes)} freed. Undo for 30 days from Cleaned up.`,
          action: refs.length
            ? {
                label: "Undo",
                onClick: () => void undoCleanup(bag, name, refs),
              }
            : undefined,
        });
      }
    } catch (e) {
      onToast({
        tone: "bad",
        title: `Couldn't clean up ${name}`,
        description: message(e),
      });
    } finally {
      setActing((s) => mark(s, id, false));
      refresh();
    }
  };

  const keep = async (bag: FootprintBag, name: string) => {
    const id = idOf(bag);
    setActing((s) => mark(s, id, true));
    try {
      await client.keepFootprintWork(bag.repo, bag.key);
      onToast({
        tone: "ok",
        title: `Kept ${name}`,
        description:
          "It won't be asked about again until one of its branches changes.",
      });
    } catch (e) {
      onToast({
        tone: "bad",
        title: `Couldn't keep ${name}`,
        description: message(e),
      });
    } finally {
      setActing((s) => mark(s, id, false));
      refresh();
    }
  };

  const ask = async (bag: FootprintBag, name: string) => {
    const id = idOf(bag);
    setAsking((s) => mark(s, id, true));
    try {
      await client.askFootprintSession(bag.repo, bag.key);
      setTold({
        session: bag.owner.session_name || name,
        sessionId: bag.card?.ask_state?.session_id || bag.owner.session_id,
      });
      await reload();
    } catch (e) {
      onToast({
        tone: "bad",
        title: "Couldn't ask the session",
        description: message(e),
      });
    } finally {
      setAsking((s) => mark(s, id, false));
    }
  };

  const goTo = (bag: FootprintBag) => {
    const sid = bag.card?.ask_state?.session_id || bag.owner.session_id;
    if (sid) requestOpenSession(sid);
  };

  // Undoes one Cleaned up row through the Router, which restores every tip or
  // none and marks the row undone; the row then reads "Undone".
  async function undoReceipt(r: FootprintReceipt) {
    const id = receiptId(r);
    if (r.id == null) {
      onToast({
        tone: "bad",
        title: `Couldn't restore ${r.name}`,
        description: "This row has no id to undo.",
      });
      return;
    }
    setUndoing((s) => mark(s, id, true));
    try {
      const res = await client.undoFootprintReceipt(r.id);
      if (res.undone) {
        onToast({
          tone: "ok",
          title: `Restored ${r.name}`,
          description: `Back as a branch in ${baseName(r.repo)} (no folder).`,
        });
      } else {
        onToast({
          tone: "warn",
          title: `Couldn't restore ${r.name}`,
          description: undoRefusalText(res),
        });
      }
    } catch (e) {
      onToast({
        tone: "bad",
        title: `Couldn't restore ${r.name}`,
        description: message(e),
      });
    } finally {
      setUndoing((s) => mark(s, id, false));
      refresh();
    }
  }
  const undo = undoReceipt;

  const cardFor = (bag: FootprintBag, open: boolean) => {
    const name = workName(bag, byId);
    const id = idOf(bag);
    return (
      <WorkCard
        key={id}
        bag={bag}
        name={name}
        now={now}
        open={open}
        members={
          open
            ? bag.members.map(
                (m) => byId.get(m)?.branch ?? m.slice(m.lastIndexOf("#") + 1),
              )
            : undefined
        }
        askPending={asking.has(id)}
        busy={acting.has(id)}
        onCleanUp={() => void cleanUp(bag, name)}
        onKeep={() => void keep(bag, name)}
        onAsk={() => void ask(bag, name)}
        onGoToSession={() => goTo(bag)}
        onOpen={open ? undefined : () => setOpenId(id)}
        onOpenIn={open ? (v) => onOpenIn(v, bag, name) : undefined}
      />
    );
  };

  if (!plan && !error) return <div className={styles.loading}>Loading…</div>;

  if (openBag) {
    return (
      <div className={styles.overview} data-testid="footprint-overview">
        <button
          type="button"
          className={styles.back}
          onClick={() => setOpenId(null)}
        >
          ‹ Overview
        </button>
        {cardFor(openBag, true)}
        {told && <AskedDialog told={told} onClose={() => setTold(null)} />}
      </div>
    );
  }

  const groups = groupReceipts(receipts ?? []);
  return (
    <div className={styles.overview} data-testid="footprint-overview">
      {error && (
        <div className={styles.error}>Couldn't read the plan: {error}</div>
      )}
      <section className={styles.sec} aria-labelledby="fp-needs-you">
        <div className={styles.sh}>
          <h4 id="fp-needs-you">
            <span className={styles.dotAsk} aria-hidden />
            Needs you
          </h4>
          {cards.length > 0 && (
            <span className={styles.n}>
              {cards.length === 1 ? "1 question" : `${cards.length} questions`}
            </span>
          )}
        </div>
        {cards.length === 0 ? (
          <p className={styles.empty}>Nothing needs you.</p>
        ) : (
          cards.map((b) => cardFor(b, false))
        )}
      </section>

      <section className={styles.sec} aria-labelledby="fp-cleaned-up">
        <div className={styles.sh}>
          <h4 id="fp-cleaned-up">
            <span className={styles.dotDone} aria-hidden />
            Cleaned up
          </h4>
          <span className={styles.n}>this week · undoable for 30 days</span>
        </div>
        {groups.length === 0 ? (
          <p className={styles.empty}>Nothing cleaned up this week.</p>
        ) : (
          groups.map((g) => (
            <div
              key={g.key}
              className={styles.group}
              data-testid="overview-receipt-group"
            >
              <div className={styles.gh}>
                {g.session ? (
                  <>
                    From <em>{g.session}</em>
                  </>
                ) : (
                  "Build caches"
                )}
              </div>
              {g.receipts.map((r) => (
                <div
                  key={receiptId(r)}
                  className={styles.rc}
                  data-testid="overview-receipt"
                >
                  <span className={styles.edge} aria-hidden />
                  <div>
                    <div className={styles.rt}>{r.name}</div>
                    <div className={styles.rf}>{receiptLine(r, now)}</div>
                  </div>
                  <span className={styles.sz}>{formatBytes(r.bytes)}</span>
                  {r.undone_at ? (
                    <span className={styles.undone}>Undone</span>
                  ) : undoable(r, now) ? (
                    <button
                      type="button"
                      className={styles.undo}
                      aria-label={`Undo: ${r.name}`}
                      disabled={undoing.has(receiptId(r))}
                      onClick={() => void undo(r)}
                    >
                      Undo
                    </button>
                  ) : (
                    <span />
                  )}
                </div>
              ))}
            </div>
          ))
        )}
      </section>
      {told && <AskedDialog told={told} onClose={() => setTold(null)} />}
    </div>
  );
}

function AskedDialog({
  told,
  onClose,
}: {
  told: { session: string; sessionId?: string };
  onClose: () => void;
}) {
  return (
    <Dialog
      title="Asked the session"
      onDismiss={onClose}
      actions={
        <>
          <Button variant="primary" data-autofocus onClick={onClose}>
            Stay here
          </Button>
          <Button
            variant="secondary"
            disabled={!told.sessionId}
            onClick={() => {
              if (told.sessionId) requestOpenSession(told.sessionId);
              onClose();
            }}
          >
            Go to session
          </Button>
        </>
      }
    >
      <p>
        I bumped the agent to check if this work has shipped. The reply will
        show up here and you can jump to the agent's session if you want to see
        it work.
      </p>
    </Dialog>
  );
}
