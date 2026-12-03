import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus } from "../../router/types";
import { askedBy, describeUpdateBanner, fromUpdateStatus, withAppUpdate, type UpdateBannerState } from "./updateBanner";
import type { AppUpdateState } from "./appUpdateView";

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
    ["switched, the window couldn't reload", { kind: "switched", version: "v0.5.0", reloadKey: "Ctrl+R" }, { tone: "warn", title: "Updated to v0.5.0 — press Ctrl+R to finish", description: "This window couldn't reload itself.", actions: [], dismissible: false }],
    ["switched, couldn't reload, macOS and by", { kind: "switched", version: "", by: "laptop", reloadKey: "\u2318R" }, { tone: "warn", title: "Updated — press \u2318R to finish", description: "This window couldn't reload itself. Staged by laptop.", actions: [], dismissible: false }],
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
  it("names the paired device that asked, from the request and the switch state", () => {
    const by = { device: "FP-MAC", name: "mac" };
    expect(askedBy(withStatus({}))).toBeUndefined();
    const s = withStatus({ pending_request: { ...pending, by }, sw: { phase: "waiting_idle", to: "v0.5.0", at: "", by, busy: { turns: 1, pipeline_tasks: 0 } } });
    expect(askedBy(s)).toBe("mac");
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "pending", version: "v0.5.0", working: 1, supervised: true, by: "mac" });
    expect(describeUpdateBanner(fromUpdateStatus(s, ctx))).toMatchObject({ description: "Staged by mac." });
    // The same banner for a local update, without the line.
    expect(describeUpdateBanner(fromUpdateStatus(withStatus({ pending_request: pending }), ctx))).toMatchObject({ description: undefined });
    // Restarting and a rollback keep it (the switch state carries who asked).
    expect(fromUpdateStatus(withStatus({ sw: { phase: "switching", to: "v0.5.0", at: "", by } }), ctx)).toEqual({ kind: "restarting", version: "v0.5.0", by: "mac" });
    expect(fromUpdateStatus(withStatus({ sw: { phase: "rolled_back", to: "v0.5.0", at: "", detail: "no", by } }), { ...ctx, sawInFlight: true })).toEqual({ kind: "rolled_back", version: "v0.5.0", reason: "no", by: "mac" });
  });
  it("a rollback shows only if this window saw the switch under way", () => {
    const s = withStatus({ sw: { phase: "rolled_back", to: "v0.5.0", at: "", detail: "unhealthy" } });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "none" });
    expect(fromUpdateStatus(s, { ...ctx, sawInFlight: true })).toEqual({ kind: "rolled_back", version: "v0.5.0", reason: "unhealthy" });
  });
});

describe("app states in the banner", () => {
  const ready: AppUpdateState = { kind: "ready", version: "v0.2.0", mode: "button", platform: "deb" };
  const auto: AppUpdateState = { kind: "ready", version: "v0.2.0", mode: "auto", platform: "appimage" };
  const relaunch: AppUpdateState = { kind: "relaunch", version: "v0.2.0" };
  const needed: AppUpdateState = { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "button", platform: "deb", releaseUrl: "u" };
  const pending: UpdateBannerState = { kind: "pending", version: "v0.2.0", working: 0, supervised: true };

  it("describes the app states with their own buttons", () => {
    expect(describeUpdateBanner({ kind: "app", app: ready })).toMatchObject({ tone: "warn", actions: ["install_app"], dismissible: true });
    expect(describeUpdateBanner({ kind: "app", app: relaunch })).toMatchObject({ title: "Restart mads to finish updating the app", actions: ["relaunch"] });
    expect(describeUpdateBanner({ kind: "app", app: needed })).toMatchObject({ title: "This version of mads needs a newer app", dismissible: false });
    expect(describeUpdateBanner({ kind: "app", app: { kind: "installing", version: "v" } })).toMatchObject({ dismissible: false, actions: [] });
    // About-only states have no banner.
    expect(describeUpdateBanner({ kind: "app", app: auto })).toBeNull();
    expect(describeUpdateBanner({ kind: "app", app: { kind: "available", version: "v" } })).toBeNull();
  });

  it("a services switch outranks the app's own update; settled services let it through", () => {
    expect(withAppUpdate(pending, relaunch)).toBe(pending);
    expect(withAppUpdate({ kind: "restarting", version: "v" }, relaunch).kind).toBe("restarting");
    expect(withAppUpdate({ kind: "rolled_back", version: "v" }, relaunch).kind).toBe("rolled_back");
    expect(withAppUpdate({ kind: "none" }, relaunch)).toEqual({ kind: "app", app: relaunch });
    expect(withAppUpdate({ kind: "confirmed", version: "v" }, ready)).toEqual({ kind: "app", app: ready });
  });
  it("an app the services can't work without shows over anything but a restart in progress", () => {
    expect(withAppUpdate(pending, needed)).toEqual({ kind: "app", app: needed });
    expect(withAppUpdate({ kind: "restarting", version: "v" }, needed).kind).toBe("restarting");
    expect(withAppUpdate({ kind: "switched", version: "v" }, needed).kind).toBe("switched");
  });
  it("no app state, or one with no banner, leaves the state alone", () => {
    expect(withAppUpdate(pending, { kind: "none" })).toBe(pending);
    expect(withAppUpdate({ kind: "none" }, auto)).toEqual({ kind: "none" });
  });
});
