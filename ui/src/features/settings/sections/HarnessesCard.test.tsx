import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource } from "../../../router/testFakeEventSource";
import { resetDevicesForTests } from "../../../router/devices";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { HarnessesCard } from "./HarnessesCard";
import { applyHarnessPins, fixtureHarnessInventory, fixtureHarnessLatest } from "../../../router/fixtures";

// The Installed agents card reads the live paired-devices list (All devices), which follows the event stream.
beforeEach(() => {
  vi.stubGlobal("EventSource", FakeEventSource);
  resetDevicesForTests();
});
import type { HarnessInventory } from "../../../router/types";

type Call = { method: string; path: string; body?: unknown };
let calls: Call[];
let pins: Map<string, string>;
let inventory: HarnessInventory;
let updateJob: Record<string, unknown> | undefined;
let jobEnd: Record<string, unknown>;
let latest: typeof fixtureHarnessLatest;

beforeEach(() => {
  calls = [];
  pins = new Map();
  inventory = fixtureHarnessInventory;
  updateJob = undefined;
  jobEnd = { to_version: "1.61.1" };
  latest = fixtureHarnessLatest;
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL, init?: RequestInit) => {
      const url = new URL(input.toString());
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ method, path: url.pathname, body });
      const json = (b: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(b), { status }));
      const pinMatch = url.pathname.match(/^\/harnesses\/([^/]+)\/pin$/);
      if (pinMatch && method === "PUT") pins.set(pinMatch[1], body.path);
      if (pinMatch && method === "DELETE") pins.delete(pinMatch[1]);
      if (url.pathname === "/harnesses/updates") return json(latest);
      const upd = url.pathname.match(/^\/harnesses\/([^/]+)\/update$/);
      if (upd && method === "POST") {
        updateJob = { harness: upd[1], argv: ["/home/u/.local/bin/goose", "update"], state: "running", started_at: "x", from_version: "1.45.0" };
        return json({ id: "act1", version: 1, ended: false, job: updateJob }, 202);
      }
      if (upd) {
        expect(url.searchParams.get("action")).toBe("act1");
        return json({ id: "act1", version: 2, ended: true, job: { ...updateJob, state: "succeeded", ...jobEnd } });
      }
      if (url.pathname === "/sessions") {
        return json([
          { id: "s1", name: "a", provider: "goose", activity: "active" },
          { id: "s2", name: "b", provider: "goose", activity: "inactive" },
          { id: "s3", name: "c", provider: "codex", activity: "active" },
        ]);
      }
      if (url.pathname.startsWith("/harnesses")) return json(applyHarnessPins(inventory, pins));
      return json({ error: "not stubbed" }, 404);
    }),
  );
});

afterEach(() => vi.unstubAllGlobals());

function row(id: string): HTMLElement {
  const el = document.querySelector<HTMLElement>(`[data-harness="${id}"]`);
  if (!el) throw new Error(`no row for ${id}`);
  return el;
}

describe("HarnessesCard", () => {
  it("shows the copy mads runs, its version and sign-in, for every harness mads drives", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(screen.getByText("Claude Code")).toBeTruthy());
    const claude = row("claude-code");
    expect(claude.textContent).toContain("v2.1.322");
    expect(claude.textContent).toContain("signed in");
    expect(within(claude).getByTestId("harness-chosen-claude-code").textContent).toContain("/home/u/.local/bin/claude");
    expect(claude.textContent).toContain("native installer");
    // Absent harnesses are listed, dimmed, as not installed.
    expect(row("kiro-cli").textContent).toContain("not installed");
  });

  it("flags copies at different versions and lets the user choose one, then go back", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(row("goose")).toBeTruthy());
    const goose = row("goose");
    expect(goose.querySelector('[data-notice="versions_differ"]')).toBeTruthy();

    fireEvent.click(within(goose).getByRole("button", { name: /3 copies/ }));
    const copies = screen.getByTestId("harness-copies-goose");
    // The desktop app is listed but can't be chosen.
    const app = copies.querySelector<HTMLElement>('[data-copy="/usr/bin/goose"]')!;
    expect(app.textContent).toContain("desktop app, not the CLI");
    expect(within(app).queryByRole("button")).toBeNull();

    const desktopCLI = copies.querySelector<HTMLElement>('[data-copy="/usr/lib/goose/resources/bin/goose"]')!;
    fireEvent.click(within(desktopCLI).getByRole("button", { name: "Use this copy" }));
    await waitFor(() =>
      expect(screen.getByTestId("harness-chosen-goose").textContent).toContain("/usr/lib/goose/resources/bin/goose"),
    );
    expect(calls).toContainEqual({
      method: "PUT",
      path: "/harnesses/goose/pin",
      body: { path: "/usr/lib/goose/resources/bin/goose" },
    });
    expect(row("goose").textContent).toContain("chosen");

    fireEvent.click(within(row("goose")).getByRole("button", { name: "Use default" }));
    await waitFor(() =>
      expect(screen.getByTestId("harness-chosen-goose").textContent).toContain("/home/u/.local/bin/goose"),
    );
    expect(calls.some((c) => c.method === "DELETE" && c.path === "/harnesses/goose/pin")).toBe(true);
  });

  it("labels reported-only copies by what they are, without offering them twice", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(row("claude-code")).toBeTruthy());
    fireEvent.click(within(row("claude-code")).getByRole("button", { name: /2 copies/ }));
    const desktop = screen
      .getByTestId("harness-copies-claude-code")
      .querySelector<HTMLElement>('[data-copy="/home/u/.config/Claude/claude-code/2.1.215/claude"]')!;
    expect(desktop.textContent).toContain("Claude Desktop’s own copy (separate sign-in)");
  });

  it("lists agents mads can only detect, and not config-only leftovers", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(screen.getByTestId("harnesses-detected")).toBeTruthy());
    const detected = screen.getByTestId("harnesses-detected");
    expect(detected.textContent).toContain("Qwen Code");
    expect(detected.textContent).toContain("v0.30.1");
    expect(detected.textContent).not.toContain("Copilot");
  });

  it("rescans on request", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(row("codex")).toBeTruthy());
    fireEvent.click(screen.getByTestId("harnesses-rescan"));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.path === "/harnesses/rescan")).toBe(true));
  });
});

describe("HarnessesCard updates", () => {
  it("checks for newer versions on its own, but never updates without a click", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(row("goose").textContent).toContain("v1.61.1 available"));
    expect(row("claude-code").textContent).toContain("v2.1.334 available");
    // codex is current: no tag, no button.
    expect(row("codex").textContent).not.toContain("available");
    expect(within(row("codex")).queryByRole("button", { name: /Update to/ })).toBeNull();
    expect(calls.some((c) => c.path === "/harnesses/updates" && c.method === "GET")).toBe(true);
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/update"))).toBe(false);
  });

  it("names the command and the sessions it affects before updating, then reports the result", async () => {
    render(<HarnessesCard />);
    const button = await waitFor(() => within(row("goose")).getByRole("button", { name: "Update to v1.61.1" }));
    fireEvent.click(button);
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("Update goose to v1.61.1?");
    expect(dialog.textContent).toContain("/home/u/.local/bin/goose update");
    await waitFor(() => expect(dialog.textContent).toContain("1 running session uses goose"));
    expect(calls.some((c) => c.method === "POST" && c.path === "/harnesses/goose/update")).toBe(false);

    fireEvent.click(within(dialog).getByRole("button", { name: "Update" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.path === "/harnesses/goose/update")).toBe(true));
    await waitFor(() => expect(screen.getByTestId("harness-update-result-goose").textContent).toBe("Updated to v1.61.1"), {
      timeout: 4000,
    });
  });

  it("offers a Homebrew copy Homebrew's version, warns its sessions, and shows output when nothing installed", async () => {
    latest = {
      ...fixtureHarnessLatest,
      goose: { ...fixtureHarnessLatest.goose, tracks: { homebrew: { version: "1.60.0" } } },
    };
    inventory = {
      ...fixtureHarnessInventory,
      harnesses: fixtureHarnessInventory.harnesses.map((h) =>
        h.id === "goose"
          ? { ...h, update: { argv: ["/opt/homebrew/bin/brew", "upgrade", "x"], track: "homebrew", removes_old: true } }
          : h,
      ),
    };
    jobEnd = { to_version: "1.45.0", output: "To update, run: brew upgrade x" };
    render(<HarnessesCard />);
    fireEvent.click(await waitFor(() => within(row("goose")).getByRole("button", { name: "Update to v1.60.0" })));
    const dialog = await screen.findByRole("alertdialog");
    await waitFor(() => expect(dialog.textContent).toContain("Homebrew deletes the old version"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Update" }));
    const result = await screen.findByTestId("harness-update-result-goose");
    expect(result.textContent).toContain("didn’t install v1.60.0: still v1.45.0");
    expect(result.textContent).toContain("To update, run: brew upgrade x");
  });

  it("shows the note instead of a button when the copy updates itself", async () => {
    inventory = {
      ...fixtureHarnessInventory,
      harnesses: fixtureHarnessInventory.harnesses.map((h) =>
        h.id === "goose" ? { ...h, update: { manual: "Goose Desktop updates its own CLI: update the app." } } : h,
      ),
    };
    render(<HarnessesCard />);
    await waitFor(() => expect(row("goose").textContent).toContain("v1.61.1 available"));
    expect(screen.getByTestId("harness-update-note-goose").textContent).toContain("Goose Desktop updates its own CLI");
    expect(within(row("goose")).queryByRole("button", { name: /Update to/ })).toBeNull();
  });
});
