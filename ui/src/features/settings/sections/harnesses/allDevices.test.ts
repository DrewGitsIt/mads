import { describe, expect, it } from "vitest";
import type { DeviceRow } from "../../../../router/devices";
import type { Harness, HarnessInventory } from "../../../../router/types";
import { cellOf, gridAgents, gridDevices, runSummary, SELF, updatePlan, type DeviceInventory } from "./allDevices";

const row = (name: string, level: "admin" | "control" | "chat", extra: Partial<DeviceRow> = {}): DeviceRow =>
  ({
    id: name,
    name,
    fingerprint: `FP${name}`,
    reachability: "connected",
    remote: { hosts_sessions: true, level },
    created_at: "",
    updated_at: "",
    ...extra,
  }) as DeviceRow;

const harness = (
  id: string,
  version: string,
  update: Harness["update"] = { argv: [`/b/${id}`, "update"] },
): Harness => ({
  id,
  display_name: id,
  adapter: id,
  bin: id,
  config_found: true,
  update,
  copies: [{ path: `/b/${id}`, realpath: `/b/${id}`, source: "path", size: 1, mod_time: "", version, chosen: true }],
});

const inv = (...hs: Harness[]): DeviceInventory => ({ inv: { scanned_at: "", harnesses: hs } as HarnessInventory });
const LATEST = { goose: { version: "1.61.1" }, codex: { version: "0.173.0" } };

describe("All devices model", () => {
  it("shows this device, then paired hosts that let it control or administer, by name", () => {
    const devs = gridDevices(
      [
        row("spark", "admin"),
        row("nuc", "control"),
        row("phone", "chat"), // can't read agents there
        row("tablet", "admin", { remote: { hosts_sessions: false, level: "admin" } }), // hosts no sessions
        row("pi", "admin", { reachability: "unreachable" }),
      ],
      "drew-mbp",
    );
    expect(devs.map((d) => `${d.key}:${d.level}:${d.online}`)).toEqual([
      "self:self:true",
      "nuc:control:true",
      "pi:admin:false",
      "spark:admin:true",
    ]);
    expect(devs[0].name).toBe("drew-mbp");
  });

  it("counts only what this device may update", () => {
    const devs = gridDevices(
      [row("spark", "admin"), row("nuc", "control"), row("pi", "admin", { reachability: "unreachable" })],
      "me",
    );
    const invs: Record<string, DeviceInventory> = {
      [SELF]: inv(harness("goose", "1.61.1"), harness("codex", "0.173.0", { manual: "ChatGPT app" })),
      spark: inv(harness("goose", "1.45.0"), harness("codex", "0.172.0")),
      nuc: inv(harness("goose", "1.52.0")),
      pi: inv(harness("goose", "1.40.0")),
    };
    const at = (h: string, d: string) =>
      cellOf(
        h,
        devs.find((x) => x.key === d)!,
        invs[d],
        LATEST,
      );
    expect(at("goose", SELF)).toMatchObject({ kind: "current", updatable: false });
    expect(at("goose", "spark")).toMatchObject({ kind: "behind", updatable: true, argv: ["/b/goose", "update"] });
    expect(at("goose", "nuc")).toMatchObject({ kind: "behind", updatable: false, note: "view only" });
    expect(at("goose", "pi")).toMatchObject({ kind: "behind", updatable: false, note: "last known" });
    expect(at("codex", "nuc")).toMatchObject({ kind: "none" });

    const plan = updatePlan(devs, invs, LATEST);
    expect(plan.map((p) => `${p.device.key}/${p.harness} ${p.from}→${p.to}`)).toEqual([
      "spark/goose 1.45.0→1.61.1",
      "spark/codex 0.172.0→0.173.0",
    ]);
    expect(updatePlan(devs, invs, LATEST, "codex")).toHaveLength(1);
    expect(gridAgents(devs, invs).map((a) => a.id)).toEqual(["goose", "codex"]);
  });

  it("a copy that updates itself is shown behind but never counted", () => {
    const devs = gridDevices([row("spark", "admin")], "me");
    const c = cellOf(
      "goose",
      devs[1],
      inv(harness("goose", "1.57.1", { manual: "Goose Desktop updates its own CLI" })),
      LATEST,
    );
    expect(c).toMatchObject({ kind: "behind", updatable: false, note: "Goose Desktop updates its own CLI" });
  });

  it("judges a copy against the newest version its own update can install", () => {
    const [self] = gridDevices([], "me");
    const brew = { argv: ["/opt/homebrew/bin/brew", "upgrade"], track: "homebrew", removes_old: true };
    const latest = { goose: { version: "1.61.1", tracks: { homebrew: { version: "1.60.0" } } } };
    const at = (v: string, l: typeof latest | typeof LATEST = latest) =>
      cellOf("goose", self, inv(harness("goose", v, brew)), l);
    expect(at("1.45.0")).toMatchObject({ kind: "behind", updatable: true, to: "1.60.0", removesOld: true });
    expect(at("1.60.0")).toMatchObject({ kind: "current", updatable: false, note: "newest in Homebrew" });
    // Homebrew's version wasn't read: unknown, not judged against another source.
    expect(at("1.45.0", LATEST)).toMatchObject({ kind: "unknown", updatable: false });
    expect(updatePlan([self], { [SELF]: inv(harness("goose", "1.45.0", brew)) }, latest)[0].to).toBe("1.60.0");
  });

  it("summarises a run", () => {
    expect(
      runSummary({
        a: { job: { harness: "a", argv: [], state: "succeeded", started_at: "", from_version: "1", to_version: "2" } },
        b: { job: { harness: "b", argv: [], state: "failed", started_at: "" } },
        c: { error: "busy" },
        d: { job: { harness: "d", argv: [], state: "running", started_at: "" } },
        e: { job: { harness: "e", argv: [], state: "succeeded", started_at: "", from_version: "1", to_version: "1" } },
      }),
    ).toEqual({ running: 1, updated: 1, failed: 2, same: 1 });
  });
});
