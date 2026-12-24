// One Needs you card (docs/FOOTPRINT-DESIGN.md, UI): question, answer, meta;
// the same three buttons in the same slots on every card, the answer only
// picking which one is emphasised. The opened card is this same card, bigger.
import { Button } from "../../components/Button/Button";
import type { FootprintBag } from "../../router/types";
import {
  answerParts,
  askView,
  metaParts,
  primaryOf,
  questionText,
  REPLY_LEAD,
} from "./wording";
import styles from "./Overview.module.css";

export interface WorkCardProps {
  bag: FootprintBag;
  name: string;
  now: number;
  /** The Ask click is in flight: show Waiting before the plan says so. */
  askPending: boolean;
  /** A Clean up or Keep is in flight. */
  busy: boolean;
  /** The opened (drill-down) card: bigger, with its members and where to look next. */
  open?: boolean;
  members?: string[];
  onCleanUp: () => void;
  onKeep: () => void;
  onAsk: () => void;
  onGoToSession: () => void;
  /** Absent on the opened card. */
  onOpen?: () => void;
  onOpenIn?: (view: "storage" | "history") => void;
}

export function WorkCard({
  bag,
  name,
  now,
  askPending,
  busy,
  open,
  members,
  onCleanUp,
  onKeep,
  onAsk,
  onGoToSession,
  onOpen,
  onOpenIn,
}: WorkCardProps) {
  const card = bag.card!;
  const answer = answerParts(bag, card, now);
  const primary = primaryOf(card);
  const ask = askView(card, askPending, bag.owner.session_name);
  const state = card.ask_state;
  const session = bag.owner.session_name || "The session";
  const reasonId = `why-${bag.repo}-${bag.key}`;
  const buttons = (
    <>
      <Button
        size="sm"
        variant={primary === "clean_up" ? "primary" : "secondary"}
        disabled={busy}
        onClick={onCleanUp}
      >
        Clean up
      </Button>
      <Button
        size="sm"
        variant={primary === "keep" ? "primary" : "secondary"}
        disabled={busy}
        onClick={onKeep}
      >
        Keep
      </Button>
      <Button
        size="sm"
        variant="secondary"
        disabled={ask.disabled}
        aria-describedby={ask.reason ? reasonId : undefined}
        onClick={onAsk}
      >
        {ask.waiting && <span className={styles.spin} aria-hidden />}
        {ask.label}
      </Button>
      {ask.reason && (
        <span id={reasonId} className={styles.why}>
          {ask.reason}
        </span>
      )}
    </>
  );

  return (
    <article
      className={open ? styles.cardOpen : styles.card}
      data-testid="overview-card"
      data-work={bag.key}
      aria-label={questionText(card, name)}
    >
      <div className={styles.q}>{questionText(card, name)}</div>
      <div className={answer.quiet ? styles.aQuiet : styles.a}>
        <b>{answer.lead}</b>
        {answer.rest && <> {answer.rest}</>}
      </div>
      <div className={styles.meta}>
        {metaParts(bag, now).join(" · ")}
        {(bag.warnings ?? []).map((w) => (
          <span key={w}>
            {" · "}
            <span className={styles.warn}>{w}</span>
          </span>
        ))}
      </div>
      {open && members && members.length > 0 && (
        <div className={styles.members} data-testid="overview-members">
          {members.slice(0, 12).join(" · ")}
          {members.length > 12 && ` · + ${members.length - 12} more`}
        </div>
      )}
      {state?.status === "replied" && (
        <div className={styles.reply} data-testid="overview-reply">
          <div className={styles.who}>
            <em>{session}</em> replied
          </div>
          <b>{state.reply_answer ? REPLY_LEAD[state.reply_answer] : ""}</b>{" "}
          {state.reply_text}{" "}
          <button type="button" className={styles.link} onClick={onGoToSession}>
            Go to session ›
          </button>
        </div>
      )}
      {state?.status === "unclear" && (
        <div className={styles.reply} data-testid="overview-reply">
          <div className={styles.who}>
            <em>{session}</em> replied, but not with a clear answer
          </div>
          <button type="button" className={styles.link} onClick={onGoToSession}>
            Read it in the session ›
          </button>
        </div>
      )}
      {state?.status === "no_reply" && (
        <div className={styles.replyQuiet} data-testid="overview-reply">
          No reply yet
        </div>
      )}
      <div className={styles.acts} data-testid="overview-actions">
        {buttons}
        {onOpen && (
          <button
            type="button"
            className={styles.openLink}
            onClick={onOpen}
            aria-label={`Open ${name}`}
          >
            Open ›
          </button>
        )}
      </div>
      {open && onOpenIn && (
        <div className={styles.foot}>
          <button
            type="button"
            className={styles.link}
            onClick={() => onOpenIn("storage")}
          >
            Storage ›
          </button>
          <button
            type="button"
            className={styles.link}
            onClick={() => onOpenIn("history")}
          >
            History ›
          </button>
        </div>
      )}
    </article>
  );
}
