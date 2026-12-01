// @vitest-environment jsdom
// Same jsdom rationale as ConversationTab.test.tsx: ChatRenderer renders
// markdown through DOMPurify, which doesn't sanitize under happy-dom.
//
// Sign in from a signed-out send (docs/AUTH-SIGNIN-DESIGN.md): a local
// session opens the login terminal; a remote one (mesh mode) says the login
// is on its host and closes, with the toast, once the host signs in.
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { ConversationTab } from "./ConversationTab";
import { FakeRouterClient } from "../router/fixtures";
import { FakeEventSource } from "../router/testFakeEventSource";
import { HostScopeProvider } from "../router/hostScope";
import type { SessionAuth, SessionHost } from "../router/types";
import { page } from "./keyed/testFrames";

vi.mock("@monaco-editor/react", () => ({
  Editor: () => <textarea data-testid="fake-monaco-editor" />,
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

function mount(client: FakeRouterClient, host?: SessionHost) {
  vi.spyOn(client, "getTranscriptPage").mockResolvedValue(
    page([
      { role: "user", key: "u1", text: "hello there", timestamp: "2026-11-06T00:05:08Z" },
      {
        role: "agent",
        key: "a1",
        text: "Failed to authenticate: OAuth session expired",
        is_error: true,
        error_kind: "auth",
        timestamp: "2026-11-06T00:05:08Z",
      },
    ]),
  );
  const wrap = (node: ReactNode) => (host ? <HostScopeProvider host={host}>{node}</HostScopeProvider> : node);
  const view = render(wrap(<ConversationTab sessionId="session-active" routerClient={client} />));
  return { rerender: () => view.rerender(wrap(<ConversationTab sessionId="session-active" routerClient={client} />)) };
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

  it("a remote session says the login is on its host, and closes with the toast once the host signs in", async () => {
    const client = new FakeRouterClient();
    const markSignedIn = vi.spyOn(client, "markSignedIn");
    const { rerender } = mount(client, thinkpad);
    expect(authCalls).toContain("thinkpad");
    fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("heading", { name: "Sign in to Claude Code on thinkpad" })).toBeTruthy();
    expect(
      within(dialog).getByText(
        "This session runs on thinkpad. Its Claude Code login is on that device, so sign in there, then press Retry here.",
      ),
    ).toBeTruthy();

    currentAuth = { ...signedOut, signed_out: false };
    rerender();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("Signed in to Claude Code")).toBeTruthy();
    expect(markSignedIn).not.toHaveBeenCalled();
  });
});
