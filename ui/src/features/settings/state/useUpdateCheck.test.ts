import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { UPDATE_POLL_MS, useUpdateCheck } from "./useUpdateCheck";
import { setUpdateStatus } from "./updateStore";
import { fixtureUpdateCheckResult, fixtureUpdateStatus, fixtureVersionInfo } from "../../../router/fixtures";
import type { UpdateStatus } from "../../../router/types";

const newer = { current_version: "v0.4.0", latest_version: "v0.5.0", update_available: true, notes: "n" };
const staged: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } };

/** A fetch stub: each "METHOD /path" gives a body, or a function of the call count. */
function stubFetch(routes: Record<string, unknown | ((n: number) => unknown)>) {
  const counts: Record<string, number> = {};
  const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const key = `${init?.method ?? "GET"} ${new URL(String(input)).pathname}`;
    counts[key] = (counts[key] ?? 0) + 1;
    if (!(key in routes)) throw new Error(`unexpected fetch: ${key}`);
    const r = routes[key];
    const body = typeof r === "function" ? (r as (n: number) => unknown)(counts[key]) : r;
    if (body instanceof Error) return Promise.reject(body);
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
  });
  vi.stubGlobal("fetch", fetchMock);
  return { fetchMock, count: (k: string) => counts[k] ?? 0 };
}

describe("useUpdateCheck", () => {
  beforeEach(() => setUpdateStatus(null));
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("checks once on open, then reads the status", async () => {
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": fixtureUpdateStatus,
    });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status).not.toBeNull());
    expect(result.current.currentVersion).toBe(fixtureVersionInfo.version);
    expect(result.current.result).toEqual(newer);
    expect(result.current.checking).toBe(false);
    expect(s.count("POST /update/check")).toBe(1);
  });

  it("the button checks again; nothing else does", async () => {
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": fixtureUpdateCheckResult,
      "GET /update/status": fixtureUpdateStatus,
    });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.checking).toBe(false));
    await waitFor(() => expect(result.current.status).not.toBeNull());
    act(() => result.current.check());
    await waitFor(() => expect(s.count("POST /update/check")).toBe(2));
    await waitFor(() => expect(result.current.checking).toBe(false));
  });

  it("checkOnOpen: false reads the status without reaching the manifest", async () => {
    const s = stubFetch({ "GET /version": fixtureVersionInfo, "GET /update/status": fixtureUpdateStatus });
    const { result } = renderHook(() => useUpdateCheck({ checkOnOpen: false }));
    await waitFor(() => expect(result.current.status).not.toBeNull());
    expect(s.count("POST /update/check")).toBe(0);
  });

  it("a check the Router can't answer is an error, not a throw", async () => {
    stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": new Error("offline"),
      "GET /update/status": fixtureUpdateStatus,
    });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.error).toBe("offline"));
    expect(result.current.checking).toBe(false);
  });

  it("download starts the stage and applies the returned status", async () => {
    const downloading: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "downloading", version: "v0.5.0", done: 1, total: 10 } };
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": fixtureUpdateStatus,
      "POST /update/stage": downloading,
    });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status).not.toBeNull());
    act(() => result.current.download());
    await waitFor(() => expect(result.current.status?.stage.phase).toBe("downloading"));
    expect(s.count("POST /update/stage")).toBe(1);
  });

  it("update (downloaded) applies when idle, never now; cancel withdraws", async () => {
    const requested: UpdateStatus = {
      ...staged,
      pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "" },
    };
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": staged,
      "POST /update/apply": requested,
      "DELETE /update/apply": staged,
    });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status).not.toBeNull());
    act(() => result.current.update());
    await waitFor(() => expect(result.current.status?.pending_request?.mode).toBe("when_idle"));
    const apply = s.fetchMock.mock.calls.find((c) => String(c[0]).endsWith("/update/apply"));
    expect(JSON.parse(String(apply?.[1]?.body))).toEqual({ mode: "when_idle" });
    act(() => result.current.cancel());
    await waitFor(() => expect(result.current.status?.pending_request).toBeNull());
  });

  it("update before the download: downloads first, then applies once it is staged", async () => {
    const idle: UpdateStatus = { ...fixtureUpdateStatus };
    const downloading: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "downloading", version: "v0.5.0", done: 1, total: 10 } };
    const requested: UpdateStatus = { ...staged, pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "" } };
    let phase: "idle" | "downloading" | "staged" = "idle";
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": () => (phase === "idle" ? idle : phase === "downloading" ? downloading : staged),
      "POST /update/stage": () => {
        phase = "downloading";
        return downloading;
      },
      "POST /update/apply": requested,
    });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status).not.toBeNull());
    act(() => result.current.update());
    await waitFor(() => expect(result.current.status?.stage.phase).toBe("downloading"));
    expect(s.count("POST /update/apply")).toBe(0);
    phase = "staged";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS + 50);
    });
    await waitFor(() => expect(s.count("POST /update/apply")).toBe(1));
  });

  it("update runs the shell's prepare-update first; a cancelled prompt requests nothing", async () => {
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": staged,
      "POST /update/apply": staged,
    });
    const prepareUpdate = vi.fn().mockResolvedValue({ ok: false, reason: "cancelled", message: "no" });
    window.mads = { app: { prepareUpdate } } as unknown as Window["mads"];
    try {
      const { result } = renderHook(() => useUpdateCheck());
      await waitFor(() => expect(result.current.status).not.toBeNull());
      act(() => result.current.update());
      await waitFor(() => expect(result.current.error).toMatch(/cancelled/));
      expect(prepareUpdate).toHaveBeenCalledTimes(1);
      expect(s.count("POST /update/apply")).toBe(0);
    } finally {
      delete window.mads;
    }
  });

  it("polls every 2s while a download runs, and stops when it is staged", async () => {
    const downloading: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "downloading", version: "v0.5.0", done: 1, total: 10 } };
    const s = stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": (n: number) => (n <= 2 ? downloading : staged),
    });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status?.stage.phase).toBe("downloading"));
    const before = s.count("GET /update/status");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS + 50);
    });
    expect(s.count("GET /update/status")).toBe(before + 1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS + 50);
    });
    await waitFor(() => expect(result.current.status?.stage.phase).toBe("staged"));
    const settled = s.count("GET /update/status");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS * 3);
    });
    expect(s.count("GET /update/status")).toBe(settled);
  });

  it("while a switch is pending a dropped Router reads as restarting, then recovers", async () => {
    const pending: UpdateStatus = {
      ...staged,
      pending_request: { name: "v0.5.0", mode: "now", requested_at: "" },
      supervisor: { present: true, switch: { phase: "switching", to: "v0.5.0", at: "" } },
    };
    const done: UpdateStatus = {
      ...fixtureUpdateStatus,
      current_version: "v0.5.0",
      supervisor: { present: true, switch: { phase: "done", to: "v0.5.0", at: "" } },
    };
    stubFetch({
      "GET /version": fixtureVersionInfo,
      "POST /update/check": newer,
      "GET /update/status": (n: number) => (n === 1 ? pending : n === 2 ? new Error("connection refused") : done),
    });
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { result } = renderHook(() => useUpdateCheck());
    await waitFor(() => expect(result.current.status?.supervisor.switch?.phase).toBe("switching"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS + 50);
    });
    expect(result.current.restarting).toBe(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPDATE_POLL_MS + 50);
    });
    await waitFor(() => expect(result.current.restarting).toBe(false));
    expect(result.current.status?.supervisor.switch?.phase).toBe("done");
  });
});
