import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus } from "../../router/types";
import { askedBy, describeUpdateBanner, fromUpdateStatus, switchInFlight, type UpdateBannerState } from "./updateBannerState";
import type { AppUpdateState } from "./appUpdateView";

describe("describeUpdateBanner: services only", () => {
  type Want = { tone: string; title: string; description?: string; steps: [string, string, string, string[]][]; dismissible: boolean };
  const rows: [string, UpdateBannerState, Want | null][] = [
    ["none", { kind: "none" }, null],
    ["pending, idle", { kind: "pending", version: "0.5.0", working: 0, supervised: true }, { tone: "warn", title: "Updating mads to v0.5.0", steps: [["Services", "Restarts when idle", "warn", ["restart_now", "later"]]], dismissible: true }],
    ["pending, busy", { kind: "pending", version: "v0.5.0", working: 2, supervised: true }, { tone: "warn", title: "Updating mads to v0.5.0", steps: [["Services", "Restarts when idle (2 working)", "warn", ["restart_now", "later"]]], dismissible: true }],
    ["pending, started from a device", { kind: "pending", version: "v0.5.0", working: 1, supervised: true, by: "laptop" }, { tone: "warn", title: "Updating mads to v0.5.0", description: "Started from laptop.", steps: [["Services", "Restarts when idle (1 working)", "warn", ["restart_now", "later"]]], dismissible: true }],
    ["pending, no mads up", { kind: "pending", version: "v0.5.0", working: 0, supervised: false }, { tone: "warn", title: "Updating mads to v0.5.0", steps: [["Services", "Can't switch here: these services weren't started by mads up. Quit, then open the installed mads app to finish.", "warn", ["later"]]], dismissible: true }],
    ["restarting", { kind: "restarting", version: "v0.5.0" }, { tone: "info", title: "Updating mads to v0.5.0", steps: [["Services", "Restarting…", "info", []]], dismissible: false }],
    ["restarting, unknown target", { kind: "restarting", version: "" }, { tone: "info", title: "Updating mads", steps: [["Services", "Restarting…", "info", []]], dismissible: false }],
    ["switched", { kind: "switched", version: "v0.5.0" }, { tone: "ok", title: "Updated to v0.5.0", steps: [["Services", "Updated. Reloading this window…", "ok", []]], dismissible: false }],
    ["switched, by", { kind: "switched", version: "v0.5.0", by: "laptop" }, { tone: "ok", title: "Updated to v0.5.0", description: "Started from laptop.", steps: [["Services", "Updated. Reloading this window…", "ok", []]], dismissible: false }],
    ["switched, the window couldn't reload", { kind: "switched", version: "v0.5.0", reloadKey: "Ctrl+R" }, { tone: "warn", title: "Updating mads to v0.5.0", steps: [["Services", "Updated. Press Ctrl+R to reload this window.", "warn", []]], dismissible: false }],
    ["switched, version unknown (lazy chunk)", { kind: "switched", version: "" }, { tone: "ok", title: "Updated", steps: [["Services", "Updated. Reloading this window…", "ok", []]], dismissible: false }],
    ["rolled back", { kind: "rolled_back", version: "v0.5.0", reason: "health check failed" }, { tone: "bad", title: "The update to v0.5.0 didn't work", steps: [["Services", "Didn't start, so mads went back to the old version: health check failed.", "bad", []]], dismissible: true }],
    ["rolled back, no reason, by", { kind: "rolled_back", version: "v0.5.0", by: "laptop" }, { tone: "bad", title: "The update to v0.5.0 didn't work", description: "Started from laptop.", steps: [["Services", "Didn't start, so mads went back to the old version.", "bad", []]], dismissible: true }],
    ["confirmed", { kind: "confirmed", version: "v0.5.0" }, { tone: "ok", title: "Updated to v0.5.0", steps: [["Services", "Updated.", "ok", []]], dismissible: false }],
    ["confirmed with What's new", { kind: "confirmed", version: "v0.5.0", whatsNew: true }, { tone: "ok", title: "Updated to v0.5.0", steps: [["Services", "Updated.", "ok", ["whats_new"]]], dismissible: false }],
  ];
  it.each(rows)("%s", (_n, state, want) => {
    const got = describeUpdateBanner(state);
    if (want === null) return expect(got).toBeNull();
    expect(got).toEqual({
      tone: want.tone,
      title: want.title,
      description: want.description,
      steps: want.steps.map(([name, text, tone, actions]) => ({ name, text, tone, actions })),
      dismissible: want.dismissible,
    });
  });
});

describe("describeUpdateBanner: the app is the second step", () => {
  const ready: AppUpdateState = { kind: "ready", version: "v0.2.0", mode: "button", platform: "deb" };
  const auto: AppUpdateState = { kind: "ready", version: "v0.2.0", mode: "auto", platform: "appimage" };
  const relaunch: AppUpdateState = { kind: "relaunch", version: "v0.2.0" };
  const needed: AppUpdateState = { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "button", platform: "deb", releaseUrl: "u" };
  const legacy: AppUpdateState = { kind: "legacy", needed: false, releaseUrl: "u" };
  const legacyNeeded: AppUpdateState = { kind: "legacy", needed: true, releaseUrl: "u" };
  const pending: UpdateBannerState = { kind: "pending", version: "v0.2.0", working: 0, supervised: true };
  const switched: UpdateBannerState = { kind: "switched", version: "v0.2.0", by: "laptop" };
  const names = (v: ReturnType<typeof describeUpdateBanner>) => v?.steps.map((s) => s.name);

  it("services and app are two steps of one banner, services first", () => {
    const v = describeUpdateBanner(switched, relaunch)!;
    expect(names(v)).toEqual(["Services", "App"]);
    expect(v.title).toBe("Updating mads to v0.2.0"); // the app half isn't done yet
    expect(v.tone).toBe("warn");
    expect(v.description).toBe("Started from laptop.");
    expect(v.steps[1]).toEqual({ name: "App", text: "v0.2.0 is installed. Relaunch to finish.", tone: "warn", actions: ["relaunch"] });
    expect(describeUpdateBanner(pending, ready)!.steps[1]).toMatchObject({ name: "App", text: "v0.2.0 is ready to install. Installing asks for your administrator password.", actions: ["install_app"] });
  });
  it("an app that installs itself is a line beside an update under way, and not a banner alone", () => {
    expect(describeUpdateBanner(pending, auto)!.steps[1]).toEqual({ name: "App", text: "Downloaded. It installs once mads has updated.", tone: "info", actions: [] });
    expect(describeUpdateBanner({ kind: "none" }, auto)).toBeNull();
    expect(describeUpdateBanner({ kind: "confirmed", version: "v" }, auto)!.steps.map((s) => s.name)).toEqual(["Services"]);
    expect(describeUpdateBanner({ kind: "none" }, { kind: "available", version: "v" })).toBeNull();
  });
  it("the app alone, when it has something to do", () => {
    // An app the services installed for (no bridge to relaunch with): quit and reopen it.
    expect(describeUpdateBanner({ kind: "none" }, { kind: "reopen", version: "v0.2.0" })).toMatchObject({
      title: "Reopen mads to finish updating the app",
      steps: [{ name: "App", text: "v0.2.0 is installed. Quit and reopen mads to finish.", tone: "warn", actions: [] }],
    });
    expect(describeUpdateBanner({ kind: "none" }, relaunch)).toMatchObject({ title: "Updating the mads app", tone: "warn", dismissible: true });
    expect(describeUpdateBanner({ kind: "none" }, needed)).toMatchObject({ title: "This version of mads needs a newer app", dismissible: false });
    expect(describeUpdateBanner({ kind: "none" }, { kind: "installing", version: "v" })).toMatchObject({ dismissible: false, tone: "info" });
    expect(describeUpdateBanner({ kind: "none" }, { kind: "failed", version: "v", message: "cancelled", releaseUrl: "u" })).toMatchObject({
      tone: "bad",
      steps: [{ name: "App", text: "Didn't install: cancelled", actions: ["release_page"] }],
    });
  });
  it("a shell that can't update itself gets a plain link, not an error", () => {
    // Beside an update under way: a second step with the link.
    const v = describeUpdateBanner(switched, legacy)!;
    expect(v.tone).toBe("warn");
    expect(v.steps[1]).toEqual({ name: "App", text: "A newer app is out. This one can't update itself.", tone: "warn", actions: ["get_app"] });
    // Alone, and not needed, it stays in About.
    expect(describeUpdateBanner({ kind: "none" }, legacy)).toBeNull();
    // Needed: the banner says so, and stays.
    expect(describeUpdateBanner({ kind: "none" }, legacyNeeded)).toMatchObject({ title: "This version of mads needs a newer app", tone: "warn", dismissible: false, steps: [{ actions: ["get_app"] }] });
  });
  it("both steps done reads as done", () => {
    expect(describeUpdateBanner({ kind: "confirmed", version: "v0.2.0" }, { kind: "none" })).toMatchObject({ title: "Updated to v0.2.0", tone: "ok" });
  });
  it("a services switch no longer hides the app: the one banner carries both while restarting", () => {
    expect(names(describeUpdateBanner({ kind: "restarting", version: "v" }, needed))).toEqual(["Services", "App"]);
    expect(describeUpdateBanner({ kind: "restarting", version: "v" }, needed)).toMatchObject({ dismissible: false });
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
    expect(describeUpdateBanner(fromUpdateStatus(s, ctx))).toMatchObject({ description: "Started from mac." });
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

describe("a real switch, as this window sees it (the workstation's rc.8 to rc.9 update)", () => {
  const base = fixtureUpdateStatus;
  const by = { device: "FP-MAC", name: "Drews-MacBook-Air" };
  const status = (over: Partial<UpdateStatus> & { sw?: UpdateStatus["supervisor"]["switch"]; present?: boolean }): UpdateStatus => ({
    ...base,
    ...over,
    supervisor: { present: over.present ?? true, switch: over.sw ?? null },
  });
  const request = { name: "v0.1.0-rc.9", mode: "when_idle" as const, requested_at: "", by };
  const kinds = (steps: { s: UpdateStatus | null; ctx: { restarting: boolean; sawInFlight: boolean; sawSupervised: boolean } }[]) => steps.map(({ s, ctx }) => fromUpdateStatus(s, ctx).kind);

  it("never reads as a failure to start between the old mads up and the new one", () => {
    // The sequence the window polls: requested and waiting; switching; the Router
    // gone (a failed poll); then answering from the new services, whose supervisor
    // hasn't written its state yet; then done.
    let sawInFlight = false;
    let sawSupervised = false;
    const polls: { s: UpdateStatus | null; restarting?: boolean }[] = [
      { s: status({ pending_request: request, sw: { phase: "waiting_idle", to: request.name, at: "", by, busy: { turns: 0, pipeline_tasks: 0 } } }) },
      { s: status({ sw: { phase: "switching", to: request.name, at: "", by } }) },
      { s: status({ sw: { phase: "switching", to: request.name, at: "", by } }), restarting: true },
      // The new services answer; its request is still on disk and no supervisor is alive yet.
      { s: status({ pending_request: request, present: false }) },
      { s: status({ sw: { phase: "done", to: request.name, at: "", by } }) },
    ];
    const seen = polls.map(({ s, restarting }) => {
      if (s && switchInFlight(s)) sawInFlight = true;
      if (s && switchInFlight(s) && s.supervisor.present) sawSupervised = true;
      return fromUpdateStatus(s, { restarting: Boolean(restarting), sawInFlight, sawSupervised });
    });
    expect(seen.map((s) => s.kind)).toEqual(["pending", "restarting", "restarting", "restarting", "none"]);
    // And every one that names a device names the MacBook.
    expect(seen.filter((s) => s.kind !== "none").map((s) => (s as { by?: string }).by)).toEqual(Array(4).fill("Drews-MacBook-Air"));
  });
  it("still says to restart when mads was never started by mads up", () => {
    expect(kinds([{ s: status({ pending_request: request, present: false }), ctx: { restarting: false, sawInFlight: false, sawSupervised: false } }])).toEqual(["pending"]);
    expect(fromUpdateStatus(status({ pending_request: request, present: false }), { restarting: false, sawInFlight: false, sawSupervised: false })).toMatchObject({ supervised: false });
  });
});
