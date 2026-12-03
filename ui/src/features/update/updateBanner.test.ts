import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus } from "../../router/types";
import { describeUpdateBanner, fromUpdateStatus, type UpdateBannerState } from "./updateBanner";

describe("describeUpdateBanner", () => {
  const rows: [string, UpdateBannerState, { tone: string; title: string; description?: string; actions: string[]; dismissible: boolean } | null][] = [
    ["none", { kind: "none" }, null],
    ["pending, idle", { kind: "pending", version: "0.5.0", working: 0, supervised: true }, { tone: "warn", title: "mads v0.5.0 ready — restarts when idle", actions: ["restart_now", "later"], dismissible: true }],
    ["pending, busy", { kind: "pending", version: "v0.5.0", working: 2, supervised: true }, { tone: "warn", title: "mads v0.5.0 ready — restarts when idle (2 working)", actions: ["restart_now", "later"], dismissible: true }],
    ["pending, staged by a device", { kind: "pending", version: "v0.5.0", working: 1, supervised: true, by: "laptop" }, { tone: "warn", title: "mads v0.5.0 ready — restarts when idle (1 working)", description: "Staged by laptop.", actions: ["restart_now", "later"], dismissible: true }],
    ["pending, no mads up", { kind: "pending", version: "v0.5.0", working: 0, supervised: false }, { tone: "warn", title: "mads v0.5.0 ready", description: "Restart mads to finish (its services weren't started by mads up).", actions: ["later"], dismissible: true }],
    ["restarting", { kind: "restarting", version: "v0.5.0" }, { tone: "info", title: "Updating mads to v0.5.0…", actions: [], dismissible: false }],
    ["restarting, unknown target", { kind: "restarting", version: "" }, { tone: "info", title: "Updating mads…", actions: [], dismissible: false }],
    ["switched", { kind: "switched", version: "v0.5.0" }, { tone: "ok", title: "Updated to v0.5.0 — reloading", actions: [], dismissible: false }],
    ["switched, by", { kind: "switched", version: "v0.5.0", by: "laptop" }, { tone: "ok", title: "Updated to v0.5.0 — reloading", description: "Staged by laptop.", actions: [], dismissible: false }],
    ["switched, version unknown (lazy chunk)", { kind: "switched", version: "" }, { tone: "ok", title: "Updated — reloading", actions: [], dismissible: false }],
    ["rolled back", { kind: "rolled_back", version: "v0.5.0", reason: "health check failed" }, { tone: "bad", title: "Update to v0.5.0 failed and was rolled back: health check failed", actions: [], dismissible: true }],
    ["rolled back, no reason", { kind: "rolled_back", version: "v0.5.0" }, { tone: "bad", title: "Update to v0.5.0 failed and was rolled back", actions: [], dismissible: true }],
    ["confirmed", { kind: "confirmed", version: "v0.5.0" }, { tone: "ok", title: "Updated to v0.5.0", actions: [], dismissible: false }],
  ];
  it.each(rows)("%s", (_n, state, want) => {
    const got = describeUpdateBanner(state);
    if (want === null) expect(got).toBeNull();
    else expect(got).toEqual({ description: undefined, ...want });
  });
});

describe("fromUpdateStatus", () => {
  const base = fixtureUpdateStatus;
  const withStatus = (over: Partial<UpdateStatus> & { sw?: UpdateStatus["supervisor"]["switch"]; present?: boolean }): UpdateStatus => ({
    ...base,
    ...over,
    supervisor: { present: over.present ?? true, switch: over.sw ?? null },
  });
  const pending = { name: "v0.5.0", mode: "when_idle" as const, requested_at: "" };
  const ctx = { restarting: false, sawInFlight: false };

  it("nothing to say", () => {
    expect(fromUpdateStatus(null, ctx)).toEqual({ kind: "none" });
    expect(fromUpdateStatus(withStatus({}), ctx)).toEqual({ kind: "none" });
  });
  it("the Router stopped answering mid-switch", () => {
    expect(fromUpdateStatus(null, { ...ctx, restarting: true }).kind).toBe("restarting");
    expect(fromUpdateStatus(withStatus({ pending_request: pending }), { ...ctx, restarting: true })).toEqual({ kind: "restarting", version: "v0.5.0" });
  });
  it("pending, with the working count", () => {
    const s = withStatus({ pending_request: pending, sw: { phase: "waiting_idle", to: "v0.5.0", at: "", busy: { turns: 1, pipeline_tasks: 2 } } });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "pending", version: "v0.5.0", working: 3, supervised: true });
  });
  it("pending without mads up is unsupervised", () => {
    expect(fromUpdateStatus(withStatus({ pending_request: pending, present: false }), ctx)).toMatchObject({ kind: "pending", supervised: false });
  });
  it("a now request and a switching phase are restarting", () => {
    expect(fromUpdateStatus(withStatus({ pending_request: { ...pending, mode: "now" } }), ctx).kind).toBe("restarting");
    expect(fromUpdateStatus(withStatus({ sw: { phase: "switching", to: "v0.5.0", at: "" } }), ctx)).toEqual({ kind: "restarting", version: "v0.5.0" });
  });
  it("a rollback shows only if this window saw the switch under way", () => {
    const s = withStatus({ sw: { phase: "rolled_back", to: "v0.5.0", at: "", detail: "unhealthy" } });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "none" });
    expect(fromUpdateStatus(s, { ...ctx, sawInFlight: true })).toEqual({ kind: "rolled_back", version: "v0.5.0", reason: "unhealthy" });
  });
});
