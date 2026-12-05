import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setUpdateStatus } from "./updateStore";
import { useUpdateIndicator } from "./useUpdateIndicator";
import { fixtureUpdateStatus } from "../../../router/fixtures";

describe("useUpdateIndicator", () => {
  beforeEach(() => setUpdateStatus(null));
  afterEach(() => vi.unstubAllGlobals());

  it("reads the local status once on load and shows a staged update", async () => {
    const staged = { ...fixtureUpdateStatus, stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } };
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify(staged), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useUpdateIndicator());
    await waitFor(() => expect(result.current).toEqual({ tone: "pending", hint: "Update v0.5.0 is ready" }));
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0][0])).toMatch(/\/update\/status$/);
  });

  it("shows nothing when there is nothing to do, or the Router can't say", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("down")));
    const { result } = renderHook(() => useUpdateIndicator());
    await Promise.resolve();
    expect(result.current).toBeNull();
  });

  it("follows what Settings publishes, without another request", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify(fixtureUpdateStatus), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useUpdateIndicator());
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
    setUpdateStatus({ ...fixtureUpdateStatus, pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "" } });
    await waitFor(() => expect(result.current).toEqual({ tone: "pending", hint: "Update v0.5.0 restarts when idle" }));
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});
