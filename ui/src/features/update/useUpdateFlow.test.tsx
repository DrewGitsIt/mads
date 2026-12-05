import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { router } from "../../router/client";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { BusHealth } from "../../router/events";
import { consumeNotesFocus, setUpdateStatus } from "../settings/state/updateStore";
import { WHATS_NEW_KEY } from "./updateToast";
import { RELOAD_DELAY_MS, RELOAD_STUCK_MS, TYPING_QUIET_MS } from "./reloadPolicy";
import { PRELOAD_RELOAD_KEY, resetBootVersionForTests, UPDATED_FLAG_KEY, useUpdateBanner } from "./useUpdateBanner";

let healthListener: ((h: BusHealth) => void) | null = null;
vi.mock("../../router/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../router/events")>()),
  subscribeToBusHealth: (l: (h: BusHealth) => void) => {
    healthListener = l;
    return () => {
      healthListener = null;
    };
  },
}));

let routerVersion = "v1";
const flush = async () => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
};
const setHealth = (state: BusHealth["state"]) => act(() => healthListener?.({ state }));

describe("useUpdateBanner", () => {
  const reload = vi.fn();
  beforeEach(() => {
    vi.useFakeTimers();
    resetBootVersionForTests();
    setUpdateStatus(null);
    window.sessionStorage.clear();
    reload.mockReset();
    routerVersion = "v1";
    vi.spyOn(router, "getVersion").mockImplementation(async () => ({ version: routerVersion, dirty: false, stamped: true }));
    vi.spyOn(router, "getUpdateStatus").mockResolvedValue(structuredClone(fixtureUpdateStatus));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    document.body.innerHTML = "";
  });

  async function boot() {
    const h = renderHook(() => useUpdateBanner({ reload }));
    await flush();
    return h;
  }
  async function dropAndReturn() {
    await setHealth("failing");
    await setHealth("live");
    await flush();
  }

  it("does nothing when the stream comes back to the same version", async () => {
    const { result } = await boot();
    await setHealth("live");
    await dropAndReturn();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS * 3)));
    expect(result.current.state.kind).toBe("none");
    expect(reload).not.toHaveBeenCalled();
  });

  it("a changed version after a reconnect shows the banner, then reloads after the delay", async () => {
    const { result } = await boot();
    await setHealth("live");
    routerVersion = "v2";
    await dropAndReturn();
    expect(result.current.state).toEqual({ kind: "switched", version: "v2" });
    expect(reload).not.toHaveBeenCalled();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS)));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(window.sessionStorage.getItem(UPDATED_FLAG_KEY)).toBe("v2");
  });

  it("a window that is still here after asking for the reload says to press the reload key", async () => {
    const { result } = await boot();
    await setHealth("live");
    routerVersion = "v2";
    await dropAndReturn();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS)));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(result.current.state).toEqual({ kind: "switched", version: "v2" });
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_STUCK_MS - 1)));
    expect(result.current.state).toEqual({ kind: "switched", version: "v2" });
    await act(async () => void (await vi.advanceTimersByTimeAsync(1)));
    expect(result.current.state).toEqual({ kind: "switched", version: "v2", reloadKey: expect.stringMatching(/^(Ctrl\+R|\u2318R)$/) });
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("a reload that works never shows the fallback (the page, and its timer, are gone)", async () => {
    const { result, unmount } = await boot();
    await setHealth("live");
    routerVersion = "v2";
    await dropAndReturn();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS)));
    unmount();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_STUCK_MS * 2)));
    expect(result.current.state.kind).toBe("switched");
    expect((result.current.state as { reloadKey?: string }).reloadKey).toBeUndefined();
  });

  it("the switched banner names the device that asked, as the pending one did", async () => {
    const { result } = await boot();
    await setHealth("live");
    const by = { device: "FP-MAC", name: "mac" };
    act(() =>
      setUpdateStatus({
        ...structuredClone(fixtureUpdateStatus),
        supervisor: { present: true, switch: { phase: "waiting_idle", to: "v2", at: "", by, busy: { turns: 1, pipeline_tasks: 0 } } },
        pending_request: { name: "v2", mode: "when_idle", requested_at: "", by },
      }),
    );
    await flush();
    expect(result.current.state).toMatchObject({ kind: "pending", by: "mac" });
    routerVersion = "v2";
    await dropAndReturn();
    expect(result.current.state).toEqual({ kind: "switched", version: "v2", by: "mac" });
  });

  it("defers the reload while the user is typing in a field", async () => {
    const { result } = await boot();
    await setHealth("live");
    const input = document.createElement("input");
    document.body.append(input);
    input.focus();
    routerVersion = "v2";
    await dropAndReturn();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS - 500)));
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    await act(async () => void (await vi.advanceTimersByTimeAsync(1000)));
    expect(reload).not.toHaveBeenCalled();
    expect(result.current.state.kind).toBe("switched");
    await act(async () => void (await vi.advanceTimersByTimeAsync(TYPING_QUIET_MS)));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("a failed lazy chunk triggers a reload even at the same version, once", async () => {
    await boot();
    const ev = new Event("vite:preloadError", { cancelable: true });
    window.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    await flush();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS)));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(window.sessionStorage.getItem(PRELOAD_RELOAD_KEY)).not.toBeNull();
  });

  it("a chunk still missing right after a reload does not loop", async () => {
    window.sessionStorage.setItem(PRELOAD_RELOAD_KEY, String(Date.now()));
    await boot();
    window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    await flush();
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS * 2)));
    expect(reload).not.toHaveBeenCalled();
  });

  it("shows the confirmation after a reload, then clears it", async () => {
    window.sessionStorage.setItem(UPDATED_FLAG_KEY, "v2");
    routerVersion = "v2";
    const { result } = await boot();
    expect(result.current.state).toEqual({ kind: "confirmed", version: "v2" });
    expect(window.sessionStorage.getItem(UPDATED_FLAG_KEY)).toBeNull();
    await act(async () => void (await vi.advanceTimersByTimeAsync(7000)));
    expect(result.current.state.kind).toBe("none");
  });

  describe("What's new after an update", () => {
    const known = { version: "v2", checked_at: "", manifest_url: "u", notes: "- a\n- b" };

    it("is offered once per version, from the saved check's notes", async () => {
      window.localStorage.clear();
      window.sessionStorage.setItem(UPDATED_FLAG_KEY, "v2");
      routerVersion = "v2";
      const { result } = await boot();
      expect(result.current.state).toEqual({ kind: "confirmed", version: "v2" }); // no notes known yet
      act(() => setUpdateStatus({ ...structuredClone(fixtureUpdateStatus), current_version: "v2", newest_known: known }));
      expect(result.current.state).toEqual({ kind: "confirmed", version: "v2", whatsNew: true });
      expect(window.localStorage.getItem(WHATS_NEW_KEY)).toBe("v2");
      // The action stays through the longer window, then the banner clears.
      await act(async () => void (await vi.advanceTimersByTimeAsync(10_000)));
      expect(result.current.state.kind).toBe("confirmed");
      await act(async () => void (await vi.advanceTimersByTimeAsync(11_000)));
      expect(result.current.state.kind).toBe("none");
    });

    it("is not offered again for a version already offered", async () => {
      window.localStorage.setItem(WHATS_NEW_KEY, "v2");
      window.sessionStorage.setItem(UPDATED_FLAG_KEY, "v2");
      routerVersion = "v2";
      const { result } = await boot();
      act(() => setUpdateStatus({ ...structuredClone(fixtureUpdateStatus), current_version: "v2", newest_known: known }));
      expect(result.current.state).toEqual({ kind: "confirmed", version: "v2" });
    });

    it("acting on it opens About at the notes and clears the confirmation", async () => {
      window.localStorage.clear();
      window.sessionStorage.setItem(UPDATED_FLAG_KEY, "v2");
      routerVersion = "v2";
      const { result } = await boot();
      act(() => setUpdateStatus({ ...structuredClone(fixtureUpdateStatus), current_version: "v2", newest_known: known }));
      act(() => result.current.act("whats_new"));
      expect(window.location.hash).toBe("#about");
      expect(consumeNotesFocus()).toBe(true);
      expect(result.current.state.kind).toBe("none");
    });
  });

  it("shows a pending switch from the shared status", async () => {
    const { result } = await boot();
    act(() =>
      setUpdateStatus({
        ...fixtureUpdateStatus,
        pending_request: { name: "v2", mode: "when_idle", requested_at: "" },
        supervisor: { present: true, switch: null },
      }),
    );
    expect(result.current.state).toMatchObject({ kind: "pending", version: "v2" });
  });

  it("a supervisor that is missing right after one carried a switch out reads as restarting, not as a failure", async () => {
    const { result } = await boot();
    const by = { device: "FP-MAC", name: "Drews-MacBook-Air" };
    const req = { name: "v2", mode: "when_idle" as const, requested_at: "", by };
    act(() => setUpdateStatus({ ...structuredClone(fixtureUpdateStatus), pending_request: req, supervisor: { present: true, switch: { phase: "waiting_idle", to: "v2", at: "", by, busy: { turns: 0, pipeline_tasks: 0 } } } }));
    expect(result.current.state).toMatchObject({ kind: "pending", supervised: true });
    // The new mads up hasn't written its state yet.
    act(() => setUpdateStatus({ ...structuredClone(fixtureUpdateStatus), pending_request: req, supervisor: { present: false, switch: null } }));
    expect(result.current.state).toEqual({ kind: "restarting", version: "v2", by: "Drews-MacBook-Air" });
  });

  it("a switch fast enough that no poll failed is noticed from the next status", async () => {
    const { result } = await boot();
    // No stream drop, no focus: only a status read from the new services.
    routerVersion = "v2";
    act(() => setUpdateStatus({ ...fixtureUpdateStatus, current_version: "v2" }));
    await flush();
    expect(result.current.state).toEqual({ kind: "switched", version: "v2" });
    await act(async () => void (await vi.advanceTimersByTimeAsync(RELOAD_DELAY_MS)));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("a status at the version the window booted with changes nothing", async () => {
    const { result } = await boot();
    act(() => setUpdateStatus({ ...fixtureUpdateStatus, current_version: "v1" }));
    await flush();
    expect(result.current.state.kind).toBe("none");
  });
});
