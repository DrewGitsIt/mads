import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { SignInRefusedError } from "../../router/client";
import { FakeRouterClient } from "../../router/fixtures";
import type { SessionAuth, SignIn } from "../../router/types";
import { ASK_CODE_AFTER_MS, SignInDialog } from "./SignInDialog";

// The headless sign-in (docs/SIGNIN-ANYWHERE-DESIGN.md "The dialog"): one
// dialog for a session here and one on another device.

const auth: SessionAuth = { provider: "claude-code", account: "claude-code:/home/me/.claude", signed_out: true, sign_in: true };

const loopbackURL = "https://claude.example/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A54123%2Fcallback&state=s1";
const manualURL = "https://claude.example/oauth/authorize?redirect_uri=https%3A%2F%2Fplatform.claude.example%2Fcode&state=s1";

function signIn(over: Partial<SignIn> = {}): SignIn {
  return {
    id: "si1",
    session_id: "ses_1",
    provider: "claude-code",
    account: auth.account,
    state: "starting",
    version: 1,
    prompts: [],
    expires_at: "2026-12-01T12:02:00Z",
    paste: true,
    ...over,
  };
}

const claudePrompts = [
  { kind: "open_url" as const, url: loopbackURL, loopback: { port: 54123, path: "/callback" } },
  { kind: "open_url" as const, url: manualURL },
  { kind: "ask_code" as const, url: manualURL },
];

let opened: string[];
let writeText: ReturnType<typeof vi.fn>;

beforeEach(() => {
  opened = [];
  vi.spyOn(window, "open").mockImplementation((url) => {
    opened.push(String(url));
    return null;
  });
  writeText = vi.fn(async () => {});
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function setup(opts: { host?: string; start?: SignIn; signedIn?: boolean } = {}) {
  const client = new FakeRouterClient();
  client.signInStart = opts.start ?? signIn();
  const onSignedIn = vi.fn();
  const onClose = vi.fn();
  const props = {
    auth,
    sessionId: "ses_1",
    provider: "Claude Code",
    host: opts.host,
    routerClient: client,
    shellHost: undefined,
    onSignedIn,
    onClose,
  };
  const view = render(<SignInDialog {...props} signedIn={opts.signedIn} />);
  const step = (next: Partial<SignIn>) => act(() => client.updateSignIn(signIn(next)));
  return { client, onSignedIn, onClose, view, step, rerender: (signedIn: boolean) => view.rerender(<SignInDialog {...props} signedIn={signedIn} />) };
}

describe("SignInDialog, headless", () => {
  it("here: opens the loopback URL, and closes as signed in when the CLI exits 0", async () => {
    const { client, onSignedIn, step } = setup();
    expect(screen.getByRole("heading", { name: "Sign in to Claude Code" })).toBeTruthy();
    expect(screen.getByText("Starting…")).toBeTruthy();
    await waitFor(() => expect(client.signInStarts).toEqual(["ses_1"]));
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    expect(await screen.findByText("Finish signing in to Claude Code in your browser.")).toBeTruthy();
    expect(opened).toEqual([loopbackURL]);
    // This device's own: no forward.
    expect(client.signInForwards).toEqual([]);

    fireEvent.click(screen.getByRole("button", { name: "Open again" }));
    expect(opened).toEqual([loopbackURL, loopbackURL]);
    fireEvent.click(screen.getByRole("button", { name: "Copy link" }));
    expect(writeText).toHaveBeenCalledWith(loopbackURL);

    step({ state: "finishing", version: 3, prompts: claudePrompts });
    expect(await screen.findByText("Finishing…")).toBeTruthy();
    step({ state: "signed_in", version: 4, prompts: claudePrompts });
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce());
    expect(client.signInCancels).toEqual([]);
  });

  it("on another device: sets up the forward first, then opens the browser", async () => {
    const { client, step } = setup({ host: "thinkpad" });
    expect(screen.getByRole("heading", { name: "Sign in to Claude Code on thinkpad" })).toBeTruthy();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    const forward = vi.spyOn(client, "openSignInForward").mockImplementation(async (req) => {
      client.signInForwards.push(req);
      await held;
    });
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    await waitFor(() => expect(forward).toHaveBeenCalledOnce());
    expect(client.signInForwards).toEqual([{ session_id: "ses_1", sign_in_id: "si1", port: 54123, path: "/callback" }]);
    expect(screen.getByText("Getting ready…")).toBeTruthy();
    expect(opened).toEqual([]);
    await act(async () => release());
    await waitFor(() => expect(opened).toEqual([loopbackURL]));
    expect(screen.getByText("Finish signing in to Claude Code in your browser.")).toBeTruthy();
  });

  it("on another device whose port is in use here: pastes the code instead", async () => {
    const { client, step } = setup({ host: "thinkpad" });
    client.signInForwardError = new SignInRefusedError(409, "port_in_use", "in use");
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    const field = await screen.findByRole("textbox", { name: "Code" });
    // The manual URL, never the loopback one, which nothing here answers.
    expect(opened).toEqual([manualURL]);
    expect(screen.getByText(/couldn't take the browser's answer for thinkpad/)).toBeTruthy();

    client.pasteSignInError = new SignInRefusedError(400, "bad_code", "that doesn't look like the code the page shows");
    fireEvent.change(field, { target: { value: "abc" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText("that doesn't look like the code the page shows")).toBeTruthy();
    client.pasteSignInError = undefined;
    fireEvent.change(field, { target: { value: " abc#s1 " } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(client.signInPastes).toEqual([{ id: "si1", code: "abc#s1" }]));
    fireEvent.click(screen.getByRole("button", { name: "Open the page again" }));
    expect(opened).toEqual([manualURL, manualURL]);
  });

  it("Paste a code instead", async () => {
    const { client, step } = setup();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    fireEvent.click(await screen.findByRole("button", { name: "Paste a code instead" }));
    expect(screen.getByRole("textbox", { name: "Code" })).toBeTruthy();
    expect(opened).toEqual([loopbackURL, manualURL]);
  });

  it("falls back to the code after 5 s with no loopback URL", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { client, step } = setup();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "waiting", version: 2, prompts: claudePrompts.slice(1) });
    // Before 5 s the plain URL is offered; nothing is asked yet.
    expect(await screen.findByText("Finish signing in to Claude Code in your browser.")).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: "Code" })).toBeNull();
    await act(async () => vi.advanceTimersByTime(ASK_CODE_AFTER_MS));
    expect(await screen.findByRole("textbox", { name: "Code" })).toBeTruthy();
    expect(opened).toEqual([manualURL]);
    // A loopback URL turning up now changes nothing: the field stays, no
    // second tab.
    step({ state: "waiting", version: 3, prompts: claudePrompts });
    await act(async () => vi.advanceTimersByTime(100));
    expect(screen.getByRole("textbox", { name: "Code" })).toBeTruthy();
    expect(opened).toEqual([manualURL]);
  });

  it("closed while the forward is set up: the browser never opens", async () => {
    const { client, step, view } = setup({ host: "thinkpad" });
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    vi.spyOn(client, "openSignInForward").mockImplementation(async () => held);
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    expect(await screen.findByText("Getting ready…")).toBeTruthy();
    view.unmount();
    expect(client.signInCancels).toEqual(["si1"]);
    await act(async () => release());
    expect(opened).toEqual([]);
  });

  it("a device code: Copy code copies it and opens the page once", async () => {
    const { client, step } = setup({ start: signIn({ provider: "codex", paste: false }) });
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "waiting", version: 2, paste: false, prompts: [{ kind: "show_code", url: "https://auth.openai.com/codex/device", code: "K7QF-3ZP9M" }] });
    expect(await screen.findByText("Enter this code at auth.openai.com:")).toBeTruthy();
    expect(screen.getByText("K7QF-3ZP9M")).toBeTruthy();
    // Nothing opens until the code is in hand.
    expect(opened).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Copy code" }));
    await waitFor(() => expect(opened).toEqual(["https://auth.openai.com/codex/device"]));
    expect(writeText).toHaveBeenCalledWith("K7QF-3ZP9M");
    fireEvent.click(await screen.findByRole("button", { name: "Copied" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
    expect(opened).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Open page" }));
    expect(opened).toHaveLength(2);
  });

  it("failed and timed out say why, and Try again starts afresh", async () => {
    const { client, step, onSignedIn } = setup();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "failed", version: 2, reason: "OAuth error: Request failed with status code 400" });
    expect(await screen.findByText("OAuth error: Request failed with status code 400")).toBeTruthy();
    expect(onSignedIn).not.toHaveBeenCalled();

    client.signInStart = signIn({ id: "si2" });
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(client.signInStarts).toHaveLength(2));
    expect(await screen.findByText("Starting…")).toBeTruthy();
    act(() => client.updateSignIn(signIn({ id: "si2", state: "timed_out", version: 2, reason: "The sign-in didn't finish within 2 minutes" })));
    expect(await screen.findByText("The sign-in didn't finish within 2 minutes")).toBeTruthy();
    // An ended sign-in isn't cancelled.
    expect(client.signInCancels).toEqual([]);
  });

  it("names who holds the login", async () => {
    const client = new FakeRouterClient();
    client.signInStartError = new SignInRefusedError(409, "sign_in_in_progress", "A sign-in is in progress from phone", "phone", false);
    render(<SignInDialog auth={auth} sessionId="ses_1" provider="Claude Code" host="thinkpad" routerClient={client} shellHost={undefined} onSignedIn={vi.fn()} onClose={vi.fn()} />);
    expect(await screen.findByText("A sign-in is in progress from phone.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("a login the host reads as signed in already: says so, calmly, with Close", async () => {
    const client = new FakeRouterClient();
    client.signInStartError = new SignInRefusedError(409, "not_signed_out", "this session's login is already signed in");
    const onClose = vi.fn();
    render(<SignInDialog auth={auth} sessionId="ses_1" provider="Claude Code" host="thinkpad" routerClient={client} shellHost={undefined} onSignedIn={vi.fn()} onClose={onClose} />);
    expect(await screen.findByText("Claude Code on thinkpad is already signed in.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect(client.signInCancels).toEqual([]);
  });

  it("closing cancels the sign-in", async () => {
    const { client, step, onClose, view } = setup();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    step({ state: "waiting", version: 2, prompts: claudePrompts });
    await screen.findByText("Finish signing in to Claude Code in your browser.");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledOnce();
    view.unmount();
    expect(client.signInCancels).toEqual(["si1"]);
  });

  it("closes as signed in when the login flips on its own", async () => {
    const { client, onSignedIn, rerender } = setup();
    await waitFor(() => expect(client.signInStarts).toHaveLength(1));
    rerender(true);
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce());
  });
});
