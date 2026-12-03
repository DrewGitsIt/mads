import { describe, expect, it } from "vitest";
import type { Envelope } from "../../../router/types";
import { driftMessage, harnessDrift, latestHarnessStart } from "./harnessDrift";

const ready = (seq: number, provider: string, path: string, version?: string): Envelope =>
  ({
    seq,
    type: "session.provisioning",
    payload: { step: "provider_ready", provider, harness_path: path, harness_version: version },
  }) as unknown as Envelope;

const changed = (seq: number, payload: Record<string, unknown>): Envelope =>
  ({ seq, type: "harness.changed", payload }) as unknown as Envelope;

const CODEX = "/home/u/.local/bin/codex";

describe("harness drift", () => {
  it("takes the latest start", () => {
    const start = latestHarnessStart([
      ready(5, "codex", CODEX, "0.171.0"),
      { seq: 6, type: "session.provisioning", payload: { step: "agent_starting" } } as unknown as Envelope,
      ready(9, "codex", CODEX, "0.172.0"),
    ]);
    expect(start).toEqual({ seq: 9, provider: "codex", path: CODEX, version: "0.172.0" });
  });

  it("has nothing to compare when the latest start recorded no harness, even if an earlier one did", () => {
    const start = latestHarnessStart([
      ready(5, "codex", CODEX, "0.172.0"),
      // A restart that couldn't identify its binary.
      { seq: 12, type: "session.provisioning", payload: { step: "provider_ready", provider: "codex" } } as unknown as Envelope,
    ]);
    expect(start).toBeUndefined();
  });

  it("reports an update logged after the start, for this session's provider only", () => {
    const start = latestHarnessStart([ready(10, "codex", CODEX, "0.172.0")]);
    const events = [
      changed(8, { harness: "codex", adapter: "codex", change: "updated", path: CODEX, version: "0.172.0" }), // before the start
      changed(20, { harness: "goose", adapter: "goose", change: "updated", path: "/g", version: "1.57.1" }),
      changed(30, { harness: "codex", adapter: "codex", change: "updated", path: CODEX, version: "0.173.0", prev_version: "0.172.0" }),
    ];
    expect(harnessDrift(start, events)).toEqual({
      change: "updated",
      startedPath: CODEX,
      startedVersion: "0.172.0",
      nowPath: CODEX,
      nowVersion: "0.173.0",
    });
  });

  it("is clear once the change lands back on what the session runs, or after a restart", () => {
    const events = [
      ready(10, "goose", "/a/goose", "1.45.0"),
      changed(20, { adapter: "goose", change: "switched", path: "/b/goose", version: "1.57.1" }),
      changed(30, { adapter: "goose", change: "switched", path: "/a/goose", version: "1.45.0" }),
    ];
    expect(harnessDrift(latestHarnessStart(events), events)).toBeUndefined();

    const restarted = [
      ready(10, "goose", "/a/goose", "1.45.0"),
      changed(20, { adapter: "goose", change: "switched", path: "/b/goose", version: "1.57.1" }),
      ready(25, "goose", "/b/goose", "1.57.1"),
    ];
    expect(harnessDrift(latestHarnessStart(restarted), restarted)).toBeUndefined();
  });

  it("words updates, switches and removals, offering a restart only when one would work", () => {
    const update = driftMessage("Codex (ChatGPT)", { change: "updated", startedPath: CODEX, startedVersion: "0.172.0", nowPath: CODEX, nowVersion: "0.173.0" });
    expect(update.title).toBe("Codex (ChatGPT) was updated to 0.173.0");
    expect(update.description).toContain("started on Codex (ChatGPT) 0.172.0");
    expect(update.canRestart).toBe(true);

    const switched = driftMessage("goose", { change: "switched", startedPath: "/a/goose", startedVersion: "1.45.0", nowPath: "/b/goose", nowVersion: "1.57.1" });
    expect(switched.title).toBe("mads now runs goose 1.57.1");

    const removed = driftMessage("goose", { change: "removed", startedPath: "/a/goose", startedVersion: "1.45.0" });
    expect(removed.canRestart).toBe(false);
    expect(removed.title).toBe("goose was removed from this device");
  });

  it("names the paired device whose update it was", () => {
    const events = [
      ready(10, "goose", "/a/goose", "1.45.0"),
      { seq: 20, type: "harness.changed", payload: { adapter: "goose", change: "updated", path: "/a/goose", version: "1.61.1" } } as unknown as Envelope,
      { seq: 21, type: "harness.update_done", actor: "device:spark/ABCD-EFGH", payload: { harness: "goose", from_version: "1.45.0", to_version: "1.61.1" } } as unknown as Envelope,
    ];
    const d = harnessDrift(latestHarnessStart(events), events);
    expect(d?.by).toBe("spark");
    expect(driftMessage("goose", d!).title).toBe("goose was updated to 1.61.1 by spark");
  });
});
