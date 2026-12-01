import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { FakeRouterClient } from "../../router/fixtures";
import type { Envelope, SessionAuth } from "../../router/types";
import { useSessionAuth } from "./useSessionAuth";

// Capture the bus subscriber so a test can deliver envelopes without an EventSource.
const subs: { peer?: string; types: string[]; onEvent: (e: Envelope) => void }[] = [];
// A peer lane's barrier, held until a test lets it go.
let releaseLane: () => void = () => {};
let laneReady: Promise<void> = Promise.resolve();
const lanesAwaited: string[] = [];
vi.mock("../../router/events", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  subscribeToEvents: (params: { peer?: string; types: string[] }, onEvent: (e: Envelope) => void) => {
    const sub = { ...params, onEvent };
    subs.push(sub);
    return () => subs.splice(subs.indexOf(sub), 1);
  },
  peerEventsReady: (peer: string) => {
    lanesAwaited.push(peer);
    return laneReady;
  },
}));

beforeEach(() => {
  subs.length = 0;
  lanesAwaited.length = 0;
  laneReady = new Promise<void>((r) => (releaseLane = r));
});

const signedOut: SessionAuth = { provider: "claude-code", account: "claude-code:/c", signed_out: true };
const changed = (): Envelope => ({
  seq: 1,
  timestamp: "",
  type: "account.auth_changed",
  actor: "data",
  payload: { account: "claude-code:/c", provider: "claude-code", signed_out: false },
});

describe("useSessionAuth", () => {
  it("fetches the session's auth and refetches when any login's state flips", async () => {
    const client = new FakeRouterClient();
    client.sessionAuth.set("ses_a", signedOut);
    const { result } = renderHook(() => useSessionAuth(client, "ses_a"));
    await waitFor(() => expect(result.current.auth?.signed_out).toBe(true));
    expect(subs.map((s) => [s.peer, s.types])).toEqual([[undefined, ["account.auth_changed"]]]);
    expect(lanesAwaited).toEqual([]);

    client.sessionAuth.set("ses_a", { ...signedOut, signed_out: false });
    act(() => subs.forEach((s) => s.onEvent(changed())));
    await waitFor(() => expect(result.current.auth?.signed_out).toBe(false));
  });

  it("for a remote session, hears the host's lane and reads only after its barrier", async () => {
    const client = new FakeRouterClient();
    client.sessionAuth.set("ses_r", signedOut);
    const spy = vi.spyOn(client, "getSessionAuth");
    const { result } = renderHook(() => useSessionAuth(client, "ses_r", "thinkpad"));
    expect(subs.map((s) => [s.peer, s.types])).toEqual([["thinkpad", ["account.auth_changed"]]]);
    expect(lanesAwaited).toEqual(["thinkpad"]);
    await act(async () => {});
    expect(spy).not.toHaveBeenCalled();

    await act(async () => releaseLane());
    await waitFor(() => expect(result.current.auth?.signed_out).toBe(true));
    expect(spy).toHaveBeenCalledWith("ses_r");

    client.sessionAuth.set("ses_r", { ...signedOut, signed_out: false });
    act(() => subs.forEach((s) => s.onEvent(changed())));
    await waitFor(() => expect(result.current.auth?.signed_out).toBe(false));
  });

  it("stays undefined when the Router has no auth for the session", async () => {
    const client = new FakeRouterClient();
    const spy = vi.spyOn(client, "getSessionAuth");
    const { result } = renderHook(() => useSessionAuth(client, "ses_a"));
    await waitFor(() => expect(spy).toHaveBeenCalled());
    await act(async () => {});
    expect(result.current.auth).toBeUndefined();
  });
});
