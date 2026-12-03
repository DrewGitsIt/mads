import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { FakeEventSource } from "../../../../router/testFakeEventSource";
import { resetDevicesForTests } from "../../../../router/devices";
import { HarnessesCard } from "../HarnessesCard";
import type { Harness, HarnessInventory } from "../../../../router/types";

const harness = (id: string, name: string, version: string, update: Harness["update"]): Harness => ({
  id,
  display_name: name,
  adapter: id,
  bin: id,
  config_found: true,
  update,
  copies: [
    {
      path: `/home/u/.local/bin/${id}`,
      realpath: `/r/${id}`,
      source: "path",
      size: 1,
      mod_time: "",
      version,
      chosen: true,
    },
  ],
});
const inventory = (...hs: Harness[]): HarnessInventory => ({ scanned_at: "2026-12-03T10:00:00Z", harnesses: hs });

const SELF_INV = inventory(harness("goose", "goose", "1.61.1", { argv: ["/home/u/.local/bin/goose", "update"] }));
let sparkGoose = "1.45.0";
const sparkInv = () =>
  inventory(
    harness("goose", "goose", sparkGoose, { argv: ["/home/u/.local/bin/goose", "update"] }),
    harness("codex", "Codex (ChatGPT)", "0.172.0", { argv: ["/home/u/.local/bin/codex", "update"] }),
  );
const NUC_INV = inventory(harness("goose", "goose", "1.52.0", { argv: ["/home/u/.local/bin/goose", "update"] }));

const OLD = {
  id: "3",
  name: "oldbox",
  fingerprint: "FPOLD",
  reachability: "connected",
  remote: { hosts_sessions: true, level: "admin" },
  created_at: "",
  updated_at: "",
};
const DEVICES = [
  {
    id: "1",
    name: "spark",
    fingerprint: "FPSPARK",
    reachability: "connected",
    remote: { hosts_sessions: true, level: "admin" },
    created_at: "",
    updated_at: "",
  },
  {
    id: "2",
    name: "nuc",
    fingerprint: "FPNUC",
    reachability: "connected",
    remote: { hosts_sessions: true, level: "control" },
    created_at: "",
    updated_at: "",
  },
];

type Call = { method: string; path: string };
let calls: Call[];

beforeEach(() => {
  calls = [];
  sparkGoose = "1.45.0";
  resetDevicesForTests();
  vi.stubGlobal("EventSource", FakeEventSource);
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL | string, init?: RequestInit) => {
      const url = new URL(input.toString(), "http://router");
      const method = init?.method ?? "GET";
      calls.push({ method, path: url.pathname });
      const json = (b: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(b), { status }));
      switch (`${method} ${url.pathname}`) {
        case "GET /devices":
          return json([...DEVICES, OLD]);
        case "GET /devices/self":
          return json({ name: "drew-mbp", platform: "linux", hosts_sessions: true });
        case "GET /harnesses":
          return json(SELF_INV);
        case "GET /events":
          return json([
            {
              seq: 5,
              type: "harness.update_done",
              actor: "device:spark/ABCD-EFGH",
              timestamp: "",
              payload: { harness: "goose", from_version: "1.45.0", to_version: "1.61.1" },
            },
          ]);
        case "GET /harnesses/updates":
          return json({ goose: { version: "1.61.1" }, codex: { version: "0.173.0" } });
        case "GET /peers/spark/harnesses":
          return json(sparkInv());
        case "GET /peers/nuc/harnesses":
          return json(NUC_INV);
        case "GET /sessions":
          return json([
            { id: "s1", provider: "goose", activity: "active", host: { name: "spark", self: false, reachable: true } },
            {
              id: "s2",
              provider: "goose",
              activity: "active",
              host: { name: "drew-mbp", self: true, reachable: true },
            },
          ]);
        case "POST /peers/spark/harnesses/goose/update":
          return json(
            {
              id: "a1",
              version: 1,
              ended: false,
              job: {
                harness: "goose",
                argv: ["/home/u/.local/bin/goose", "update"],
                state: "running",
                started_at: "",
                from_version: "1.45.0",
              },
            },
            202,
          );
        case "GET /peers/spark/harnesses/goose/update":
          sparkGoose = "1.61.1";
          return json({
            id: "a1",
            version: 2,
            ended: true,
            job: {
              harness: "goose",
              argv: [],
              state: "succeeded",
              started_at: "",
              from_version: "1.45.0",
              to_version: "1.61.1",
            },
          });
        case "POST /peers/spark/harnesses/codex/update":
          return json({ code: "busy", error: "an action on this agent is in progress from device pop-os" }, 409);
      }
      return json({ error: "not stubbed" }, 404);
    }),
  );
});

afterEach(() => vi.unstubAllGlobals());

const cell = (key: string) => document.querySelector<HTMLElement>(`[data-cell="${key}"]`)!;

describe("Installed agents across devices", () => {
  it("opens on All devices: agents × devices, counting only what this device may update", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(cell("spark/goose").textContent).toContain("1.45.0"));
    const chips = screen.getByRole("group", { name: "Devices" });
    expect(
      within(chips)
        .getByRole("button", { name: /All devices/ })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    expect(cell("self/goose").dataset.kind).toBe("current");
    expect(cell("spark/goose").dataset.kind).toBe("behind");
    // nuc only lets this device control it: shown, never counted.
    expect(cell("nuc/goose").textContent).toContain("view only");
    expect(cell("nuc/codex").textContent).toBe("—");
    await waitFor(() => expect(screen.getByTestId("update-all").textContent).toBe("Update all (2)"));
    expect(within(chips).getByRole("button", { name: /spark/ }).textContent).toContain("2");
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("confirms the exact list, then runs each on its device and shows the outcome in place", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(screen.getByTestId("update-all").textContent).toBe("Update all (2)"));
    fireEvent.click(screen.getByTestId("update-all"));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("Update 2 agents on 1 device?");
    const plan = within(dialog).getByTestId("update-plan");
    expect(plan.textContent).toContain("goose on spark: 1.45.0 → 1.61.1");
    expect(plan.textContent).toContain("/home/u/.local/bin/codex update");
    await waitFor(() => expect(dialog.textContent).toContain("1 running session uses these agents (1 on spark)"));

    fireEvent.click(within(dialog).getByRole("button", { name: "Update 2" }));
    await waitFor(() => expect(cell("spark/goose").textContent).toContain("1.61.1 ✓"));
    await waitFor(() => expect(cell("spark/codex").textContent).toContain("in progress from device pop-os"));
    expect(screen.getByTestId("grid-summary").textContent).toBe("1 updated · 1 failed");
  });

  it("unticked items don't run", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(screen.getByTestId("update-all").textContent).toBe("Update all (2)"));
    fireEvent.click(screen.getByTestId("update-all"));
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("checkbox", { name: /Codex/ }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Update 1" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/goose/update"))).toBe(true));
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/codex/update"))).toBe(false);
  });

  it("a device chip opens that device's card; a view-only device offers no changes", async () => {
    render(<HarnessesCard />);
    const chips = await screen.findByRole("group", { name: "Devices" });
    fireEvent.click(within(chips).getByRole("button", { name: /nuc/ }));
    await waitFor(() => expect(document.querySelector('[data-harness="goose"]')?.textContent).toContain("v1.52.0"));
    expect(screen.getByText(/nuc lets this device view its agents, not change them/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Update to/ })).toBeNull();

    fireEvent.click(within(chips).getByRole("button", { name: /spark/ }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Update to v1.61.1" })).toBeTruthy());
  });

  it("on this device, names the paired device that updated an agent", async () => {
    render(<HarnessesCard />);
    const chips = await screen.findByRole("group", { name: "Devices" });
    fireEvent.click(within(chips).getByRole("button", { name: "This device" }));
    await waitFor(() =>
      expect(document.querySelector('[data-harness="goose"]')?.textContent).toContain("updated by spark"),
    );
  });

  it("says when a device's mads is too old to report its agents", async () => {
    render(<HarnessesCard />);
    await waitFor(() => expect(screen.getByText("its mads doesn't report agents: update it first")).toBeTruthy());
    await waitFor(() => expect(screen.getByTestId("update-all").textContent).toBe("Update all (2)"));
  });
});
