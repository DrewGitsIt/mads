// @vitest-environment jsdom
// Same jsdom rationale as ConversationTab.test.tsx: ChatRenderer renders
// markdown through DOMPurify, which doesn't sanitize under happy-dom.
//
// Commit and Land in the conversation (docs/SESSION-WORKTREES-DESIGN.md
// D4–D6): the dock's Commit/Land control and ⎇ popover, result cards from
// the event log (replayed and live, rendered once), Undo, and "Ask the agent
// to resolve".
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, act, within } from "@testing-library/react";
import { ConversationTab } from "./ConversationTab";
import {
  FakeRouterClient,
  fixtureConfig,
  fixtureIsolatedRepoState,
  fixtureIsolatedSession,
  fixturePushPreview,
} from "../router/fixtures";
import { FakeEventSource } from "../router/testFakeEventSource";
import type { Envelope, LandResult, TranscriptMessage } from "../router/types";
import { tidyOutsidePrompt } from "./Worktree/worktreeCopy";

vi.mock("@monaco-editor/react", () => ({
  Editor: ({ value }: { value?: string }) => (
    <textarea data-testid="fake-monaco-editor" value={value ?? ""} readOnly />
  ),
}));

if (!window.matchMedia) {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }) as unknown as MediaQueryList;
}

if (typeof window.ResizeObserver === "undefined") {
  window.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
}

const SID = fixtureIsolatedSession.id;
const transcript: TranscriptMessage[] = [
  { role: "user", text: "Fix the deploy script", timestamp: "2026-10-05T14:00:00Z" },
  { role: "agent", text: "Done — the detection works on both runners.", timestamp: "2026-10-05T14:01:00Z" },
];
const landPayload = { kind: "land", branch: "mads/session/session-isolated", base: "main", target_branch: "main" };

let nextSeq = 100;
function envelope(type: string, payload: unknown, seq = nextSeq++): Envelope {
  return { seq, type, timestamp: "2026-10-05T14:05:00Z", actor: "system", session_id: SID, payload };
}

/** Delivers one envelope on the shared control-plane bus. */
function emitControl(type: string, payload: unknown) {
  const source = FakeEventSource.instances.filter((s) => s.url.includes(type)).at(-1);
  expect(source).toBeTruthy();
  act(() => {
    source!.emit(type, JSON.stringify(envelope(type, payload)));
  });
}

function makeClient(session = fixtureIsolatedSession) {
  return new FakeRouterClient({ [SID]: session }, { [SID]: transcript });
}

/** Lands through the confirmation (D12): the dialog opens on the dock's Land; a message is written; Land into main. */
async function confirmLand(message = "deploy: Ubuntu runners") {
  const dialog = await screen.findByRole("alertdialog", { name: "Land mads/session/session-isolated into main?" });
  fireEvent.change(within(dialog).getByLabelText("Landing message"), { target: { value: message } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Land into main" }));
  return dialog;
}

/** The isolated session's repo state with its base `ahead` of origin: what Push would send after Land (D10). */
function baseAhead(client: FakeRouterClient, ahead: number) {
  const own = structuredClone(fixtureIsolatedRepoState);
  own.base_worktree!.ahead = ahead;
  client.sessionRepos[SID] = [own];
}

async function mount(client: FakeRouterClient) {
  render(<ConversationTab sessionId={SID} routerClient={client} />);
  await screen.findByText("Done — the detection works on both runners.");
}

/**
 * The status line's Commit/Land control in a given state. The ⎇ popover has
 * its own "Land into main" button, so the control is found by its
 * data-work-state (the same hook the e2e suite reads), never by name alone.
 */
function workControl(state: "commit" | "land" | "landing" | "outside" | "push"): HTMLButtonElement | null {
  return screen.getByTestId("dock-status").querySelector<HTMLButtonElement>(`[data-work-state="${state}"]`);
}

describe("ConversationTab — Commit and Land", () => {
  beforeEach(() => {
    nextSeq = 100;
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("replays result cards from the event log, so they survive a reload", async () => {
    const client = makeClient();
    client.seedEvent(envelope("commit.created", { hash: "agent00", orphan: true }, 1));
    client.seedEvent(
      envelope("commit.created", { hash: "a41c09e5d2", source: "commit", message: "deploy: use codenames", files: 3 }, 2),
    );
    client.seedEvent(envelope("merge.completed", { ...landPayload, merge_commit: "7be2d31aa", fast_forwarded: true }, 3));
    await mount(client);
    expect(await screen.findByText("Committed 3 files")).toBeTruthy();
    expect(screen.getByText("Landed into main")).toBeTruthy();
    // The agent's own hook-reported commit draws nothing.
    expect(document.querySelectorAll("[data-worktree-card]")).toHaveLength(2);
  });

  it("opens the Commit dialog from the dock when one-click commits are off", async () => {
    const client = makeClient();
    await mount(client);
    fireEvent.click(screen.getByRole("button", { name: /Commit…/ }));
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect(await screen.findByText("scripts/deploy.sh")).toBeTruthy();
    expect(client.commitCalls).toHaveLength(0);
  });

  it("commits in one click with 'Write commit messages for me', shows one card, and Undo takes it back", async () => {
    const client = makeClient();
    vi.spyOn(client, "getConfig").mockResolvedValue({ ...fixtureConfig, auto_commit_messages: true });
    await mount(client);
    // The settings load asynchronously; the one-click path needs both answers.
    await waitFor(async () => {
      fireEvent.click(screen.getByRole("button", { name: /Commit…/ }));
      expect(client.commitCalls.length).toBeGreaterThan(0);
    });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(client.commitCalls[0].req).toEqual({});
    expect(await screen.findByText("Committed 4 files")).toBeTruthy();

    // Its event arrives: still one card.
    emitControl("commit.created", { hash: "a41c09e5d2", source: "commit", message: "drafted", files: 4, drafted: true });
    expect(screen.getAllByText("Committed 4 files")).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Undo" }));
    await waitFor(() => expect(client.undoCalls).toEqual([{ sessionId: SID, hash: "a41c09e5d2" }]));
    expect(await screen.findByText(/Undone — its files are uncommitted again/)).toBeTruthy();
    emitControl("commit.undone", { hash: "a41c09e5d2" });
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  });

  it("always opens the dialog when uncommitted files span more than one repo", async () => {
    const client = makeClient({
      ...fixtureIsolatedSession,
      uncommitted_count: 6,
      repos: [
        { root: "/home/user/.mads/session-worktrees/session-isolated", primary: true, isolated: true, uncommitted_count: 4 },
        { root: "/home/user/repo/learnanywhere", uncommitted_count: 2 },
      ],
    });
    vi.spyOn(client, "getConfig").mockResolvedValue({ ...fixtureConfig, auto_commit_messages: true });
    const status = vi.spyOn(client, "getFastModelStatus");
    await mount(client);
    // Both settings answers are in, so a single repo would commit in one click.
    await waitFor(() => expect(status).toHaveBeenCalled());
    await act(async () => {});
    fireEvent.click(screen.getByRole("button", { name: /Commit…/ }));
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect(client.commitCalls).toHaveLength(0);
  });

  it("Push from the dock confirms, pushes, and says so in a toast", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0, unlanded_count: 0 });
    baseAhead(client, 2);
    await mount(client);
    fireEvent.click(await waitFor(() => workControl("push")!));
    const dialog = await screen.findByRole("alertdialog", { name: "Push mads/session/session-isolated to origin?" });
    expect(client.pushPreviewCalls[0]).toEqual({ sessionId: SID, repo: undefined, target: "base" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Push" }));
    expect(await screen.findByText("Pushed 2 commits to origin/mads/session/session-isolated")).toBeTruthy();
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(client.pushCalls[0].req).toEqual({ target: "base", expect: "c0ffee1234" });
  });

  it("reads Push's count from the repo state and follows repo.changed, not the record (D10)", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0, unlanded_count: 0 });
    baseAhead(client, 3);
    await mount(client);
    expect((await waitFor(() => workControl("push")!)).textContent).toBe("Push ↑3");

    // Another session pushed one of them: the repo moved, and the Router,
    // having recomputed, says the session's repos changed.
    const moved = () => {
      FakeRouterClient.emitRepoChanged("/home/user/repo/mads/.git");
      FakeRouterClient.emitGitStateUpdated(fixtureIsolatedSession.id, ["repos", "counts"]);
    };
    baseAhead(client, 2);
    act(moved);
    await waitFor(() => expect(workControl("push")!.textContent).toBe("Push ↑2"));

    // Everything pushed elsewhere: no Push at all.
    baseAhead(client, 0);
    act(moved);
    await waitFor(() => expect(workControl("push")).toBeNull());
  });

  it("shows Commit and Push together when both apply (D11)", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 2, unlanded_count: 0 });
    baseAhead(client, 3);
    await mount(client);
    await waitFor(() => expect(workControl("push")).toBeTruthy());
    expect(workControl("commit")!.textContent).toContain("Commit… 2");
    fireEvent.click(workControl("push")!);
    expect(await screen.findByRole("alertdialog", { name: "Push mads/session/session-isolated to origin?" })).toBeTruthy();
  });

  it("a conflicted rebase's Ask the agent drafts the rebase in the composer", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0, unlanded_count: 0 });
    baseAhead(client, 1);
    client.pushPreview = { ...fixturePushPreview, remote_branch: "main", behind: 1, incoming: [] };
    client.pushOutcome = { outcome: "conflicted", files: ["scripts/deploy.sh"] };
    const send = vi.spyOn(client, "sendMessage");
    await mount(client);
    fireEvent.click(await waitFor(() => workControl("push")!));
    fireEvent.click(await screen.findByRole("button", { name: "Rebase onto origin and push" }));
    fireEvent.click(await screen.findByRole("button", { name: "Ask the agent to rebase" }));
    const composer = screen.getByPlaceholderText(/message the agent/i) as HTMLTextAreaElement;
    await waitFor(() =>
      expect(composer.value).toBe(
        "Please rebase mads/session/session-isolated onto origin/main and resolve the conflicts in: scripts/deploy.sh.",
      ),
    );
    expect(send).not.toHaveBeenCalled();
    // The composer keeps its draft per session; don't hand it to the next test.
    fireEvent.change(composer, { target: { value: "" } });
  });

  it("falls back to the dialog, with the reason, when a one-click Commit is refused", async () => {
    const client = makeClient();
    vi.spyOn(client, "getConfig").mockResolvedValue({ ...fixtureConfig, auto_commit_messages: true });
    client.commitOutcome = { code: "git_failed", error: "git refused the commit.", detail: "Please tell me who you are." };
    await mount(client);
    await waitFor(async () => {
      fireEvent.click(screen.getByRole("button", { name: /Commit…/ }));
      expect(client.commitCalls.length).toBeGreaterThan(0);
    });
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect(screen.getByText("Please tell me who you are.")).toBeTruthy();
  });

  it("shows Landing… until Land answers, then renders the outcome once though its event also arrives", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0 });
    let answer!: (r: LandResult) => void;
    client.landOutcome = () => new Promise<LandResult>((resolve) => (answer = resolve));
    await mount(client);

    fireEvent.click(workControl("land")!);
    // The click only opens the confirmation (D12).
    expect(client.landCalls).toEqual([]);
    const dialog = await confirmLand();
    await waitFor(() => expect(workControl("landing")?.disabled).toBe(true));
    expect(client.landRequests).toEqual([{ sessionId: SID, req: { message: "deploy: Ubuntu runners" } }]);
    expect((within(dialog).getByRole("button", { name: "Landing…" }) as HTMLButtonElement).disabled).toBe(true);

    await act(async () => {
      answer({ outcome: "refused", reason: "busy", base: "main", branch: "mads/session/session-isolated" });
    });
    expect(await screen.findByText("Can't land while the agent is working")).toBeTruthy();
    expect(workControl("land")).toBeTruthy();
    // The refusal shows in the confirmation too, which stays open.
    expect(within(dialog).getByRole("alert").getAttribute("data-reason")).toBe("busy");

    emitControl("merge.refused", { ...landPayload, reason: "busy" });
    expect(screen.getAllByText("Can't land while the agent is working")).toHaveLength(1);
  });

  it("brings a Land outcome into view though the user had scrolled up, and collapses repeats into one card", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0 });
    const refusal: LandResult = {
      outcome: "refused",
      reason: "dirty",
      base: "main",
      files: ["scratch.txt"],
      outside: ["scratch.txt"],
    };
    client.landOutcome = () => Promise.resolve(refusal);
    await mount(client);
    const stream = screen.getByTestId("conversation-stream");
    let top = 1500;
    Object.defineProperty(stream, "scrollHeight", { configurable: true, get: () => 2000 });
    Object.defineProperty(stream, "clientHeight", { configurable: true, get: () => 500 });
    Object.defineProperty(stream, "scrollTop", {
      configurable: true,
      get: () => top,
      set: (v: number) => (top = v),
    });
    fireEvent.scroll(stream); // opens at the tail
    // The user scrolls up to read: a new card alone wouldn't move them...
    top = 200;
    fireEvent.scroll(stream);
    emitControl("merge.refused", { ...landPayload, reason: "busy" });
    expect(await screen.findByText("Can't land while the agent is working")).toBeTruthy();
    expect(top).toBe(200);

    // ...but their own Land follows its outcome to the tail.
    fireEvent.click(workControl("land")!);
    const dialog = await confirmLand();
    expect(await screen.findByText("Changes outside this session are holding Land back")).toBeTruthy();
    expect(top).toBe(2000);

    // The same refusal again (answer, then its event): still one card, counted.
    emitControl("merge.refused", { ...landPayload, reason: "dirty", files: ["scratch.txt"], outside: ["scratch.txt"] });
    fireEvent.click(within(dialog).getByRole("button", { name: "Land into main" }));
    await waitFor(() => expect(client.landCalls).toHaveLength(2));
    emitControl("merge.refused", { ...landPayload, reason: "dirty", files: ["scratch.txt"], outside: ["scratch.txt"] });
    await waitFor(() => expect(screen.getByText("×2")).toBeTruthy());
    expect(screen.getAllByText("Changes outside this session are holding Land back")).toHaveLength(1);
  });

  it.each<[string, Record<string, unknown>, string]>([
    ["merge.completed", { merge_commit: "7be2d31aa", fast_forwarded: true }, "Landed into main"],
    ["merge.conflicted", { files: ["scripts/deploy.sh"], step: "base" }, "main moved on: 1 file conflicts"],
    ["merge.refused", { reason: "primary_dirty", files: ["scripts/deploy.sh"] }, "Your checkout has staged or uncommitted changes"],
    [
      "merge.auto_resolved",
      { files: ["scripts/deploy.sh"], merge_commit: "9f8e7d6c5b" },
      "main had moved on; mergiraf merged 1 file automatically",
    ],
  ])("draws a live %s as its card", async (type, extra, title) => {
    const client = makeClient();
    await mount(client);
    emitControl(type, { ...landPayload, ...extra });
    expect(await screen.findByText(title)).toBeTruthy();
  });

  it("explains changes outside the session in the ⎇ popover, whose Ask the agent drafts the tidy-up", async () => {
    const client = makeClient({
      ...fixtureIsolatedSession,
      uncommitted_count: 0,
      unlanded_count: 1,
      outside_count: 2,
    });
    const send = vi.spyOn(client, "sendMessage");
    await mount(client);

    // The ⎇ popover explains, rather than drafting straight away.
    fireEvent.click(screen.getByTestId("dock-location"));
    const composer = screen.getByPlaceholderText(/message the agent/i) as HTMLTextAreaElement;
    expect(composer.value).toBe("");
    const explainer = within(screen.getByTestId("work-popover")).getByTestId("outside-explainer");
    fireEvent.click(within(explainer).getByRole("button", { name: "Ask the agent" }));

    await waitFor(() => expect(composer.value).toBe(tidyOutsidePrompt()));
    expect(screen.queryByTestId("work-popover")).toBeNull();
    expect(send).not.toHaveBeenCalled();
  });

  it("the dock's Changes outside control opens the Commit dialog: Commit takes those files now (D6)", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0, unlanded_count: 1, outside_count: 2 });
    await mount(client);
    const control = workControl("outside")!;
    expect(control.getAttribute("title")).toMatch(/Commit can take them as changes by someone else\. Click to choose what to commit\.$/);
    fireEvent.click(control);
    expect(await screen.findByRole("alertdialog", { name: "Commit this session's changes" })).toBeTruthy();
    expect(client.commitPlanCalls).toHaveLength(1);
    expect(screen.queryByTestId("work-popover")).toBeNull();
  });

  it("the ⎇ path's Land opens the confirmation too, never landing on the click", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0 });
    await mount(client);
    fireEvent.click(screen.getByTestId("dock-location"));
    const step = within(screen.getByTestId("work-popover")).getByTestId("work-step-land");
    fireEvent.click(within(step).getByRole("button", { name: "Land" }));
    expect(await screen.findByRole("alertdialog", { name: "Land mads/session/session-isolated into main?" })).toBeTruthy();
    expect(client.landCalls).toEqual([]);
    expect(screen.queryByTestId("work-popover")).toBeNull();
  });

  it("a Land refused over uncommitted files keeps its card and offers Commit them… in the confirmation", async () => {
    const client = makeClient({ ...fixtureIsolatedSession, uncommitted_count: 0 });
    client.landOutcome = {
      outcome: "refused",
      reason: "dirty",
      base: "main",
      files: ["scripts/deploy.sh", "scratch.txt"],
      outside: ["scratch.txt"],
    };
    await mount(client);
    fireEvent.click(workControl("land")!);
    const dialog = await confirmLand();
    expect(await screen.findByText("Changes outside this session are holding Land back")).toBeTruthy();
    const refusal = await within(dialog).findByRole("alert");
    expect(refusal.getAttribute("data-reason")).toBe("dirty");
    fireEvent.click(within(refusal).getByRole("button", { name: "Commit them…" }));
    // The confirmation gives way to Commit, which lists those files.
    expect(await screen.findByRole("alertdialog", { name: "Commit this session's changes" })).toBeTruthy();
    expect(screen.queryByRole("alertdialog", { name: /^Land / })).toBeNull();
  });

  it("in terminal view, Ask the agent opens the compose sheet on the prompt and pastes only when asked", async () => {
    const client = makeClient({
      ...fixtureIsolatedSession,
      uncommitted_count: 0,
      unlanded_count: 1,
      outside_count: 2,
    });
    const send = vi.spyOn(client, "sendMessage");
    const terminalWrite = vi.spyOn(client, "terminalWrite");
    await client.switchTransport(SID, "terminal");
    render(<ConversationTab sessionId={SID} routerClient={client} />);
    await waitFor(() => expect(document.querySelector('[data-testid="terminal-view"]')).toBeTruthy());
    expect(screen.queryByTestId("dock-sheet")).toBeNull();

    fireEvent.click(screen.getByTestId("dock-location"));
    const explainer = within(screen.getByTestId("work-popover")).getByTestId("outside-explainer");
    fireEvent.click(within(explainer).getByRole("button", { name: "Ask the agent" }));

    // No composer in this view: the draft opens the dock's compose sheet.
    const sheet = await screen.findByTestId("dock-sheet");
    // The editor is lazy-loaded: only a test run after another that loaded it finds it at once.
    expect(await within(sheet).findByTestId("fake-monaco-editor")).toHaveProperty("value", tidyOutsidePrompt());
    expect(screen.queryByTestId("work-popover")).toBeNull();
    expect(screen.queryByPlaceholderText(/message the agent/i)).toBeNull();
    expect(terminalWrite).not.toHaveBeenCalled();
    expect(send).not.toHaveBeenCalled();

    fireEvent.click(within(sheet).getByRole("button", { name: "Paste into terminal" }));
    expect(terminalWrite).toHaveBeenCalledWith(SID, `\x1b[200~${tidyOutsidePrompt()}\x1b[201~`);
    expect(send).not.toHaveBeenCalled();
  });

  it("'Ask the agent to resolve' drafts an editable message in the composer and sends nothing", async () => {
    const client = makeClient();
    const send = vi.spyOn(client, "sendMessage");
    client.seedEvent(envelope("merge.conflicted", { ...landPayload, files: ["scripts/deploy.sh"], step: "base" }, 5));
    await mount(client);
    fireEvent.click(await screen.findByRole("button", { name: "Ask the agent to resolve" }));
    const composer = screen.getByPlaceholderText(/message the agent/i) as HTMLTextAreaElement;
    await waitFor(() =>
      expect(composer.value).toBe(
        "Merge main into this branch and resolve the conflicts in scripts/deploy.sh, keeping both sides' changes. Then commit the merge.",
      ),
    );
    expect(send).not.toHaveBeenCalled();
  });

  it("an auto-merged Land asks the agent to check, opens the changes, and lands again", async () => {
    const client = makeClient();
    const send = vi.spyOn(client, "sendMessage");
    const onOpenCommitFile = vi.fn();
    client.seedEvent(
      envelope("merge.auto_resolved", { ...landPayload, files: ["scripts/deploy.sh"], merge_commit: "9f8e7d6c5b" }, 5),
    );
    render(<ConversationTab sessionId={SID} routerClient={client} onOpenCommitFile={onOpenCommitFile} />);
    fireEvent.click(await screen.findByRole("button", { name: "Ask the agent to check" }));
    const composer = screen.getByPlaceholderText(/message the agent/i) as HTMLTextAreaElement;
    await waitFor(() => expect(composer.value).toContain("resolved scripts/deploy.sh automatically"));
    expect(send).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "See the changes" }));
    expect(onOpenCommitFile).toHaveBeenCalledWith("9f8e7d6c5b", "scripts/deploy.sh");

    // Land again asks too, like every Land.
    fireEvent.click(screen.getByRole("button", { name: "Land again" }));
    expect(client.landCalls).toEqual([]);
    await confirmLand();
    expect(await screen.findByText("Landed into main")).toBeTruthy();
  });
});

describe("ConversationTab — trust changes in the history", () => {
  beforeEach(() => {
    nextSeq = 100;
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("replays a logged trust change as an inline notice, so it survives a reload", async () => {
    const client = makeClient();
    client.seedEvent(envelope("session.trust_changed", { from: "limited", to: "full", restarted: true }, 1));
    client.seedEvent(
      envelope("session.trust_changed", { from: "full", to: "read_only", restarted: false, restart_error: "x" }, 2),
    );
    await mount(client);
    expect(await screen.findByText("Trust changed: Limited → Full access · agent restarted")).toBeTruthy();
    expect(screen.getByText("Trust changed: Full access → Read-only · applies when the agent next starts")).toBeTruthy();
  });

  it("draws the notice live when the dock's trust picker changes trust, with no toast repeating it", async () => {
    const client = makeClient();
    const setTrust = vi.spyOn(client, "setSessionTrust");
    await mount(client);
    fireEvent.click(screen.getByRole("button", { name: /^Trust: / }));
    fireEvent.click(await screen.findByRole("option", { name: "Full access" }));
    await waitFor(() => expect(setTrust).toHaveBeenCalledWith(SID, "full"));
    await screen.findByRole("button", { name: /^Trust: Full access/ });

    // The Router's event is the confirmation — it lands on the shared bus.
    emitControl("session.trust_changed", { from: "limited", to: "full", restarted: true });
    expect(await screen.findByText("Trust changed: Limited → Full access · agent restarted")).toBeTruthy();
    expect(screen.queryByText(/Trust set to/)).toBeNull();
  });
});
