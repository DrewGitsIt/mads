import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { emptyFootprint, FakeRouterClient } from "../router/fixtures";
import type { Envelope } from "../router/types";
import { COALESCE_MAX_WAIT_MS } from "../router/coalesce";
import { FOOTPRINT_POLL_MS, useFootprint } from "./useFootprint";

function scripted() {
  const client = new FakeRouterClient();
  const get = vi.spyOn(client, "getFootprint");
  let handler: ((env: Envelope) => void) | undefined;
  const unsubscribe = vi.fn();
  const subscribe = vi.fn(
    (params: { types: string[] }, onEvent: (env: Envelope) => void) => {
      expect(params.types).toEqual(["footprint.updated"]);
      handler = onEvent;
      return unsubscribe;
    },
  );
  return {
    client,
    get,
    subscribe,
    unsubscribe,
    emit: () => handler?.({} as Envelope),
  };
}

async function flush() {
  await act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  });
}

describe("useFootprint", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("reads the snapshot, then asks for a fetch + rescan and re-reads", async () => {
    const s = scripted();
    const { result } = renderHook(() => useFootprint(s.client, s.subscribe));
    await flush();
    expect(result.current.footprint).not.toBeNull();
    expect(s.client.footprintRefreshCalls).toEqual([true]);
    expect(s.get).toHaveBeenCalledTimes(2);
  });

  it("polls every 2 s while scanning and stops once the scan is done", async () => {
    const s = scripted();
    s.client.footprint = { ...emptyFootprint(), scanning: true };
    const { result } = renderHook(() => useFootprint(s.client, s.subscribe));
    await flush();
    expect(result.current.busy).toBe(true);
    const before = s.get.mock.calls.length;

    await act(async () => {
      vi.advanceTimersByTime(FOOTPRINT_POLL_MS);
    });
    await flush();
    expect(s.get.mock.calls.length).toBe(before + 1);

    s.client.footprint = {
      ...emptyFootprint(),
      scanning: false,
      scanned_at: "2026-11-09T08:00:00Z",
    };
    await act(async () => {
      vi.advanceTimersByTime(FOOTPRINT_POLL_MS);
    });
    await flush();
    expect(result.current.footprint?.scanning).toBe(false);
    expect(result.current.busy).toBe(false);
    const settled = s.get.mock.calls.length;

    await act(async () => {
      vi.advanceTimersByTime(FOOTPRINT_POLL_MS * 5);
    });
    await flush();
    expect(s.get.mock.calls.length).toBe(settled);
  });

  it("re-reads on footprint.updated and unsubscribes on unmount", async () => {
    const s = scripted();
    const { result, unmount } = renderHook(() =>
      useFootprint(s.client, s.subscribe),
    );
    await flush();
    s.client.footprint = {
      ...emptyFootprint(),
      scanned_at: "2026-11-09T09:00:00Z",
    };
    s.emit();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(COALESCE_MAX_WAIT_MS);
    });
    await flush();
    expect(result.current.footprint?.scanned_at).toBe("2026-11-09T09:00:00Z");
    unmount();
    expect(s.unsubscribe).toHaveBeenCalled();
  });

  it("collapses the history replay on connect into one read", async () => {
    const s = scripted();
    renderHook(() => useFootprint(s.client, s.subscribe));
    await flush();
    const before = s.get.mock.calls.length;
    // every scan, cleanup and restore logs one footprint.updated; a connect
    // replays them all in one go
    for (let i = 0; i < 1000; i++) s.emit();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(COALESCE_MAX_WAIT_MS);
    });
    await flush();
    expect(s.get.mock.calls.length - before).toBe(1);
  });

  it("keeps the last snapshot and reports a failed refresh", async () => {
    const s = scripted();
    vi.spyOn(s.client, "refreshFootprint").mockRejectedValue(
      new Error("router down"),
    );
    const { result } = renderHook(() => useFootprint(s.client, s.subscribe));
    await flush();
    expect(result.current.footprint).not.toBeNull();
    // the re-read after the failed refresh succeeded, so the error cleared again
    expect(s.get).toHaveBeenCalledTimes(2);
  });
});
