// The overview's words (docs/FOOTPRINT-DESIGN.md, UI): every card is one
// question, one answer in the question's own words, one meta line. Kept pure
// so the tests pin the wording without rendering.
import type {
  FootprintAskState,
  FootprintBag,
  FootprintCard,
  FootprintCardAnswer,
  FootprintItem,
  FootprintReceipt,
  FootprintUndoResult,
} from "../../router/types";
import { formatCalendarStamp } from "../../utils/relativeTime";
import { plural } from "../model";
import { formatBytes, formatShortDate } from "../shared/format";

const DAY = 24 * 60 * 60 * 1000;

/** The UI's name for a piece of work: the T3 job's name (when the bag carries one), else its root branch's subject, else the branch. */
export function workName(
  bag: FootprintBag,
  byId: ReadonlyMap<string, FootprintItem>,
): string {
  const named = (bag as FootprintBag & { name?: string }).name;
  if (named) return named;
  const root = byId.get(bag.members[0] ?? "");
  return root?.subject || root?.branch || bag.key;
}

/** The card's question, in the work's name. */
export function questionText(card: FootprintCard, name: string): string {
  switch (card.kind) {
    case "in_main":
      return `Is ${name} already in main?`;
    case "still_going":
      return `Is ${name} still going?`;
    case "nobody_claims":
      return `Nobody claims "${name}". Is it still needed?`;
  }
}

const ANSWER_WORD: Record<FootprintCardAnswer, string> = {
  yes: "Yes",
  mostly: "Mostly",
  partly: "Partly",
  no: "No",
};

/** Whole days since `iso`, or null when unknown (the zero time counts as unknown). */
export function daysSince(iso: string | undefined, now: number): number | null {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t) || new Date(t).getUTCFullYear() < 1971) return null;
  return Math.max(0, Math.floor((now - t) / DAY));
}

function untouchedText(bag: FootprintBag, now: number): string | null {
  const d = daysSince(bag.untouched_since, now);
  return d === null ? null : `untouched ${plural(d, "day")}`;
}

/**
 * The answer line: a lead word that is the first word of the line (the
 * answer for in_main, "Not" otherwise) and the rest. `quiet` marks the
 * "Not checked yet." line, which is deliberately not an answer.
 */
export function answerParts(
  bag: FootprintBag,
  card: FootprintCard,
  now: number,
): { lead: string; rest: string; quiet: boolean } {
  if (card.kind === "in_main") {
    if (card.answer)
      return {
        lead: `${ANSWER_WORD[card.answer]}.`,
        rest: card.evidence ?? "",
        quiet: false,
      };
    return { lead: "Not checked yet.", rest: "", quiet: true };
  }
  if (card.kind === "nobody_claims" && card.in_main) {
    // Already in main and nobody made it: nothing would be lost.
    const since = daysSince(bag.untouched_since, now) === null ? "" : formatShortDate(bag.untouched_since);
    return {
      lead: since ? `It's in main since ${since}.` : "It's in main.",
      rest: "No session made it.",
      quiet: false,
    };
  }
  const idle = untouchedText(bag, now);
  const base = idle ? `Not in main, ${idle}.` : "Not in main.";
  if (card.kind === "nobody_claims")
    return { lead: base, rest: "No session made it.", quiet: false };
  const who = bag.owner.session_name;
  return {
    lead: base,
    rest: who ? `${who} is asleep.` : "Its session is asleep.",
    quiet: false,
  };
}

export type ButtonId = "clean_up" | "keep";

/** The one emphasised button: the reply's answer when the session replied, else the checked answer, else the plan's. */
export function primaryOf(card: FootprintCard): ButtonId {
  const reply =
    card.ask_state?.status === "replied"
      ? card.ask_state.reply_answer
      : undefined;
  if (reply) return reply === "drop" ? "clean_up" : "keep";
  if (card.answer)
    return card.answer === "yes" || card.answer === "mostly"
      ? "clean_up"
      : "keep";
  return card.primary;
}

/** Meta line pieces (joined with " · "); warnings come separately so they can take the warning color. */
export function metaParts(bag: FootprintBag, now: number): string[] {
  const hasFolder = bag.bytes > 0;
  const parts = [
    plural(bag.members.length, "branch", "branches") +
      (hasFolder ? "" : ", no folder"),
  ];
  if (bag.owner.session_name) parts.push(bag.owner.session_name);
  const idle = untouchedText(bag, now);
  if (idle) parts.push(idle);
  if (hasFolder) parts.push(formatBytes(bag.bytes));
  return parts;
}

/** What a session's reply says before its reason. */
export const REPLY_LEAD = {
  ship: "Ship it.",
  drop: "Drop it.",
  keep: "Keep it.",
} as const;

/** Where the third button stands. */
export interface AskView {
  label: "Ask the session" | "Ask again" | "Waiting";
  disabled: boolean;
  waiting: boolean;
  /** Under the button, when it is disabled for a reason. */
  reason?: string;
}

/** "Couldn't reach <session>: <why>" for a failed ask (the backend's reason is the bare clause, e.g. "its conversation expired"). */
export function failureReason(reason: string | undefined, session: string | undefined): string {
  const why = (reason ?? "").trim();
  if (/^couldn't reach/i.test(why)) return why;
  return `Couldn't reach ${session || "the session"}${why ? `: ${why}` : ""}`;
}

export function askView(card: FootprintCard, pending: boolean, session?: string): AskView {
  const st: FootprintAskState | undefined = card.ask_state;
  if (pending || st?.status === "waiting") return { label: "Waiting", disabled: true, waiting: true };
  if (st?.status === "failed") {
    // An expired conversation can't be asked again; any other failure (the wake or send failed) can.
    const reason = failureReason(st.reason || card.ask.reason, session);
    if (!card.ask.available) return { label: "Ask the session", disabled: true, waiting: false, reason };
    return { label: "Ask again", disabled: false, waiting: false, reason };
  }
  const label = st?.status === "replied" || st?.status === "unclear" ? "Ask again" : "Ask the session";
  if (!card.ask.available) return { label, disabled: true, waiting: false, reason: card.ask.reason };
  return { label, disabled: false, waiting: false };
}

// --- Cleaned up ---

/** Receipts cleaned within a week count in the hero. */
export const WEEK_MS = 7 * DAY;

export function cleanedBytes(receipts: readonly FootprintReceipt[]): number {
  return receipts.reduce((sum, r) => sum + Math.max(0, r.bytes), 0);
}

/** Can the row still be undone? Only removals not yet undone, while their archive lasts. */
export function undoable(r: FootprintReceipt, now: number): boolean {
  return (
    r.kind === "removed" &&
    !r.undone_at &&
    r.archive_refs.length > 0 &&
    Date.parse(r.undoable_until) > now
  );
}

/** "Found in main Dec 1 · folder untouched 19 days · cleaned up today 10:12"; "Folders unused 9 days · cleared Thu 10:12". */
export function receiptLine(r: FootprintReceipt, now: number): string {
  const when = formatCalendarStamp(r.cleaned_at, now);
  const days = r.untouched_days ? plural(r.untouched_days, "day") : "";
  if (r.kind === "cleared_rebuildables") {
    return [
      days ? `Folders unused ${days}` : "Folders unused",
      `cleared ${when}`,
    ].join(" · ");
  }
  const parts: string[] = [];
  if (r.found_in_main_at)
    parts.push(`Found in main ${formatShortDate(r.found_in_main_at)}`);
  if (days) parts.push(`folder untouched ${days}`);
  parts.push(`cleaned up ${when}`);
  return parts.join(" · ");
}

export interface ReceiptGroup {
  /** "From <session>" or "Build caches". */
  key: string;
  session: string | null;
  receipts: FootprintReceipt[];
}

/** Receipts grouped by the session that made the work (newest group first), build caches last. */
export function groupReceipts(
  receipts: readonly FootprintReceipt[],
): ReceiptGroup[] {
  const sorted = [...receipts].sort(
    (a, b) => Date.parse(b.cleaned_at) - Date.parse(a.cleaned_at),
  );
  const groups = new Map<string, ReceiptGroup>();
  const caches: FootprintReceipt[] = [];
  for (const r of sorted) {
    if (r.kind === "cleared_rebuildables" || !r.session_name) {
      caches.push(r);
      continue;
    }
    const g = groups.get(r.session_name) ?? {
      key: `from:${r.session_name}`,
      session: r.session_name,
      receipts: [],
    };
    g.receipts.push(r);
    groups.set(r.session_name, g);
  }
  const out = [...groups.values()];
  if (caches.length)
    out.push({ key: "caches", session: null, receipts: caches });
  return out;
}

/** The toast text for an Undo the Router refused (POST /footprint/receipts/undo, 409). */
export function undoRefusalText(
  res: Extract<FootprintUndoResult, { undone: false }>,
): string {
  const names = (res.branches ?? []).join(", ");
  switch (res.reason) {
    case "name_taken":
      return names
        ? `A branch named ${names} already exists, so nothing was restored`
        : "A branch with that name already exists, so nothing was restored";
    case "expired":
      return "Too late to undo: the archive expired";
    case "archive_gone":
      return "Its archived work is gone, so nothing was restored";
    case "already_undone":
      return "Already undone";
    case "nothing_to_undo":
      return "Nothing to undo: this only cleared build caches";
    case "repo_unknown":
      return "Its repo isn't in Footprint any more";
    default:
      return res.error || "Couldn't undo";
  }
}
