// @vitest-environment jsdom
// Same jsdom rationale as ConversationTab.test.tsx: ChatRenderer renders
// markdown through DOMPurify, which doesn't sanitize under happy-dom.
//
// Sign in from a signed-out send (docs/AUTH-SIGNIN-DESIGN.md): a local
// session opens the login terminal; a remote one (mesh mode) says the login
// is on its host and closes, with the toast, once the host signs in.
// Either way, signing in restarts the agent and resends the latest send if
// it failed for auth, and nothing else.
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { ConversationTab } from "./ConversationTab";
import { FakeRouterClient } from "../router/fixtures";
import { SessionWakeError } from "../router/client";
import { FakeEventSource } from "../router/testFakeEventSource";
import { HostScopeProvider } from "../router/hostScope";
import type { SessionAuth, SessionHost, TranscriptMessage } from "../router/types";
import { page } from "./keyed/testFrames";

vi.mock("@monaco-editor/react", () => ({
  Editor: () => <textarea data-testid="fake-monaco-editor" />,
}));

// The login terminal has its own tests (SignInDialog.test.tsx); here it is
// its title and the exit-0 it reports.
vi.mock("./SignIn/SignInDialog", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./SignIn/SignInDialog")>()),
  SignInDialog: ({ provider, onSignedIn }: { provider: string; onSignedIn: () => void }) => (
    <div role="dialog">
      <h2>Sign in to {provider}</h2>
      <button onClick={onSignedIn}>Login exited 0</button>
    </div>
  ),
}));

// The hook has its own tests; here it is the auth the tab is handed, and the
// peer it was asked to hear it from.
let currentAuth: SessionAuth | undefined;
const authCalls: (string | undefined)[] = [];
vi.mock("./SignIn/useSessionAuth", () => ({
  useSessionAuth: (_client: unknown, _id: string, peer?: string) => {
    authCalls.push(peer);
    return { auth: currentAuth, refetch: () => {} };
  },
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

const signedOut: SessionAuth = {
  provider: "claude-code",
  account: "claude-code:/home/me/.claude",
  signed_out: true,
  login: { argv: ["/opt/bin/claude", "auth", "login"], env: ["CLAUDE_CONFIG_DIR=/home/me/.claude"] },
};
const thinkpad: SessionHost = { name: "thinkpad", self: false, reachable: true };

const authFailed: TranscriptMessage[] = [
  { role: "user", key: "u1", text: "hello there", timestamp: "2026-11-06T00:05:08Z" },
  {
    role: "agent",
    key: "a1",
    text: "Failed to authenticate: OAuth session expired",
    is_error: true,
    error_kind: "auth",
    timestamp: "2026-11-06T00:05:08Z",
  },
];

function mount(client: FakeRouterClient, host?: SessionHost, transcript = authFailed, sessionId = "session-active") {
  vi.spyOn(client, "getTranscriptPage").mockResolvedValue(page(transcript));
  const wrap = (node: ReactNode) => (host ? <HostScopeProvider host={host}>{node}</HostScopeProvider> : node);
  const view = render(wrap(<ConversationTab sessionId={sessionId} routerClient={client} />));
  return { rerender: () => view.rerender(wrap(<ConversationTab sessionId={sessionId} routerClient={client} />)) };
}

// The Router's answer to a send whose wake the harness refused signed out.
const refusedAtStart = () => new SessionWakeError("wake session: the agent's login is signed out", "sign_in_required", true);

async function sendFromComposer(text: string) {
  const textarea = (await screen.findByPlaceholderText(/message the agent/i)) as HTMLTextAreaElement;
  fireEvent.change(textarea, { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: "Send" }));
  return textarea;
}

describe("ConversationTab — Sign in", () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
    currentAuth = signedOut;
    authCalls.length = 0;
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("a local session opens the login terminal, as before", async () => {
    const client = new FakeRouterClient();
    mount(client);
    fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
    expect(screen.getByRole("heading", { name: "Sign in to Claude Code" })).toBeTruthy();
    expect(authCalls.every((p) => p === undefined)).toBe(true);
  });

  it("signing in restarts the agent, then resends the send that failed for auth", async () => {
    const client = new FakeRouterClient();
    const bounce = vi.spyOn(client, "bounce");
    const send = vi.spyOn(client, "sendMessage");
    mount(client);
    fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
    fireEvent.click(screen.getByRole("button", { name: "Login exited 0" }));
    await waitFor(() => expect(send).toHaveBeenCalledWith("session-active", expect.objectContaining({ text: "hello there" })));
    expect(bounce).toHaveBeenCalledWith("session-active");
    expect(bounce.mock.invocationCallOrder[0]).toBeLessThan(send.mock.invocationCallOrder[0]);
    expect(send).toHaveBeenCalledTimes(1);
    expect(await screen.findByText("Signed in to Claude Code")).toBeTruthy();
  });

  it("a restart that fails resends nothing and says so", async () => {
    const client = new FakeRouterClient();
    vi.spyOn(client, "bounce").mockRejectedValue(new Error("child busy"));
    const send = vi.spyOn(client, "sendMessage");
    mount(client);
    fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
    fireEvent.click(screen.getByRole("button", { name: "Login exited 0" }));
    expect(
      await screen.findByText(
        "Signed in to Claude Code, but restarting the agent failed (child busy). Retry may fail for another 30 seconds.",
      ),
    ).toBeTruthy();
    expect(send).not.toHaveBeenCalled();
  });

  // A sleeping session whose harness refuses to start signed out (agy's
  // session/new): no turn runs, so the send itself is the failed message.
  it("a send refused at the agent's start is a failed message with Sign in, and signing in resends it", async () => {
    const client = new FakeRouterClient();
    const bounce = vi.spyOn(client, "bounce");
    const send = vi.spyOn(client, "sendMessage").mockRejectedValueOnce(refusedAtStart());
    mount(client, undefined, [], "session-inactive");
    const textarea = await sendFromComposer("are you there?");

    const label = await screen.findByText("Signed out of Claude Code");
    expect(label.getAttribute("title")).toBe("wake session: the agent's login is signed out");
    expect(screen.getByText("are you there?")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.queryByText("Couldn't send your message")).toBeNull();
    expect(textarea.value).toBe("");

    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    fireEvent.click(screen.getByRole("button", { name: "Login exited 0" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    expect(send).toHaveBeenLastCalledWith("session-inactive", expect.objectContaining({ text: "are you there?" }));
    // Asleep: no process to restart; the resend wakes a fresh one.
    expect(bounce).not.toHaveBeenCalled();
  });

  // A new session whose first start was refused signed out: the create kept
  // it asleep (POST /sessions answered 201), so the launchpad opened it,
  // provisioning, with the goal to auto-send — and that send's wake is
  // refused the same way.
  it("a new session's opening send refused at start is a failed message with Sign in", async () => {
    const client = new FakeRouterClient();
    vi.spyOn(client, "getTranscriptPage").mockResolvedValue(page([]));
    // The refused start's history: setup began, then the exit put the
    // record to sleep.
    vi.spyOn(client, "getEvents").mockResolvedValue([
      {
        seq: 1,
        timestamp: "2026-12-23T00:00:00Z",
        type: "session.provisioning",
        session_id: "session-inactive",
        actor: "session",
        payload: { step: "worktree" },
      },
      {
        seq: 2,
        timestamp: "2026-12-23T00:00:01Z",
        type: "session.activity_changed",
        session_id: "session-inactive",
        actor: "router",
        payload: { from: "active", to: "inactive" },
      },
    ]);
    const send = vi.spyOn(client, "sendMessage").mockRejectedValueOnce(refusedAtStart());
    const onProvisioningDone = vi.fn();
    render(
      <ConversationTab
        sessionId="session-inactive"
        routerClient={client}
        provisioning
        onProvisioningDone={onProvisioningDone}
        pendingFirstMessage="fix the deploy script"
      />,
    );

    await waitFor(() =>
      expect(send).toHaveBeenCalledWith("session-inactive", expect.objectContaining({ text: "fix the deploy script" })),
    );
    expect(await screen.findByText("Signed out of Claude Code")).toBeTruthy();
    expect(screen.getByText("fix the deploy script")).toBeTruthy();
    expect(screen.queryByText("Couldn't send your message")).toBeNull();
    // The start is over, so the provisioning strip goes.
    await waitFor(() => expect(onProvisioningDone).toHaveBeenCalled());

    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    fireEvent.click(screen.getByRole("button", { name: "Login exited 0" }));
    await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
    expect(send).toHaveBeenLastCalledWith("session-inactive", expect.objectContaining({ text: "fix the deploy script" }));
  });

  it("a Retry refused at start again folds into a new failed message", async () => {
    const client = new FakeRouterClient();
    vi.spyOn(client, "sendMessage").mockRejectedValue(refusedAtStart());
    mount(client, undefined, [], "session-inactive");
    await sendFromComposer("are you there?");
    fireEvent.click(await screen.findByRole("button", { name: "Retry" }));
    expect(await screen.findByText("1 failed attempt")).toBeTruthy();
    expect(screen.getAllByText("are you there?")).toHaveLength(1);
    expect(screen.getByText("Signed out of Claude Code")).toBeTruthy();
  });

  it("any other failed wake keeps the composer text and the toast, as before", async () => {
    const client = new FakeRouterClient();
    vi.spyOn(client, "sendMessage").mockRejectedValue(new SessionWakeError("wake session: boom", "spawn_failed", true));
    mount(client, undefined, [], "session-inactive");
    const textarea = await sendFromComposer("hello");
    expect(await screen.findByText("Couldn't send your message")).toBeTruthy();
    expect(screen.queryByText("Signed out of Claude Code")).toBeNull();
    expect(textarea.value).toBe("hello");
  });

  it("a remote session says the login is on its host, and closes with the toast once the host signs in", async () => {
    const client = new FakeRouterClient();
    const markSignedIn = vi.spyOn(client, "markSignedIn");
    const bounce = vi.spyOn(client, "bounce");
    const send = vi.spyOn(client, "sendMessage");
    const { rerender } = mount(client, thinkpad);
    expect(authCalls).toContain("thinkpad");
    fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("heading", { name: "Sign in to Claude Code on thinkpad" })).toBeTruthy();
    expect(
      within(dialog).getByText(
        "This session runs on thinkpad. Its Claude Code login is on that device, so sign in there. Once you have, your message is sent again.",
      ),
    ).toBeTruthy();

    currentAuth = { ...signedOut, signed_out: false };
    rerender();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("Signed in to Claude Code")).toBeTruthy();
    expect(markSignedIn).not.toHaveBeenCalled();
    await waitFor(() => expect(send).toHaveBeenCalledWith("session-active", expect.objectContaining({ text: "hello there" })));
    expect(bounce).toHaveBeenCalledWith("session-active");
  });
});
