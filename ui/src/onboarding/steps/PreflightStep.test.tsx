import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource } from "../../router/testFakeEventSource";
import { resetDevicesForTests } from "../../router/devices";
import { PreflightStep } from "./PreflightStep";
import { fixtureHarnessInventory, fixturePreflightChecks } from "../../router/fixtures";

// The Installed agents card reads the live paired-devices list (All devices), which follows the event stream.
beforeEach(() => {
  vi.stubGlobal("EventSource", FakeEventSource);
  resetDevicesForTests();
});
import type { PreflightCheck } from "../../router/types";

/** A fresh Response per call: /preflight answers checks, /harnesses the fixture inventory. */
function stubRouter(checks: PreflightCheck[]) {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL) => {
      const body = new URL(input.toString()).pathname.startsWith("/harnesses") ? fixtureHarnessInventory : checks;
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
    }),
  );
}

/** The preflight checks list, apart from the Installed agents card below it. */
function checksList(): HTMLElement {
  return document.querySelector<HTMLElement>("[data-preflight-check]")!.closest("ul")!;
}

describe("PreflightStep", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders checks and always allows Continue", async () => {
    stubRouter(fixturePreflightChecks);
    const onNext = vi.fn();
    render(<PreflightStep onNext={onNext} onBack={vi.fn()} />);
    await waitFor(() => expect(screen.getByText("Git")).toBeTruthy());
    fireEvent.click(screen.getByText("Continue"));
    expect(onNext).toHaveBeenCalledTimes(1);
  });

  it("calls onBack", async () => {
    stubRouter(fixturePreflightChecks);
    const onBack = vi.fn();
    render(<PreflightStep onNext={vi.fn()} onBack={onBack} />);
    await waitFor(() => expect(screen.getByText("Git")).toBeTruthy());
    fireEvent.click(screen.getByText("Back"));
    expect(onBack).toHaveBeenCalledTimes(1);
  });

  it("renders a failing check's fix_hint and still allows Continue", async () => {
    stubRouter(fixturePreflightChecks);
    const onNext = vi.fn();
    render(<PreflightStep onNext={onNext} onBack={vi.fn()} />);
    await waitFor(() => expect(within(checksList()).getByText("goose")).toBeTruthy());
    expect(screen.getByText("mads has only been proven against < 1.49.0, detected 1.50.1")).toBeTruthy();
    fireEvent.click(screen.getByText("Continue"));
    expect(onNext).toHaveBeenCalledTimes(1);
  });

  it("shows mergiraf as an optional warning with install guidance, and still allows Continue", async () => {
    stubRouter(fixturePreflightChecks);
    const onNext = vi.fn();
    render(<PreflightStep onNext={onNext} onBack={vi.fn()} />);
    await waitFor(() => expect(screen.getByText("brew install mergiraf")).toBeTruthy());
    expect(screen.getByText(/merge code edits that touch the same file automatically/)).toBeTruthy();
    fireEvent.click(screen.getByText("Continue"));
    expect(onNext).toHaveBeenCalledTimes(1);
  });
});

describe("PreflightStep's installed agents", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shows the agents already on the device and whether each is signed in", async () => {
    stubRouter(fixturePreflightChecks);
    render(<PreflightStep onNext={vi.fn()} onBack={vi.fn()} />);
    await waitFor(() => expect(document.querySelector('[data-harness="codex"]')).toBeTruthy());
    const codex = document.querySelector<HTMLElement>('[data-harness="codex"]')!;
    expect(codex.textContent).toContain("Codex (ChatGPT)");
    expect(codex.textContent).toContain("signed in");
    expect(screen.getByTestId("harnesses-detected").textContent).toContain("Gemini CLI");
  });
});
