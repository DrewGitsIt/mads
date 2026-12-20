import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { BackgroundBridge, BackgroundState } from "../../../platform/backgroundBridge";
import { GeneralSection } from "./GeneralSection";

const base: BackgroundState = {
  startOnLogin: { on: true, available: true },
  quitToTray: true,
  trayPlace: "menu bar",
};

function withBridge(bridge: Partial<BackgroundBridge> | undefined, app = true): void {
  (window as { mads?: unknown }).mads = bridge || app ? { app: app ? {} : undefined, background: bridge } : undefined;
}

afterEach(() => {
  delete (window as { mads?: unknown }).mads;
});

describe("GeneralSection", () => {
  it("shows both settings as the shell holds them", async () => {
    withBridge({ get: vi.fn().mockResolvedValue(base) });
    render(<GeneralSection />);
    const login = await screen.findByRole("switch", { name: "Start on login" });
    expect(login.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("switch", { name: "Quit to menu bar" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText(/in the menu bar with no window/)).toBeTruthy();
  });

  it("names the tray on Linux", async () => {
    withBridge({ get: vi.fn().mockResolvedValue({ ...base, trayPlace: "tray" }) });
    render(<GeneralSection />);
    expect(await screen.findByRole("switch", { name: "Quit to tray" })).toBeTruthy();
    expect(screen.getByText(/Ctrl\+Q/)).toBeTruthy();
  });

  it("saves a change at once and shows what the shell answers", async () => {
    const setQuitToTray = vi.fn().mockResolvedValue({ ...base, quitToTray: false });
    withBridge({ get: vi.fn().mockResolvedValue(base), setQuitToTray });
    render(<GeneralSection />);
    const sw = await screen.findByRole("switch", { name: "Quit to menu bar" });
    await act(async () => fireEvent.click(sw));
    expect(setQuitToTray).toHaveBeenCalledWith(false);
    await waitFor(() => expect(sw.getAttribute("aria-checked")).toBe("false"));
  });

  it("says why it can't start at login in a dev run", async () => {
    withBridge({
      get: vi.fn().mockResolvedValue({
        ...base,
        startOnLogin: { on: false, available: false, reason: "Only the installed mads app can start at login." },
      }),
    });
    render(<GeneralSection />);
    const sw = await screen.findByRole("switch", { name: "Start on login" });
    expect((sw as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Only the installed mads app can start at login.")).toBeTruthy();
  });

  it("asks for approval when macOS holds the login item", async () => {
    withBridge({ get: vi.fn().mockResolvedValue({ ...base, startOnLogin: { on: true, available: true, needsApproval: true } }) });
    render(<GeneralSection />);
    expect(await screen.findByText(/allow mads in System Settings/)).toBeTruthy();
  });

  it("shows a refused change as the row's error", async () => {
    const setStartOnLogin = vi.fn().mockRejectedValue(new Error("Operation not permitted"));
    withBridge({ get: vi.fn().mockResolvedValue(base), setStartOnLogin });
    render(<GeneralSection />);
    const sw = await screen.findByRole("switch", { name: "Start on login" });
    await act(async () => fireEvent.click(sw));
    expect(await screen.findByText(/Operation not permitted/)).toBeTruthy();
  });

  it("asks an older app to update", () => {
    withBridge(undefined, true);
    render(<GeneralSection />);
    expect(screen.getByText(/Update the app/)).toBeTruthy();
  });

  it("points a browser tab at the app", () => {
    withBridge(undefined, false);
    render(<GeneralSection />);
    expect(screen.getByText(/Open Settings in the app/)).toBeTruthy();
  });
});
