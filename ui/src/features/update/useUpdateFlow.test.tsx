import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest";
import { router } from "../../router/client";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { BusHealth } from "../../router/events";
import type { UpdateStatus, UpdateSwitchState } from "../../router/types";
import { setUpdateStatus } from "../settings/state/updateStore";
import { RELOAD_DELAY_MS, RELOAD_STUCK_MS, TYPING_QUIET_MS } from "./reloadPolicy";
import { FLOW_POLL_MS, IDLE_POLL_MS, OUTCOME_KEY, PRELOAD_RELOAD_KEY, resetBootVersionForTests, useUpdateFlow } from "./useUpdateFlow";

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
const advance = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
const setHealth = (state: BusHealth["state"]) => act(() => healthListener?.({ state }));

const BY = { device: "FP-MAC", name: "mac" };
const request = (by?: typeof BY) => ({ name: "v2", mode: "when_idle" as const, requested_at: "2026-12-05T11:59:00Z", by });
function status(over: Partial<UpdateStatus> = {}, sw: UpdateSwitchState | null = null): UpdateStatus {
  return { ...structuredClone(fixtureUpdateStatus), supervisor: { present: true, switch: sw }, ...over };
}
const countdownStatus = (deadlineIn: number, by?: typeof BY) =>
  status(
    { pending_request: request(by) },
    { phase: "countdown", to: "v2", at: new Date().toISOString(), deadline: new Date(Date.now() + deadlineIn).toISOString(), countdown_seconds: 3, by },
  );

describe("useUpdateFlow", () => {
  const reload = vi.fn();
  let proceed: MockInstance<typeof router.answerUpdateCountdown>;
  beforeEach(() => {
    vi.useFakeTimers();
    resetBootVersionForTests();
    setUpdateStatus(null);
    window.sessionStorage.clear();
    window.localStorage.clear();
    reload.mockReset();
    routerVersion = "v1";
    vi.spyOn(router, "getVersion").mockImplementation(async () => ({ version: routerVersion, dirty: false, stamped: true }));
    vi.spyOn(router, "getUpdateStatus").mockResolvedValue(structuredClone(fixtureUpdateStatus));
    proceed = vi.spyOn(router, "answerUpdateCountdown").mockResolvedValue(structuredClone(fixtureUpdateStatus));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    document.body.innerHTML = "";
  });

  async function boot() {
    const h = renderHook(() => useUpdateFlow({ reload }));
    await flush();
    return h;
  }
  async function dropAndReturn() {
    await setHealth("failing");
    await setHealth("live");
    await flush();
  }

  describe("the reload after the services switch", () => {
    it("does nothing when the stream comes back to the same version", async () => {
      const { result } = await boot();
      await setHealth("live");
      await dropAndReturn();
      await advance(RELOAD_DELAY_MS * 3);
      expect(result.current.switched).toBeNull();
      expect(reload).not.toHaveBeenCalled();
    });

    it("a changed version after a reconnect shows the restarting state, then reloads after the delay", async () => {
      const { result } = await boot();
      await setHealth("live");
      routerVersion = "v2";
      await dropAndReturn();
      expect(result.current.switched).toEqual({ version: "v2", by: undefined });
      expect(reload).not.toHaveBeenCalled();
      await advance(RELOAD_DELAY_MS);
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("a window that is still here after asking for the reload says to press the reload key", async () => {
      const { result } = await boot();
      await setHealth("live");
      routerVersion = "v2";
      await dropAndReturn();
      await advance(RELOAD_DELAY_MS);
      expect(reload).toHaveBeenCalledTimes(1);
      await advance(RELOAD_STUCK_MS - 1);
      expect(result.current.switched?.reloadKey).toBeUndefined();
      await advance(1);
      expect(result.current.switched?.reloadKey).toMatch(/^(Ctrl\+R|⌘R)$/);
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("a reload that works never shows the fallback (the page, and its timer, are gone)", async () => {
      const { result, unmount } = await boot();
      await setHealth("live");
      routerVersion = "v2";
      await dropAndReturn();
      await advance(RELOAD_DELAY_MS);
      unmount();
      await advance(RELOAD_STUCK_MS * 2);
      expect(result.current.switched).not.toBeNull();
      expect(result.current.switched?.reloadKey).toBeUndefined();
    });

    it("names the device that asked, as the pending request did", async () => {
      const { result } = await boot();
      await setHealth("live");
      act(() => setUpdateStatus(status({ pending_request: request(BY) }, { phase: "waiting_idle", to: "v2", at: "", by: BY, busy: { turns: 1, pipeline_tasks: 0 } })));
      await flush();
      expect(result.current.flow).toMatchObject({ kind: "waiting", by: "mac", working: 1 });
      routerVersion = "v2";
      await dropAndReturn();
      expect(result.current.switched).toEqual({ version: "v2", by: "mac" });
    });

    it("defers the reload while the user is typing in a field", async () => {
      const { result } = await boot();
      await setHealth("live");
      const input = document.createElement("input");
      document.body.append(input);
      input.focus();
      routerVersion = "v2";
      await dropAndReturn();
      await advance(RELOAD_DELAY_MS - 500);
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
      await advance(1000);
      expect(reload).not.toHaveBeenCalled();
      expect(result.current.switched).not.toBeNull();
      await advance(TYPING_QUIET_MS);
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("a failed lazy chunk triggers a reload even at the same version, once", async () => {
      await boot();
      const ev = new Event("vite:preloadError", { cancelable: true });
      window.dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      await flush();
      await advance(RELOAD_DELAY_MS);
      expect(reload).toHaveBeenCalledTimes(1);
      expect(window.sessionStorage.getItem(PRELOAD_RELOAD_KEY)).not.toBeNull();
    });

    it("a chunk still missing right after a reload does not loop", async () => {
      window.sessionStorage.setItem(PRELOAD_RELOAD_KEY, String(Date.now()));
      await boot();
      window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
      await flush();
      await advance(RELOAD_DELAY_MS * 2);
      expect(reload).not.toHaveBeenCalled();
    });

    it("a switch fast enough that no poll failed is noticed from the next status", async () => {
      const { result } = await boot();
      routerVersion = "v2";
      act(() => setUpdateStatus({ ...fixtureUpdateStatus, current_version: "v2" }));
      await flush();
      expect(result.current.switched).toEqual({ version: "v2", by: undefined });
      await advance(RELOAD_DELAY_MS);
      expect(reload).toHaveBeenCalledTimes(1);
    });

    it("a status at the version the window booted with changes nothing", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus({ ...fixtureUpdateStatus, current_version: "v1" }));
      await flush();
      expect(result.current.switched).toBeNull();
    });
  });

  describe("the flow", () => {
    it("waiting, from the shared status", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(status({ pending_request: request() })));
      expect(result.current.flow).toMatchObject({ kind: "waiting", version: "v2" });
    });

    it("a supervisor that is missing right after one carried a switch out reads as restarting, not as a failure", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(status({ pending_request: request(BY) }, { phase: "waiting_idle", to: "v2", at: "", by: BY, busy: { turns: 0, pipeline_tasks: 0 } })));
      expect(result.current.flow.kind).toBe("waiting");
      act(() => setUpdateStatus(status({ pending_request: request(BY), supervisor: { present: false, switch: null } })));
      expect(result.current.flow).toMatchObject({ kind: "restarting", version: "v2", by: "mac" });
    });

    it("a status poll that fails mid-switch means the Router is restarting; it answering again clears it", async () => {
      const get = vi.spyOn(router, "getUpdateStatus");
      const { result } = await boot();
      act(() => setUpdateStatus(status({}, { phase: "switching", to: "v2", at: "" })));
      expect(result.current.flow.kind).toBe("restarting");
      get.mockRejectedValue(new Error("down"));
      await advance(FLOW_POLL_MS + 10);
      expect(result.current.flow.kind).toBe("restarting");
      get.mockResolvedValue(status());
      await advance(FLOW_POLL_MS + 10);
      expect(result.current.flow.kind).toBe("none");
    });

    it("an idle window rereads the local status every few seconds, so a remote request is noticed", async () => {
      const get = vi.spyOn(router, "getUpdateStatus").mockResolvedValue(status());
      const { result } = await boot();
      expect(result.current.flow.kind).toBe("none");
      get.mockResolvedValue(status({ pending_request: request(BY) }, { phase: "waiting_idle", to: "v2", at: "", by: BY, busy: { turns: 1, pipeline_tasks: 0 } }));
      await advance(IDLE_POLL_MS + 10);
      expect(result.current.flow).toMatchObject({ kind: "waiting", by: "mac" });
      // And closer once something is pending.
      get.mockClear();
      await advance(FLOW_POLL_MS * 3 + 10);
      expect(get.mock.calls.length).toBeGreaterThanOrEqual(3);
    });

    it("dismissing a notice hides it for that request only", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(status({ pending_request: request(BY) })));
      expect(result.current.flowHidden).toBe(false);
      act(() => result.current.hideFlow());
      expect(result.current.flowHidden).toBe(true);
      // The countdown that follows is its own notice.
      act(() => setUpdateStatus(countdownStatus(3000, BY)));
      expect(result.current.flowHidden).toBe(false);
      // A later request is not hidden by the earlier dismissal.
      act(() => setUpdateStatus(status({ pending_request: { ...request(BY), requested_at: "2026-12-05T12:30:00Z" } })));
      expect(result.current.flowHidden).toBe(false);
    });
  });

  describe("the countdown", () => {
    /** The Router keeps saying so: the poll that runs while counting down reads this status again. */
    const serve = (s: UpdateStatus) => {
      vi.spyOn(router, "getUpdateStatus").mockResolvedValue(s);
      setUpdateStatus(s);
    };

    it("counts down from the deadline, then answers proceed once", async () => {
      const { result } = await boot();
      act(() => serve(countdownStatus(3000)));
      expect(result.current.flow.kind).toBe("countdown");
      expect(result.current.left).toBe(3);
      await advance(1100);
      expect(result.current.left).toBe(2);
      await advance(1000);
      expect(result.current.left).toBe(1);
      expect(proceed).not.toHaveBeenCalled();
      await advance(1000);
      expect(proceed).toHaveBeenCalledTimes(1);
      expect(proceed).toHaveBeenCalledWith("proceed");
      await advance(2000);
      expect(proceed).toHaveBeenCalledTimes(1);
    });

    it("Cancel answers cancel, hides the panel, and never proceeds", async () => {
      const cancel = proceed;
      const { result } = await boot();
      act(() => serve(countdownStatus(3000)));
      await advance(500);
      act(() => result.current.cancelCountdown());
      expect(cancel).toHaveBeenCalledTimes(1);
      expect(cancel).toHaveBeenCalledWith("cancel");
      expect(result.current.flowHidden).toBe(true);
      await advance(5000);
      expect(cancel).toHaveBeenCalledTimes(1); // no "proceed" after the deadline
    });

    it("a deadline already past answers proceed at once", async () => {
      await boot();
      act(() => serve(countdownStatus(-500)));
      await flush();
      expect(proceed).toHaveBeenCalledWith("proceed");
    });

    it("a hidden (×) panel still lets the countdown run out: the request wasn't withdrawn", async () => {
      const { result } = await boot();
      act(() => serve(countdownStatus(1000)));
      act(() => result.current.hideFlow());
      await advance(1500);
      expect(proceed).toHaveBeenCalledWith("proceed");
    });

    it("a remote request's countdown names the device and is the same countdown", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(countdownStatus(3000, BY)));
      expect(result.current.flow).toMatchObject({ kind: "countdown", by: "mac" });
      expect(result.current.left).toBe(3);
    });
  });

  describe("what just happened", () => {
    const at = () => new Date().toISOString();
    const done = (): UpdateStatus =>
      status({ current_version: "v1", newest_known: { version: "v1", checked_at: "", manifest_url: "u", notes: "- a" } }, { phase: "done", to: "v1", from: "v0", at: at() });
    const rolled = (): UpdateStatus => status({ current_version: "v1" }, { phase: "rolled_back", to: "v2", from: "v1", detail: "never healthy", at: at() });

    it("confirms an update once, with What's new when the notes are known, and dismisses", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(done()));
      expect(result.current.outcome).toMatchObject({ kind: "confirmed", version: "v1", whatsNew: true });
      expect(window.localStorage.getItem(OUTCOME_KEY)).toBe(result.current.outcome?.key);
      act(() => result.current.dismissOutcome());
      expect(result.current.outcome).toBeNull();
      act(() => setUpdateStatus(done()));
      expect(result.current.outcome).toBeNull(); // the same outcome is not told again
    });

    it("a window opened after the update (a relaunch) tells it, once across windows", async () => {
      setUpdateStatus(done());
      const first = await boot();
      expect(first.result.current.outcome?.kind).toBe("confirmed");
      first.unmount();
      const second = await boot();
      expect(second.result.current.outcome).toBeNull();
    });

    it("a rollback is told with the version tried and the one mads is on", async () => {
      const { result } = await boot();
      act(() => setUpdateStatus(rolled()));
      expect(result.current.outcome).toMatchObject({ kind: "rolled_back", version: "v2", from: "v1", detail: "never healthy" });
    });

    it("an outcome older than the freshness window is history", async () => {
      const old = done();
      old.supervisor.switch!.at = new Date(Date.now() - 3 * 3600_000).toISOString();
      setUpdateStatus(old);
      const { result } = await boot();
      expect(result.current.outcome).toBeNull();
    });

    it("is not told by a window that is about to reload (the new one tells it)", async () => {
      const { result } = await boot();
      await setHealth("live");
      routerVersion = "v2";
      act(() => setUpdateStatus({ ...done(), current_version: "v2", supervisor: { present: true, switch: { phase: "done", to: "v2", at: at() } } }));
      await flush();
      expect(result.current.switched).not.toBeNull();
      expect(result.current.outcome).toBeNull();
      expect(window.localStorage.getItem(OUTCOME_KEY)).toBeNull();
    });
  });
});
