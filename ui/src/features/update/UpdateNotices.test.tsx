import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { OPEN_SETTINGS_EVENT } from "../../appNavigation";
import { router } from "../../router/client";
import { fixtureUpdateStatus } from "../../router/fixtures";
import { consumeNotesFocus, setUpdateStatus } from "../settings/state/updateStore";
import { CONFIRMED_MS, UpdateNotices, UpdateNoticesView } from "./UpdateNotices";
import { resetBootVersionForTests, type UseUpdateFlow } from "./useUpdateFlow";

function flow(over: Partial<UseUpdateFlow> = {}): UseUpdateFlow {
  return {
    flow: { kind: "none" },
    left: null,
    flowHidden: false,
    hideFlow: vi.fn(),
    busyTerminals: 0,
    cancelCountdown: vi.fn(),
    switched: null,
    outcome: null,
    dismissOutcome: vi.fn(),
    app: { kind: "none" },
    appAct: vi.fn(),
    ...over,
  };
}

describe("UpdateNoticesView", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("says nothing when nothing is happening", () => {
    const { container } = render(<UpdateNoticesView flow={flow()} />);
    expect(container.textContent).toBe("");
    expect(screen.queryByRole("status")).toBeNull();
  });

  describe("the countdown panel", () => {
    const counting = (over: Partial<UseUpdateFlow> = {}) =>
      flow({ flow: { kind: "countdown", version: "v2", deadline: 0, seconds: 3 }, left: 3, ...over });

    it("reads 'mads restarts in N…' with the live number, and says one restart covers both", () => {
      const { rerender } = render(<UpdateNoticesView flow={counting()} />);
      expect(screen.getByText("mads restarts in 3…")).toBeTruthy();
      expect(screen.getByText("One restart updates services and app.")).toBeTruthy();
      rerender(<UpdateNoticesView flow={counting({ left: 1 })} />);
      expect(screen.getByText("mads restarts in 1…")).toBeTruthy();
    });

    it("warns how many terminals will close, only when some are busy", () => {
      const { rerender } = render(<UpdateNoticesView flow={counting()} />);
      expect(screen.queryByText(/will close/)).toBeNull();
      rerender(<UpdateNoticesView flow={counting({ busyTerminals: 1 })} />);
      expect(screen.getByText(/1 terminal with a running command will close\./)).toBeTruthy();
      rerender(<UpdateNoticesView flow={counting({ busyTerminals: 3 })} />);
      expect(screen.getByText(/3 terminals with running commands will close\./)).toBeTruthy();
    });

    it("Cancel cancels the countdown; the × only hides the panel", () => {
      const f = counting();
      render(<UpdateNoticesView flow={f} />);
      fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      expect(f.cancelCountdown).toHaveBeenCalledTimes(1);
      fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(f.hideFlow).toHaveBeenCalled();
      expect(f.cancelCountdown).toHaveBeenCalledTimes(1);
    });

    it("stays up as long as the countdown does (no timer of its own), and is gone once hidden", () => {
      vi.useFakeTimers();
      const f = counting();
      const { rerender, container } = render(<UpdateNoticesView flow={f} />);
      act(() => vi.advanceTimersByTime(60_000));
      expect(f.hideFlow).not.toHaveBeenCalled();
      expect(container.querySelector("[aria-hidden='true'] > i")).toBeNull();
      rerender(<UpdateNoticesView flow={counting({ flowHidden: true })} />);
      expect(screen.queryByRole("status")).toBeNull();
    });

    it("another device's update names it in the same countdown", () => {
      render(<UpdateNoticesView flow={counting({ flow: { kind: "countdown", version: "v2", deadline: 0, seconds: 3, by: "laptop" } })} />);
      expect(screen.getByText("laptop is updating this device · restarts in 3…")).toBeTruthy();
      expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
    });
  });

  describe("the remote-update notice", () => {
    const remote = (working: number, over: Partial<UseUpdateFlow> = {}) =>
      flow({ flow: { kind: "waiting", version: "v0.5.0", working, by: "laptop" }, ...over });

    it("says who is updating this device, to what, and what it waits for", () => {
      render(<UpdateNoticesView flow={remote(2)} />);
      expect(screen.getByText("laptop is updating this device to v0.5.0")).toBeTruthy();
      expect(screen.getByText("Waits for 2 sessions to finish.")).toBeTruthy();
    });

    it("is singular for one session, and has a moment's wording for none", () => {
      const { rerender } = render(<UpdateNoticesView flow={remote(1)} />);
      expect(screen.getByText("Waits for 1 session to finish.")).toBeTruthy();
      rerender(<UpdateNoticesView flow={remote(0)} />);
      expect(screen.getByText("Starting in a moment.")).toBeTruthy();
    });

    it("has an × that hides it, and a Cancel that withdraws the request", () => {
      const cancel = vi.spyOn(router, "cancelUpdate").mockResolvedValue(structuredClone(fixtureUpdateStatus));
      const f = remote(1);
      render(<UpdateNoticesView flow={f} />);
      fireEvent.click(screen.getByRole("button", { name: "Cancel update" }));
      expect(cancel).toHaveBeenCalledTimes(1);
      fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(f.hideFlow).toHaveBeenCalled();
    });

    it("a local request has no notice here (About tells it)", () => {
      render(<UpdateNoticesView flow={flow({ flow: { kind: "waiting", version: "v0.5.0", working: 2 } })} />);
      expect(screen.queryByRole("status")).toBeNull();
    });
  });

  describe("restarting", () => {
    it("is a full-window 'Updating to vX…'", () => {
      render(<UpdateNoticesView flow={flow({ flow: { kind: "restarting", version: "v0.5.0" } })} />);
      const screenEl = screen.getByTestId("update-restarting");
      expect(screenEl.textContent).toContain("Updating to v0.5.0…");
    });

    it("stays up while the window waits to reload, and says which key to press once the reload didn't happen", () => {
      const { rerender } = render(<UpdateNoticesView flow={flow({ switched: { version: "v0.5.0" } })} />);
      expect(screen.getByTestId("update-restarting").textContent).toContain("Updating to v0.5.0…");
      rerender(<UpdateNoticesView flow={flow({ switched: { version: "v0.5.0", reloadKey: "Ctrl+R" } })} />);
      expect(screen.getByText("Press Ctrl+R to reload this window.")).toBeTruthy();
    });

    it("without a version it still says it is updating", () => {
      render(<UpdateNoticesView flow={flow({ flow: { kind: "restarting", version: "" } })} />);
      expect(screen.getByTestId("update-restarting").textContent).toContain("Updating…");
    });
  });

  describe("Updated", () => {
    const confirmed = (whatsNew: boolean) => flow({ outcome: { kind: "confirmed", key: "k", version: "v0.5.0", from: "v0.4.0", whatsNew } });

    it("is a toast with a ✓, a ×, and What's new when the notes are known", () => {
      const f = confirmed(true);
      render(<UpdateNoticesView flow={f} />);
      expect(screen.getByText("Updated to v0.5.0 ✓")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(f.dismissOutcome).toHaveBeenCalledTimes(1);
    });

    it("What's new opens About at the notes and dismisses", () => {
      const f = confirmed(true);
      render(<UpdateNoticesView flow={f} />);
      consumeNotesFocus();
      fireEvent.click(screen.getByRole("button", { name: "What’s new" }));
      expect(window.location.hash).toBe("#about");
      expect(consumeNotesFocus()).toBe(true);
      expect(f.dismissOutcome).toHaveBeenCalled();
    });

    it("has no What's new without notes", () => {
      render(<UpdateNoticesView flow={confirmed(false)} />);
      expect(screen.queryByRole("button", { name: "What’s new" })).toBeNull();
    });

    it("hides itself after about 8 seconds", () => {
      vi.useFakeTimers();
      const f = confirmed(false);
      render(<UpdateNoticesView flow={f} />);
      expect(CONFIRMED_MS).toBe(8000);
      act(() => vi.advanceTimersByTime(CONFIRMED_MS - 1));
      expect(f.dismissOutcome).not.toHaveBeenCalled();
      act(() => vi.advanceTimersByTime(1));
      expect(f.dismissOutcome).toHaveBeenCalledTimes(1);
    });
  });

  describe("Couldn't update", () => {
    const rolled = (over: Partial<UseUpdateFlow> = {}) =>
      flow({ outcome: { kind: "rolled_back", key: "k", version: "v0.5.0", from: "v0.4.0", detail: "never healthy", whatsNew: false }, ...over });

    it("names both versions, and is a dismissible alert", () => {
      const f = rolled();
      render(<UpdateNoticesView flow={f} />);
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain("Couldn’t update to v0.5.0");
      expect(alert.textContent).toContain("mads went back to v0.4.0.");
      fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(f.dismissOutcome).toHaveBeenCalledTimes(1);
    });

    it("doesn't hide on its own", () => {
      vi.useFakeTimers();
      const f = rolled();
      render(<UpdateNoticesView flow={f} />);
      act(() => vi.advanceTimersByTime(10 * 60_000));
      expect(f.dismissOutcome).not.toHaveBeenCalled();
      expect(screen.getByRole("alert")).toBeTruthy();
    });

    it("Details opens About, where the reason is", () => {
      const opened = vi.fn();
      window.addEventListener(OPEN_SETTINGS_EVENT, opened);
      render(<UpdateNoticesView flow={rolled()} />);
      fireEvent.click(screen.getByRole("button", { name: "Details" }));
      window.removeEventListener(OPEN_SETTINGS_EVENT, opened);
      expect(opened).toHaveBeenCalledTimes(1);
      expect(window.location.hash).toBe("#about");
    });
  });

  describe("the app's own half", () => {
    it("a newer app needed gets a dismissible notice with its action; an ordinary downloaded app gets none", () => {
      const act1 = vi.fn();
      const { rerender } = render(
        <UpdateNoticesView flow={flow({ app: { kind: "needs_newer", step: "install", version: "v0.5.0", mode: "button", platform: "deb", releaseUrl: "u" }, appAct: act1 })} />,
      );
      expect(screen.getByText("This version of mads needs a newer app")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Install app update" }));
      expect(act1).toHaveBeenCalledWith("install_app");
      rerender(<UpdateNoticesView flow={flow({ app: { kind: "ready", version: "v0.5.0", mode: "button", platform: "deb" } })} />);
      expect(screen.queryByRole("status")).toBeNull();
    });

    it("× dismisses it", () => {
      render(<UpdateNoticesView flow={flow({ app: { kind: "relaunch", version: "v0.5.0" } })} />);
      expect(screen.getByText("Restart mads to finish updating the app")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
      expect(screen.queryByText("Restart mads to finish updating the app")).toBeNull();
    });
  });
});

describe("UpdateNotices (wired to the status)", () => {
  beforeEach(() => {
    resetBootVersionForTests();
    setUpdateStatus(null);
    window.localStorage.clear();
    vi.spyOn(router, "getVersion").mockResolvedValue({ version: "v1", dirty: false, stamped: true });
    vi.spyOn(router, "getUpdateStatus").mockResolvedValue(structuredClone(fixtureUpdateStatus));
  });
  afterEach(() => vi.restoreAllMocks());

  it("a countdown in the status shows the panel, and Cancel answers cancel", async () => {
    const answer = vi.spyOn(router, "answerUpdateCountdown").mockResolvedValue(structuredClone(fixtureUpdateStatus));
    render(<UpdateNotices />);
    act(() =>
      setUpdateStatus({
        ...structuredClone(fixtureUpdateStatus),
        pending_request: { name: "v2", mode: "when_idle", requested_at: "t" },
        supervisor: { present: true, switch: { phase: "countdown", to: "v2", at: "", deadline: new Date(Date.now() + 60_000).toISOString(), countdown_seconds: 3 } },
      }),
    );
    expect(await screen.findByText("mads restarts in 3…")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(answer).toHaveBeenCalledWith("cancel");
    expect(screen.queryByText("mads restarts in 3…")).toBeNull();
  });

  it("a recent done switch at the running version tells 'Updated to vX ✓' once", async () => {
    render(<UpdateNotices />);
    act(() =>
      setUpdateStatus({
        ...structuredClone(fixtureUpdateStatus),
        current_version: "v1",
        supervisor: { present: true, switch: { phase: "done", to: "v1", from: "v0", at: new Date().toISOString() } },
      }),
    );
    expect(await screen.findByText("Updated to v1 ✓")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText("Updated to v1 ✓")).toBeNull();
  });
});
