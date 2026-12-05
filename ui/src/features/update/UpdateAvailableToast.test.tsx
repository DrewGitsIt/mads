import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { router } from "../../router/client";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus } from "../../router/types";
import { OPEN_SETTINGS_EVENT } from "../../appNavigation";
import { consumeNotesFocus, setUpdateStatus } from "../settings/state/updateStore";
import { UpdateAvailableToast } from "./UpdateAvailableToast";
import { DISMISSED_KEY } from "./updateToast";

const available = (version: string, notes = "- a\n- b\n- c"): UpdateStatus => ({
  ...structuredClone(fixtureUpdateStatus),
  current_version: "v0.5.0",
  check: { current_version: "v0.5.0", latest_version: version, update_available: true, notes },
});

describe("UpdateAvailableToast", () => {
  beforeEach(() => {
    window.localStorage.clear();
    setUpdateStatus(null);
    consumeNotesFocus();
  });
  afterEach(() => vi.restoreAllMocks());

  it("says what is available and how much changed", () => {
    setUpdateStatus(available("v0.6.0"));
    render(<UpdateAvailableToast />);
    expect(screen.getByText("mads v0.6.0 is available · 3 changes")).toBeTruthy();
    for (const name of ["Update", "What’s new", "Later"]) expect(screen.getByRole("button", { name })).toBeTruthy();
  });

  it("is not there when nothing is available", () => {
    setUpdateStatus(structuredClone(fixtureUpdateStatus));
    render(<UpdateAvailableToast />);
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("Later records the version, and the toast stays gone for it", () => {
    setUpdateStatus(available("v0.6.0"));
    const { unmount } = render(<UpdateAvailableToast />);
    fireEvent.click(screen.getByRole("button", { name: "Later" }));
    expect(window.localStorage.getItem(DISMISSED_KEY)).toBe("v0.6.0");
    expect(screen.queryByRole("status")).toBeNull();
    unmount();
    // A reload: same version, no toast.
    render(<UpdateAvailableToast />);
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("the ✕ dismisses the same way", () => {
    setUpdateStatus(available("v0.6.0"));
    render(<UpdateAvailableToast />);
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(window.localStorage.getItem(DISMISSED_KEY)).toBe("v0.6.0");
  });

  it("a newer version re-arms it", () => {
    window.localStorage.setItem(DISMISSED_KEY, "v0.6.0");
    setUpdateStatus(available("v0.6.0"));
    render(<UpdateAvailableToast />);
    expect(screen.queryByRole("status")).toBeNull();
    act(() => setUpdateStatus(available("v0.7.0")));
    expect(screen.getByText(/mads v0.7.0 is available/)).toBeTruthy();
  });

  it("goes quiet once the update is downloaded, without recording a dismissal", () => {
    setUpdateStatus(available("v0.6.0"));
    render(<UpdateAvailableToast />);
    act(() => setUpdateStatus({ ...available("v0.6.0"), stage: { phase: "staged", version: "v0.6.0", done: 0, total: 0 } }));
    expect(screen.queryByRole("status")).toBeNull();
    expect(window.localStorage.getItem(DISMISSED_KEY)).toBeNull();
  });

  it("Update checks, then starts the download About starts", async () => {
    setUpdateStatus(available("v0.6.0"));
    const calls: string[] = [];
    vi.spyOn(router, "checkForUpdate").mockImplementation(async () => {
      calls.push("check");
      return { current_version: "v0.5.0", update_available: true, latest_version: "v0.6.0" };
    });
    const downloading = { ...available("v0.6.0"), stage: { phase: "downloading" as const, version: "v0.6.0", done: 1, total: 4 } };
    vi.spyOn(router, "stageUpdate").mockImplementation(async () => {
      calls.push("stage");
      return downloading;
    });
    render(<UpdateAvailableToast />);
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(calls).toEqual(["check", "stage"]));
    expect(window.localStorage.getItem(DISMISSED_KEY)).toBe("v0.6.0");
  });

  it("What's new opens Settings → About with the notes asked for", () => {
    setUpdateStatus(available("v0.6.0"));
    const opened = vi.fn();
    window.addEventListener(OPEN_SETTINGS_EVENT, opened);
    render(<UpdateAvailableToast />);
    fireEvent.click(screen.getByRole("button", { name: "What’s new" }));
    window.removeEventListener(OPEN_SETTINGS_EVENT, opened);
    expect(opened).toHaveBeenCalledTimes(1);
    expect(window.location.hash).toBe("#about");
    expect(consumeNotesFocus()).toBe(true);
    expect(window.localStorage.getItem(DISMISSED_KEY)).toBe("v0.6.0");
  });
});
