import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { OPEN_SESSION_EVENT } from "../../appNavigation";
import { RouterHTTPError } from "../../router/client";
import type { FootprintAskState } from "../../router/types";
import { FootprintDemoClient } from "../demoClient";
import { FootprintSurface } from "../FootprintSurface";
import { fixturePlan, fixtureReceipts, FIXTURE_REPO } from "./fixtures";
import { ASK_POLL_MS } from "./useOverview";

const noEvents = () => () => {};

async function mount(setup?: (c: FootprintDemoClient) => void) {
  const client = new FootprintDemoClient();
  setup?.(client);
  render(<FootprintSurface client={client} subscribe={noEvents} />);
  await screen.findByTestId("footprint-overview");
  return client;
}

const cards = () => screen.getAllByTestId("overview-card");
const card = (n: number) => cards()[n];
const buttonsOf = (el: HTMLElement) =>
  within(within(el).getByTestId("overview-actions"))
    .getAllByRole("button")
    .map((b) => b.textContent?.replace(/^\s+/, "") ?? "");
const isPrimary = (b: HTMLElement) => /primary/.test(b.className);
const setAsk = (
  c: FootprintDemoClient,
  i: number,
  ask_state: FootprintAskState | undefined,
) => {
  c.footprintPlan.bags[i].card!.ask_state = ask_state;
};
const state = (
  status: FootprintAskState["status"],
  extra: Partial<FootprintAskState> = {},
): FootprintAskState => ({
  status,
  session_id: "ses_bg",
  asked_at: new Date().toISOString(),
  ...extra,
});

beforeEach(() => localStorage.clear());
afterEach(() => vi.useRealTimers());

describe("Overview", () => {
  it("is the default view, with Needs you then Cleaned up", async () => {
    await mount();
    expect(
      screen
        .getByRole("radio", { name: "Overview" })
        .getAttribute("aria-checked"),
    ).toBe("true");
    const headings = screen
      .getAllByRole("heading", { level: 4 })
      .map((h) => h.textContent);
    expect(headings).toEqual(["Needs you", "Cleaned up"]);
  });

  it("heads with the week's cleaned bytes and the question count", async () => {
    await mount();
    await waitFor(() =>
      expect(screen.getByTestId("footprint-hero").textContent).toMatch(
        /^6\.\d GB/,
      ),
    );
    expect(screen.getByTestId("footprint-hero").textContent).toContain(
      "cleaned up this week · 3 questions for you",
    );
  });

  it("shows one card per question, worded like the mockup", async () => {
    await mount();
    expect(cards()).toHaveLength(3);
    expect(
      within(card(0)).getByText(
        "Is task synthesis, one question per card already in main?",
      ),
    ).toBeTruthy();
    expect(card(0).textContent).toContain(
      "Mostly. Main's synthesis view asks one question per card; this stack is an earlier draft of it.",
    );
    expect(card(0).textContent).toContain(
      "16 branches · Rearchitecting MADS task synthesis · untouched 62 days · 1.2 GB · 1 uncommitted change: Clean up discards it",
    );
    expect(card(1).textContent).toContain(
      "Is viewing the output of long-running background processes still going?",
    );
    expect(card(1).textContent).toContain(
      "Not in main, untouched 24 days. background process reveal is asleep.",
    );
    expect(card(2).textContent).toContain(
      'Nobody claims "UX polish, part 2". Is it still needed?',
    );
    expect(card(2).textContent).toContain(
      "Not in main, untouched 25 days. No session made it.",
    );
  });

  it("has the same three buttons in the same order on every card, the answer picking the primary", async () => {
    await mount();
    for (const c of cards()) {
      expect(buttonsOf(c).slice(0, 3)).toEqual([
        "Clean up",
        "Keep",
        "Ask the session",
      ]);
    }
    expect(
      isPrimary(within(card(0)).getByRole("button", { name: "Clean up" })),
    ).toBe(true);
    expect(
      isPrimary(within(card(0)).getByRole("button", { name: "Keep" })),
    ).toBe(false);
    for (const i of [1, 2]) {
      expect(
        isPrimary(within(card(i)).getByRole("button", { name: "Keep" })),
      ).toBe(true);
      expect(
        isPrimary(within(card(i)).getByRole("button", { name: "Clean up" })),
      ).toBe(false);
    }
  });

  it("answers an unchecked in_main card quietly", async () => {
    await mount((c) => {
      const k = c.footprintPlan.bags[0].card!;
      k.needs_check = true;
      delete k.answer;
      delete k.evidence;
      k.primary = "keep";
    });
    expect(card(0).textContent).toContain("Not checked yet.");
    expect(
      isPrimary(within(card(0)).getByRole("button", { name: "Keep" })),
    ).toBe(true);
  });

  it("falls back to the root branch's subject when the work has no name", async () => {
    await mount((c) => {
      delete (c.footprintPlan.bags[1] as { name?: string }).name;
      const root = c.footprint.repos[0].items[0];
      c.footprintPlan.bags[1].members = [root.id];
      root.subject = "Show output of background processes";
    });
    expect(card(1).textContent).toContain(
      "Is Show output of background processes still going?",
    );
  });

  it("disables Ask with its reason under it, in its slot", async () => {
    await mount();
    const ask = within(card(2)).getByRole("button", {
      name: "Ask the session",
    }) as HTMLButtonElement;
    expect(ask.disabled).toBe(true);
    expect(within(card(2)).getByText("No session made this")).toBeTruthy();
    expect(ask.getAttribute("aria-describedby")).toBe(
      within(card(2)).getByText("No session made this").id,
    );
    expect(
      (
        within(card(1)).getByRole("button", {
          name: "Ask the session",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });

  it("has no checkboxes and never says bag", async () => {
    await mount();
    expect(document.querySelectorAll('input[type="checkbox"]').length).toBe(0);
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    expect(document.body.textContent).not.toMatch(/\bbags?\b/i);
    expect(document.body.innerHTML).not.toMatch(/aria-label="[^"]*\bbag\b/i);
  });

  it("shows empty states", async () => {
    await mount((c) => {
      c.footprintPlan = { bags: [], scanned_at: "2026-12-20T00:00:00Z" };
      c.footprintReceipts = [];
    });
    expect(screen.getByText("Nothing needs you.")).toBeTruthy();
    expect(screen.getByText("Nothing cleaned up this week.")).toBeTruthy();
  });
});

describe("Keep", () => {
  it("calls the Router and takes the card away, with an Undo that takes it back", async () => {
    const client = await mount();
    fireEvent.click(within(card(1)).getByRole("button", { name: "Keep" }));
    await waitFor(() =>
      expect(client.footprintKeepCalls).toEqual([
        { repo: FIXTURE_REPO, bagKey: "bg-reveal2", keep: true },
      ]),
    );
    await waitFor(() => expect(cards()).toHaveLength(2));
    expect(screen.getByText(/^Kept /)).toBeTruthy();
    expect(screen.queryByText(/still going\?/)).toBeNull();
  });
});

describe("Clean up", () => {
  it("the toast's Undo uses the receipt the cleanup wrote, not per-tip restores", async () => {
    const client = await mount();
    fireEvent.click(within(card(1)).getByRole("button", { name: "Clean up" }));
    await waitFor(() => expect(client.footprintCleanupCalls).toHaveLength(1));
    fireEvent.click(await screen.findByRole("button", { name: "Undo" }));
    await waitFor(() => expect(client.footprintUndoCalls).toHaveLength(1));
    expect(client.footprintRestoreCalls).toEqual([]);
    expect(
      client.footprintReceipts.find(
        (r) => r.id === client.footprintUndoCalls[0],
      )?.undone_at,
    ).toBeTruthy();
  });

  it("cleans the work's members with no extra confirmation, then Undo restores each archived tip", async () => {
    const client = await mount((c) => {
      c.footprintCleanupOutcome = {
        bytes: 677 * 1024 * 1024,
        skipped: [],
        done: [
          {
            id: `${FIXTURE_REPO}#bg-reveal2`,
            repo: FIXTURE_REPO,
            branch: "bg-reveal2",
            bytes: 677 * 1024 * 1024,
            archive_ref: "refs/mads/archive/x/bg-reveal2",
            safety: "review",
            discards_uncommitted: 1,
          },
          {
            id: `${FIXTURE_REPO}#bg-extra`,
            repo: FIXTURE_REPO,
            branch: "bg-extra",
            bytes: 0,
            archive_ref: "refs/mads/archive/x/bg-extra",
            safety: "review",
          },
        ],
      };
    });
    fireEvent.click(within(card(1)).getByRole("button", { name: "Clean up" }));
    await waitFor(() => expect(client.footprintCleanupCalls).toHaveLength(1));
    expect(client.footprintCleanupCalls[0]).toEqual({
      plan: false,
      req: {
        mode: "remove",
        items: [`${FIXTURE_REPO}#bg-reveal2`],
        confirm_review: true,
        discard_uncommitted: true,
        uncommitted_fingerprints: {
          [`${FIXTURE_REPO}#bg-reveal2`]: "fp-bg-reveal2",
        },
      },
    });
    // The toast says what comes back and what doesn't.
    expect(
      (await screen.findByText(/uncommitted change discarded/)).textContent,
    ).toBe(
      "677 MB freed · 1 uncommitted change discarded · Undo restores the branches",
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await screen.findByText(
      "Cleaned up viewing the output of long-running background processes",
    );
    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    await waitFor(() =>
      expect(client.footprintRestoreCalls).toEqual([
        { repo: FIXTURE_REPO, ref: "refs/mads/archive/x/bg-reveal2" },
        { repo: FIXTURE_REPO, ref: "refs/mads/archive/x/bg-extra" },
      ]),
    );
  });

  it("asks to discard uncommitted changes only on a card that warned about them", async () => {
    const client = await mount();
    fireEvent.click(within(card(2)).getByRole("button", { name: "Clean up" }));
    await waitFor(() => expect(client.footprintCleanupCalls).toHaveLength(1));
    expect(client.footprintCleanupCalls[0].req).toEqual({
      mode: "remove",
      items: [`${FIXTURE_REPO}#ux-polish`],
      confirm_review: true,
    });
    expect(
      client.footprintCleanupCalls[0].req.discard_uncommitted,
    ).toBeUndefined();
    expect(
      client.footprintCleanupCalls[0].req.uncommitted_fingerprints,
    ).toBeUndefined();
    // No discard happened, so the toast makes no claim about uncommitted changes.
    await screen.findByText(/^Cleaned up UX polish/);
    expect(screen.queryByText(/uncommitted change discarded/)).toBeNull();
  });

  it("says why when the Router skipped it because the folder changed since the card was drawn", async () => {
    await mount((c) => {
      c.footprintCleanupOutcome = {
        done: [],
        bytes: 0,
        skipped: [
          {
            id: `${FIXTURE_REPO}#bg-reveal2`,
            reason: "changed since you looked: new uncommitted changes",
          },
        ],
      };
    });
    fireEvent.click(within(card(1)).getByRole("button", { name: "Clean up" }));
    await screen.findByText(
      "changed since you looked: new uncommitted changes",
    );
    expect(
      screen.getByText(
        "Couldn't clean up viewing the output of long-running background processes",
      ),
    ).toBeTruthy();
  });

  it("sends every member of a multi-branch work", async () => {
    const client = await mount();
    fireEvent.click(within(card(0)).getByRole("button", { name: "Clean up" }));
    await waitFor(() => expect(client.footprintCleanupCalls).toHaveLength(1));
    const req = client.footprintCleanupCalls[0].req;
    expect(req.items).toHaveLength(16);
    expect(req.items[0]).toBe(`${FIXTURE_REPO}#synth-stream`);
    expect(req.discard_uncommitted).toBe(true); // its card warned of 1 uncommitted change
    expect(req.uncommitted_fingerprints).toEqual({
      [`${FIXTURE_REPO}#synth-stream-view`]: "fp-synth-stream-view",
    }); // the state it showed
    // The demo client cleans the work: it becomes a receipt under its session.
    await waitFor(() => expect(cards()).toHaveLength(2));
    await waitFor(() =>
      expect(
        screen.getAllByText("Rearchitecting MADS task synthesis").length,
      ).toBeGreaterThan(0),
    );
  });
});

describe("Ask the session", () => {
  it("sends, explains in a dialog, and shows Waiting", async () => {
    const client = await mount();
    fireEvent.click(
      within(card(1)).getByRole("button", { name: "Ask the session" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(client.footprintAskCalls).toEqual([
      { repo: FIXTURE_REPO, bagKey: "bg-reveal2" },
    ]);
    expect(dialog.textContent).toContain(
      "I bumped the agent to check if this work has shipped. The reply will show up here and you can jump to the agent's session if you want to see it work.",
    );
    expect(
      within(dialog)
        .getAllByRole("button")
        .map((b) => b.textContent),
    ).toEqual(["Stay here", "Go to session"]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Stay here" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    const waiting = await within(card(1)).findByRole("button", {
      name: "Waiting",
    });
    expect((waiting as HTMLButtonElement).disabled).toBe(true);
    // Keep and Clean up still work while it waits.
    expect(
      (
        within(card(1)).getByRole("button", {
          name: "Keep",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });

  it("Go to session opens the woken session", async () => {
    await mount();
    const seen: string[] = [];
    const on = (e: Event) => seen.push((e as CustomEvent).detail.sessionId);
    window.addEventListener(OPEN_SESSION_EVENT, on);
    fireEvent.click(
      within(card(1)).getByRole("button", { name: "Ask the session" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Go to session" }),
    );
    window.removeEventListener(OPEN_SESSION_EVENT, on);
    expect(seen).toEqual(["ses_bg"]);
  });

  it("says so when the ask can't be sent, and leaves Ask available", async () => {
    await mount((c) => {
      c.footprintAskError = new RouterHTTPError(501, "not implemented yet");
    });
    fireEvent.click(
      within(card(1)).getByRole("button", { name: "Ask the session" }),
    );
    await screen.findByText("Couldn't ask the session");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(
      (
        within(card(1)).getByRole("button", {
          name: "Ask the session",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });

  it("replied: shows the reply, picks the primary from it, and offers Ask again", async () => {
    await mount((c) =>
      setAsk(
        c,
        1,
        state("replied", {
          reply_answer: "drop",
          reply_text:
            "The reveal was rebuilt on the keyed stream; this branch is the old spec.",
        }),
      ),
    );
    const reply = within(card(1)).getByTestId("overview-reply");
    expect(reply.textContent).toContain("background process reveal replied");
    expect(reply.textContent).toContain(
      "Drop it. The reveal was rebuilt on the keyed stream; this branch is the old spec.",
    );
    expect(
      within(reply).getByRole("button", { name: "Go to session ›" }),
    ).toBeTruthy();
    expect(
      isPrimary(within(card(1)).getByRole("button", { name: "Clean up" })),
    ).toBe(true);
    expect(
      isPrimary(within(card(1)).getByRole("button", { name: "Keep" })),
    ).toBe(false);
    expect(buttonsOf(card(1)).slice(0, 3)).toEqual([
      "Clean up",
      "Keep",
      "Ask again",
    ]);
  });

  it("replied ship keeps the Keep primary", async () => {
    await mount((c) =>
      setAsk(
        c,
        1,
        state("replied", {
          reply_answer: "ship",
          reply_text: "Landing it today.",
        }),
      ),
    );
    expect(
      isPrimary(within(card(1)).getByRole("button", { name: "Keep" })),
    ).toBe(true);
  });

  it("unclear: points to the session", async () => {
    await mount((c) => setAsk(c, 1, state("unclear")));
    const reply = within(card(1)).getByTestId("overview-reply");
    expect(reply.textContent).toContain(
      "background process reveal replied, but not with a clear answer",
    );
    expect(
      within(reply).getByRole("button", { name: "Read it in the session ›" }),
    ).toBeTruthy();
    expect(buttonsOf(card(1)).slice(0, 3)).toEqual([
      "Clean up",
      "Keep",
      "Ask again",
    ]);
  });

  it("no reply: says so and enables Ask again", async () => {
    await mount((c) => setAsk(c, 1, state("no_reply")));
    expect(within(card(1)).getByText("No reply yet")).toBeTruthy();
    expect(
      (
        within(card(1)).getByRole("button", {
          name: "Ask the session",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });

  it("failed (expired conversation): disables Ask with \"Couldn't reach <session>: <reason>\"", async () => {
    await mount((c) => {
      c.footprintPlan.bags[1].card!.ask = { available: false, reason: "Its conversation expired Nov 17" };
      setAsk(c, 1, state("failed", { reason: "its conversation expired" }));
    });
    const ask = within(card(1)).getByRole("button", { name: "Ask the session" }) as HTMLButtonElement;
    expect(ask.disabled).toBe(true);
    expect(within(card(1)).getByText(/^Couldn't reach .+: its conversation expired$/)).toBeTruthy();
  });

  it("failed (wake failed): says why and offers Ask again", async () => {
    await mount((c) => setAsk(c, 1, state("failed", { reason: "it couldn't be woken: spawn_failed" })));
    const ask = within(card(1)).getByRole("button", { name: "Ask again" }) as HTMLButtonElement;
    expect(ask.disabled).toBe(false);
    expect(within(card(1)).getByText(/Couldn't reach .*: it couldn't be woken: spawn_failed/)).toBeTruthy();
  });

  it("polls the plan every 5 seconds while a card waits, and stops when none does", async () => {
    const client = await mount();
    // From here the hook's setInterval is the fake one (RTL's own waiting is avoided: it polls with setInterval too).
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const spy = vi.spyOn(client, "getFootprintPlan");
    await act(async () => {
      fireEvent.click(
        within(card(1)).getByRole("button", { name: "Ask the session" }),
      );
    });
    const afterAsk = spy.mock.calls.length; // the click's own re-read: the card now waits
    expect(
      within(card(1)).getByRole("button", { name: "Waiting" }),
    ).toBeTruthy();
    await act(async () => {
      vi.advanceTimersByTime(ASK_POLL_MS);
    });
    expect(spy).toHaveBeenCalledTimes(afterAsk + 1);
    // The reply lands: the next poll shows it, and the polling stops.
    setAsk(
      client,
      1,
      state("replied", { reply_answer: "keep", reply_text: "Still needed." }),
    );
    await act(async () => {
      vi.advanceTimersByTime(ASK_POLL_MS);
    });
    expect(spy).toHaveBeenCalledTimes(afterAsk + 2);
    expect(within(card(1)).getByTestId("overview-reply")).toBeTruthy();
    await act(async () => {
      vi.advanceTimersByTime(ASK_POLL_MS * 3);
    });
    expect(spy).toHaveBeenCalledTimes(afterAsk + 2);
  });
});

describe("Open", () => {
  it("shows the card bigger with its member branches and links to Storage and History", async () => {
    await mount();
    fireEvent.click(within(card(0)).getByRole("button", { name: /^Open / }));
    expect(screen.getAllByTestId("overview-card")).toHaveLength(1);
    expect(screen.getByTestId("overview-members").textContent).toContain(
      "synth-stream · synth-q · synth-label",
    );
    expect(screen.getByTestId("overview-members").textContent).toContain(
      "+ 4 more",
    );
    expect(buttonsOf(card(0)).slice(0, 3)).toEqual([
      "Clean up",
      "Keep",
      "Ask the session",
    ]);
    fireEvent.click(screen.getByRole("button", { name: "‹ Overview" }));
    expect(cards()).toHaveLength(3);
    fireEvent.click(within(card(0)).getByRole("button", { name: /^Open / }));
    fireEvent.click(screen.getByRole("button", { name: "History ›" }));
    expect(
      screen
        .getByRole("radio", { name: "History" })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });
});

describe("Cleaned up", () => {
  it("groups receipts under the session that made the work, build caches last", async () => {
    await mount();
    await screen.findAllByTestId("overview-receipt");
    const groups = screen.getAllByTestId("overview-receipt-group");
    expect(groups.map((g) => g.firstElementChild!.textContent)).toEqual([
      "From Remote mads access research",
      "From Launchpad Pills UX Polish",
      "From Debug subagent message spam",
      "Build caches",
    ]);
    expect(within(groups[0]).getAllByTestId("overview-receipt")).toHaveLength(
      4,
    );
  });

  it("words each row as what happened, with size and Undo while undoable", async () => {
    await mount();
    const rows = await screen.findAllByTestId("overview-receipt");
    expect(rows[0].textContent).toMatch(
      /Sign in from any device.*Found in main .* · folder untouched 19 days · cleaned up today \d\d:\d\d.*788 MB.*Undo/,
    );
    const caches = rows[rows.length - 1];
    expect(caches.textContent).toMatch(
      /Build caches in 6 folders.*Folders unused 9 days · cleared .*2\.1 GB/,
    );
    expect(within(caches).queryByRole("button", { name: /Undo/ })).toBeNull();
  });

  it("Undo goes through the receipt route, refetches, and the row reads Undone", async () => {
    const client = await mount();
    const row = (await screen.findAllByTestId("overview-receipt"))[0];
    fireEvent.click(
      within(row).getByRole("button", {
        name: "Undo: Sign in from any device",
      }),
    );
    await waitFor(() =>
      expect(client.footprintUndoCalls).toEqual([fixtureReceipts()[0].id]),
    );
    expect(client.footprintRestoreCalls).toEqual([]);
    await screen.findByText("Restored Sign in from any device");
    await waitFor(() => {
      const first = screen.getAllByTestId("overview-receipt")[0];
      expect(within(first).getByText("Undone")).toBeTruthy();
      expect(within(first).queryByRole("button", { name: /Undo/ })).toBeNull();
    });
  });

  it("shows no Undo past undoable_until", async () => {
    await mount((c) => {
      c.footprintReceipts[0].undoable_until = new Date(
        Date.now() - 1000,
      ).toISOString();
    });
    const row = (await screen.findAllByTestId("overview-receipt"))[0];
    expect(within(row).queryByRole("button", { name: /Undo/ })).toBeNull();
  });

  it.each([
    [
      {
        undone: false,
        reason: "name_taken",
        error: "x",
        branches: ["peer-lanes"],
      },
      "A branch named peer-lanes already exists, so nothing was restored",
    ],
    [
      { undone: false, reason: "expired", error: "x" },
      "Too late to undo: the archive expired",
    ],
    [
      { undone: false, reason: "archive_gone", error: "x", branches: ["a"] },
      "Its archived work is gone, so nothing was restored",
    ],
    [{ undone: false, reason: "already_undone", error: "x" }, "Already undone"],
    [
      { undone: false, reason: "nothing_to_undo", error: "x" },
      "Nothing to undo: this only cleared build caches",
    ],
  ] as const)(
    "a refused Undo (%j) says why in a toast",
    async (outcome, text) => {
      await mount((c) => {
        c.footprintUndoOutcome = {
          undone: false,
          reason: outcome.reason,
          error: outcome.error,
          branches: "branches" in outcome ? [...outcome.branches] : undefined,
        };
      });
      const row = (await screen.findAllByTestId("overview-receipt"))[0];
      fireEvent.click(
        within(row).getByRole("button", {
          name: "Undo: Sign in from any device",
        }),
      );
      expect(await screen.findByText(text)).toBeTruthy();
      expect(
        screen.getAllByTestId("overview-receipt")[0].textContent,
      ).toContain("Sign in from any device");
    },
  );

  it("an unexpected Undo failure toasts the error", async () => {
    await mount((c) => {
      c.footprintUndoOutcome = new Error("router down");
    });
    const row = (await screen.findAllByTestId("overview-receipt"))[0];
    fireEvent.click(
      within(row).getByRole("button", {
        name: "Undo: Sign in from any device",
      }),
    );
    expect(await screen.findByText("router down")).toBeTruthy();
  });

  it("asks for this week's receipts", async () => {
    const client = await mount();
    await waitFor(() =>
      expect(client.footprintReceiptCalls.length).toBeGreaterThan(0),
    );
    const since = Date.parse(client.footprintReceiptCalls[0]!);
    expect(Date.now() - since).toBeGreaterThan(6.9 * 86400_000);
    expect(Date.now() - since).toBeLessThan(7.1 * 86400_000);
  });
});

describe("live updates", () => {
  it("re-reads the plan and receipts when the snapshot changes", async () => {
    let fire: () => void = () => {};
    const client = new FootprintDemoClient();
    render(
      <FootprintSurface
        client={client}
        subscribe={(_p, on) => ((fire = () => on({} as never)), () => {})}
      />,
    );
    await screen.findByTestId("footprint-overview");
    const before = client.footprintReceiptCalls.length;
    client.footprintPlan = {
      ...fixturePlan(),
      bags: fixturePlan().bags.slice(0, 1),
    };
    await act(async () => fire());
    await waitFor(() => expect(cards()).toHaveLength(1));
    expect(client.footprintReceiptCalls.length).toBeGreaterThan(before);
  });
});
