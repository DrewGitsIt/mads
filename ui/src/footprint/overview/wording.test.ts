import { describe, expect, it } from "vitest";
import type {
  FootprintBag,
  FootprintCard,
  FootprintItem,
  FootprintReceipt,
} from "../../router/types";
import { formatShortDate } from "../shared/format";
import { fixturePlan, fixtureReceipts } from "./fixtures";
import { answerParts, askView, failureReason, groupReceipts, metaParts, primaryOf, questionText, receiptLine, undoable, workName } from "./wording";

const NOW = Date.parse("2026-12-20T12:00:00Z");
const [synth, bg, ux] = fixturePlan(NOW).bags;

function card(over: Partial<FootprintCard>): FootprintCard {
  return {
    kind: "in_main",
    needs_check: false,
    primary: "keep",
    ask: { available: true },
    ...over,
  };
}

describe("question and answer", () => {
  it("asks each kind in the work's own name", () => {
    expect(questionText(synth.card!, "task synthesis")).toBe(
      "Is task synthesis already in main?",
    );
    expect(questionText(bg.card!, "the reveal")).toBe(
      "Is the reveal still going?",
    );
    expect(questionText(ux.card!, "UX polish, part 2")).toBe(
      'Nobody claims "UX polish, part 2". Is it still needed?',
    );
  });

  it.each([
    ["yes", "Yes."],
    ["mostly", "Mostly."],
    ["partly", "Partly."],
    ["no", "No."],
  ] as const)("answers in_main with %s as the first word", (answer, lead) => {
    const a = answerParts(
      synth,
      card({ answer, evidence: "Main has it." }),
      NOW,
    );
    expect(a).toEqual({ lead, rest: "Main has it.", quiet: false });
  });

  it("says Not checked yet, quietly, while the check is pending", () => {
    expect(answerParts(synth, card({ needs_check: true }), NOW)).toEqual({
      lead: "Not checked yet.",
      rest: "",
      quiet: true,
    });
  });

  it("answers still_going with idle days and the sleeping session", () => {
    expect(answerParts(bg, bg.card!, NOW)).toEqual({
      lead: "Not in main, untouched 24 days.",
      rest: "background process reveal is asleep.",
      quiet: false,
    });
  });

  it("answers nobody_claims with idle days and no session", () => {
    expect(answerParts(ux, ux.card!, NOW)).toEqual({
      lead: "Not in main, untouched 25 days.",
      rest: "No session made it.",
      quiet: false,
    });
  });

  describe("an in-main nobody_claims card", () => {
    const inMain = card({
      kind: "nobody_claims",
      primary: "clean_up",
      in_main: true,
      ask: { available: false, reason: "No session made this" },
    });
    it("asks the same question as any nobody_claims card", () => {
      expect(questionText(inMain, "Add twincore")).toBe(
        'Nobody claims "Add twincore". Is it still needed?',
      );
    });
    it("says it's in main since the bag's date, and that no session made it", () => {
      const bag: FootprintBag = { ...ux, card: inMain, untouched_since: "2026-10-05T12:00:00Z" };
      expect(answerParts(bag, inMain, NOW)).toEqual({
        lead: `It's in main since ${formatShortDate("2026-10-05T12:00:00Z")}.`,
        rest: "No session made it.",
        quiet: false,
      });
    });
    it("drops the date when the bag doesn't know one", () => {
      const bag: FootprintBag = { ...ux, card: inMain, untouched_since: "0001-01-01T00:00:00Z" };
      expect(answerParts(bag, inMain, NOW)).toEqual({
        lead: "It's in main.",
        rest: "No session made it.",
        quiet: false,
      });
    });
    it("emphasises Clean up and disables Ask with the reason", () => {
      expect(primaryOf(inMain)).toBe("clean_up");
      expect(askView(inMain, false)).toEqual({
        label: "Ask the session",
        disabled: true,
        waiting: false,
        reason: "No session made this",
      });
    });
  });

  it("does not claim a number of days it doesn't know", () => {
    const unknown: FootprintBag = {
      ...ux,
      untouched_since: "0001-01-01T00:00:00Z",
    };
    expect(answerParts(unknown, ux.card!, NOW).lead).toBe("Not in main.");
  });
});

describe("work name", () => {
  const item = (subject: string): FootprintItem =>
    ({ id: "/r#a", branch: "a", subject }) as FootprintItem;
  const bag = { key: "a", members: ["/r#a"] } as FootprintBag;

  it("prefers the bag's name, then the root's subject, then the branch", () => {
    expect(workName({ ...bag, name: "Named" } as FootprintBag, new Map())).toBe(
      "Named",
    );
    expect(workName(bag, new Map([["/r#a", item("Add the find bar")]]))).toBe(
      "Add the find bar",
    );
    expect(workName(bag, new Map([["/r#a", item("")]]))).toBe("a");
    expect(workName(bag, new Map())).toBe("a");
  });
});

describe("primary", () => {
  it("follows the answer: Yes and Mostly clean up, Partly and No keep", () => {
    expect(primaryOf(card({ answer: "yes", primary: "keep" }))).toBe(
      "clean_up",
    );
    expect(primaryOf(card({ answer: "mostly", primary: "keep" }))).toBe(
      "clean_up",
    );
    expect(primaryOf(card({ answer: "partly", primary: "clean_up" }))).toBe(
      "keep",
    );
    expect(primaryOf(card({ answer: "no", primary: "clean_up" }))).toBe("keep");
  });
  it("uses the plan's primary when there is no answer", () => {
    expect(primaryOf(card({ kind: "still_going", primary: "keep" }))).toBe(
      "keep",
    );
    expect(primaryOf(card({ needs_check: true, primary: "clean_up" }))).toBe(
      "clean_up",
    );
  });
  it("lets a session's reply decide: drop cleans up, ship and keep keep", () => {
    const st = (reply_answer: "ship" | "drop" | "keep") => ({
      status: "replied" as const,
      session_id: "s",
      asked_at: "",
      reply_answer,
    });
    expect(
      primaryOf(card({ kind: "still_going", ask_state: st("drop") })),
    ).toBe("clean_up");
    expect(
      primaryOf(card({ kind: "still_going", ask_state: st("ship") })),
    ).toBe("keep");
    expect(primaryOf(card({ answer: "yes", ask_state: st("keep") }))).toBe(
      "keep",
    );
  });
});

describe("meta line", () => {
  it("counts branches, names the session, idle days and size", () => {
    expect(metaParts(synth, NOW)).toEqual([
      "16 branches",
      "Rearchitecting MADS task synthesis",
      "untouched 62 days",
      "1.2 GB",
    ]);
    expect(metaParts(bg, NOW)).toEqual([
      "1 branch",
      "background process reveal",
      "untouched 24 days",
      "677 MB",
    ]);
    expect(metaParts(ux, NOW)).toEqual([
      "1 branch, no folder",
      "untouched 25 days",
    ]);
  });
});

describe("ask button", () => {
  const st = (
    status: "waiting" | "replied" | "unclear" | "no_reply" | "failed",
    reason?: string,
  ) => ({ status, session_id: "s", asked_at: "", reason });
  it("is enabled when the ask works, disabled with its reason when it can't", () => {
    expect(askView(bg.card!, false)).toEqual({
      label: "Ask the session",
      disabled: false,
      waiting: false,
    });
    expect(askView(ux.card!, false)).toMatchObject({
      label: "Ask the session",
      disabled: true,
      reason: "No session made this",
    });
  });
  it("walks the states", () => {
    expect(askView(card({ ask_state: st("waiting") }), false)).toMatchObject({ label: "Waiting", disabled: true, waiting: true });
    expect(askView(card({}), true)).toMatchObject({ label: "Waiting", waiting: true });
    expect(askView(card({ ask_state: st("replied") }), false)).toMatchObject({ label: "Ask again", disabled: false });
    expect(askView(card({ ask_state: st("unclear") }), false)).toMatchObject({ label: "Ask again", disabled: false });
    expect(askView(card({ ask_state: st("no_reply") }), false)).toMatchObject({ label: "Ask the session", disabled: false });
  });
  it("failed: names the session; an expired conversation disables Ask, any other failure offers Ask again", () => {
    const expired = card({ ask: { available: false, reason: "Its conversation expired Nov 17" }, ask_state: st("failed", "its conversation expired") });
    expect(askView(expired, false, "Rearchitecting MADS task synthesis")).toMatchObject({
      label: "Ask the session",
      disabled: true,
      reason: "Couldn't reach Rearchitecting MADS task synthesis: its conversation expired",
    });
    const woke = card({ ask_state: st("failed", "it couldn't be woken: spawn_failed") });
    expect(askView(woke, false, "Sync")).toMatchObject({ label: "Ask again", disabled: false, reason: "Couldn't reach Sync: it couldn't be woken: spawn_failed" });
    expect(askView(woke, false)).toMatchObject({ reason: "Couldn't reach the session: it couldn't be woken: spawn_failed" });
    expect(failureReason("Couldn't reach it: gone", "Sync")).toBe("Couldn't reach it: gone");
  });
});

describe("receipts", () => {
  const receipts = fixtureReceipts(NOW);
  const removed = receipts[0];
  const caches = receipts[receipts.length - 1];

  it("states what happened", () => {
    expect(receiptLine(removed, NOW)).toMatch(
      new RegExp(
        `^Found in main ${formatShortDate(removed.found_in_main_at!)} · folder untouched 19 days · cleaned up today \\d\\d:\\d\\d$`,
      ),
    );
    expect(receiptLine(caches, NOW)).toMatch(
      /^Folders unused 9 days · cleared /,
    );
  });

  it("groups by session, newest first, build caches last", () => {
    const groups = groupReceipts(receipts);
    expect(groups.map((g) => g.session)).toEqual([
      "Remote mads access research",
      "Launchpad Pills UX Polish",
      "Debug subagent message spam",
      null,
    ]);
    expect(groups[0].receipts).toHaveLength(4);
  });

  it("is undoable only for a removal whose archive hasn't expired", () => {
    expect(undoable(removed, NOW)).toBe(true);
    expect(undoable(caches, NOW)).toBe(false);
    expect(
      undoable(
        {
          ...removed,
          undoable_until: "2026-12-01T00:00:00Z",
        } as FootprintReceipt,
        NOW,
      ),
    ).toBe(false);
  });
});
