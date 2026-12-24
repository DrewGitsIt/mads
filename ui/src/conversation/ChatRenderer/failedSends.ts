import type { TranscriptMessage } from "../../router/types";
import type { KeyedRow } from "../keyed/conversation";
import { joinRows } from "../keyed/joinRule";

/** One earlier send of the same text that failed. */
export interface FailedAttempt {
  error: string;
  timestamp?: string;
  /** "auth" when the harness refused it for a signed-out login (its error row's `error_kind`). */
  errorKind?: TranscriptMessage["error_kind"];
}

/** What the conversation shows about a user message's delivery. */
export interface Delivery {
  /** Set when this send failed: the reason, shown in place of a reply. */
  error?: string;
  /** Why `error`, when the harness classified it: "auth" for a signed-out login. */
  errorKind?: TranscriptMessage["error_kind"];
  /** Earlier identical sends that failed, folded into this one — oldest first. */
  attempts: FailedAttempt[];
}

/** A failed send's reason when nothing better is known. */
export const UNDELIVERED = "Your message didn't reach the agent.";

/** Entries that open a new exchange: the human's turn, or one nobody typed. */
const BOUNDARY = new Set<TranscriptMessage["role"]>(["user", "notification", "inbound", "compact"]);

/** The human's own message — not a linked session's or mads's inject. */
const isOwnSend = (m: KeyedRow) => m.role === "user" && !m.attribution;

type Segment = { own: true; user: KeyedRow; replies: KeyedRow[] } | { own: false; rows: KeyedRow[] };

/**
 * Collapses failed sends in the keyed list. A send fails two ways:
 * - the stream said so: its user_message came back `unsaved` (`failed`),
 *   the send never reached the agent. `reason` (the send's HTTP error or the
 *   stream's error frame) explains the latest such send; any other reads
 *   UNDELIVERED. A send refused before it became a turn is such a row too
 *   (a `failedSend`), with its `failedKind` ("auth" for a harness that
 *   refused to start signed out) as the failure's kind.
 * - the transcript says so: its only replies are the harness's error
 *   entries (agent, `is_error`: an expired login, an unreachable API, no
 *   credits). The error entries are dropped and the message carries the
 *   error itself.
 * When the next message is the same text again — a retry, from the Retry
 * button or typed by hand — the failed one is hidden too and folded into
 * that resend as a failed attempt, so one message reads once however many
 * tries it took.
 *
 * A reply that got anywhere — any tool call, any non-error text — makes the
 * exchange delivered, even if it ended in an error. A message with no reply
 * yet (a turn in flight) is not failed.
 *
 * Display only: the provider's own history still holds every attempt.
 * `delivery` is keyed by row key.
 */
export function collapseFailedSends(
  rows: KeyedRow[],
  reason?: string,
): { rows: KeyedRow[]; delivery: Map<string, Delivery> } {
  const segments: Segment[] = [];
  for (const m of rows) {
    const last = segments[segments.length - 1];
    if (isOwnSend(m)) segments.push({ own: true, user: m, replies: [] });
    else if (!last || BOUNDARY.has(m.role)) segments.push({ own: false, rows: [m] });
    else if (last.own) last.replies.push(m);
    else last.rows.push(m);
  }
  const lastFailed = [...rows].reverse().find((r) => r.failed && isOwnSend(r));

  const out: KeyedRow[] = [];
  const delivery = new Map<string, Delivery>();
  let attempts: FailedAttempt[] = [];
  segments.forEach((seg, k) => {
    if (!seg.own) {
      attempts = [];
      out.push(...seg.rows);
      return;
    }
    const failure: FailedAttempt | undefined = seg.user.failed
      ? {
          error: (seg.user === lastFailed ? reason : undefined) || UNDELIVERED,
          timestamp: seg.user.timestamp,
          ...(seg.user.failedKind ? { errorKind: seg.user.failedKind } : {}),
        }
      : failureOf(seg.replies);
    // A transcript failure's replies are the harness's errors, carried on
    // the message instead; whatever follows a send the stream failed isn't
    // its reply (it never reached the agent), so it stays.
    const kept = failure && !seg.user.failed ? [] : seg.replies;
    const next = segments[k + 1];
    if (failure && kept.length === 0 && next?.own && sameText(next.user, seg.user)) {
      attempts = [...attempts, failure];
      return;
    }
    if (failure || attempts.length > 0) {
      delivery.set(seg.user.key, { error: failure?.error, errorKind: failure?.errorKind, attempts });
    }
    attempts = [];
    out.push(seg.user, ...kept);
  });
  return { rows: out, delivery };
}

/**
 * The text of the conversation's latest send when that send failed because
 * its login was signed out (its error row's `error_kind` is "auth"); else
 * undefined. It is the one message mads resends by itself after a sign-in
 * (docs/AUTH-SIGNIN-DESIGN.md): the latest send, and only for auth. An
 * earlier failure, or a latest send that failed any other way, waits for
 * Retry. `rows` and `reason` are what ChatRenderer is handed.
 */
export function latestAuthFailure(rows: KeyedRow[], reason?: string): string | undefined {
  const { rows: shown, delivery } = collapseFailedSends(joinRows(rows), reason);
  const latest = [...shown].reverse().find(isOwnSend);
  if (!latest) return undefined;
  const d = delivery.get(latest.key);
  return d?.error && d.errorKind === "auth" ? (latest.text ?? "") : undefined;
}

/** The exchange's failure when every reply is a harness error; else undefined. */
function failureOf(replies: KeyedRow[]): FailedAttempt | undefined {
  if (replies.length === 0 || !replies.every((r) => r.role === "agent" && r.is_error)) return undefined;
  const last = replies[replies.length - 1];
  const failure: FailedAttempt = { error: last.text?.trim() || "The agent hit an error.", timestamp: last.timestamp };
  if (last.error_kind) failure.errorKind = last.error_kind;
  return failure;
}

function sameText(a: KeyedRow, b: KeyedRow): boolean {
  return (a.text ?? "").trim() === (b.text ?? "").trim();
}
