import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../../router/fixtures";
import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";
import { describeUpdate, needsPolling, updateIndicator, type UpdateViewInput } from "./updateView";

const checkUpToDate: UpdateCheckResult = { current_version: "v0.4.0", latest_version: "v0.4.0", update_available: false };
const checkNewer: UpdateCheckResult = {
  current_version: "v0.4.0",
  latest_version: "v0.5.0",
  update_available: true,
  notes: "Faster startup.",
};

function status(over: Partial<UpdateStatus> = {}): UpdateStatus {
  return { ...structuredClone(fixtureUpdateStatus), current_version: "v0.4.0", ...over };
}

function view(over: Partial<UpdateViewInput> = {}) {
  return describeUpdate({ status: status(), check: null, checking: false, restarting: false, ...over });
}

describe("describeUpdate", () => {
  it("asks for a check before one has run", () => {
    expect(view({ status: null }).text).toMatch(/check to see/i);
    expect(view().text).toMatch(/check to see/i);
  });

  it("says it is checking", () => {
    expect(view({ status: null, checking: true }).text).toBe("Checking for updates…");
    expect(view({ checking: true }).text).toBe("Checking for updates…");
  });

  it("up to date", () => {
    const v = view({ check: checkUpToDate });
    expect(v).toMatchObject({ tone: "ok", text: "You’re on the latest release.", actions: [] });
  });

  it("an update is available: version, notes, Download", () => {
    const v = view({ check: checkNewer });
    expect(v).toMatchObject({ text: "Update available v0.5.0", notes: "Faster startup.", actions: ["download"] });
  });

  it("explains a dev build instead of failing", () => {
    const v = view({
      check: { current_version: "x", update_available: false, dev_build: true, detail: "This is a dev build; updates are for releases." },
    });
    expect(v).toMatchObject({ tone: "muted", text: "This is a dev build; updates are for releases.", actions: [] });
  });

  it("a check that couldn't run reads as its detail", () => {
    const v = view({ check: { ...checkUpToDate, detail: "could not check for updates: offline" } });
    expect(v).toMatchObject({ tone: "warn", text: "could not check for updates: offline", actions: [] });
  });

  it("downloading shows progress and no buttons", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "downloading", version: "v0.5.0", done: 5, total: 20 } }) });
    expect(v).toMatchObject({ text: "Downloading v0.5.0…", progress: { done: 5, total: 20 }, actions: [] });
  });

  it("the app package's download says so", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "downloading", part: "app", version: "v0.5.0", done: 5, total: 20 } }) });
    expect(v).toMatchObject({ text: "Downloading the app for v0.5.0…", progress: { done: 5, total: 20 } });
  });

  it("a failed download names the reason and offers a retry", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "failed", version: "v0.5.0", done: 0, total: 0, detail: "sha256 mismatch" } }) });
    expect(v).toMatchObject({ tone: "bad", text: "Download failed: sha256 mismatch", actions: ["download"] });
  });

  it("staged: ready, with Restart when idle and Restart now", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } }) });
    expect(v).toMatchObject({ text: "v0.5.0 is ready.", notes: "Faster startup.", actions: ["restart_when_idle", "restart_now"] });
  });

  const requested = (mode: "when_idle" | "now", present = true, busy = { turns: 2, pipeline_tasks: 1 }) =>
    status({
      stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
      pending_request: { name: "v0.5.0", mode, requested_at: "2026-12-02T00:00:00Z" },
      supervisor: {
        present,
        version: "v0.4.0",
        switch: present ? { phase: "waiting_idle", to: "v0.5.0", busy, at: "2026-12-02T00:00:00Z" } : null,
      },
    });

  it("requested: restarts when idle, with how many are working", () => {
    const v = view({ status: requested("when_idle") });
    expect(v).toMatchObject({ text: "v0.5.0 restarts when idle (3 working)", actions: ["restart_now", "later"] });
  });

  it("requested with nothing working yet to be noticed", () => {
    const v = view({ status: requested("when_idle", true, { turns: 0, pipeline_tasks: 0 }) });
    expect(v.text).toBe("v0.5.0 restarts when idle");
  });

  it("restart now has been asked: no more buttons", () => {
    expect(view({ status: requested("now") })).toMatchObject({ text: "Restarting to v0.5.0…", actions: [] });
  });

  it("no mads up: tells the user to restart by hand", () => {
    const v = view({ status: requested("when_idle", false) });
    expect(v.text).toMatch(/restart mads to finish/i);
    expect(v.text).toMatch(/weren't started by mads up/);
    expect(v.actions).toEqual(["later"]);
  });

  it("no mads up right after one carried a switch out is a handoff, not a failure", () => {
    const v = view({ status: requested("when_idle", false), sawSupervised: true });
    expect(v).toMatchObject({ tone: "muted", text: "Restarting to v0.5.0…", actions: [] });
  });

  it("switching, and the Router restarting", () => {
    const s = status({ supervisor: { present: true, switch: { phase: "switching", to: "v0.5.0", at: "" } } });
    expect(view({ status: s })).toMatchObject({ text: "Restarting to v0.5.0…", actions: [] });
    expect(view({ restarting: true }).text).toMatch(/^Restarting…/);
  });

  it("done: updated to the version now running", () => {
    const s = status({ current_version: "v0.5.0", supervisor: { present: true, switch: { phase: "done", to: "v0.5.0", from: "v0.4.0", at: "" } } });
    expect(view({ status: s })).toMatchObject({ tone: "ok", text: "Updated to v0.5.0." });
  });

  it("done: peers that didn't answer after the switch are a warning, not an error", () => {
    const warnings = ["nas did not answer a hello after the switch (unreachable)", "mac did not answer a hello after the switch (no answer in time)"];
    const s = status({ current_version: "v0.5.0", supervisor: { present: true, switch: { phase: "done", to: "v0.5.0", from: "v0.4.0", at: "", warnings } } });
    expect(view({ status: s })).toMatchObject({
      tone: "warn",
      text: "Updated to v0.5.0. nas did not answer a hello after the switch (unreachable). mac did not answer a hello after the switch (no answer in time).",
    });
  });

  it("an old done doesn't mask a newer update", () => {
    const s = status({ current_version: "v0.5.0", supervisor: { present: true, switch: { phase: "done", to: "v0.5.0", at: "" } } });
    const v = view({ status: s, check: { ...checkNewer, latest_version: "v0.6.0" } });
    expect(v.text).toBe("Update available v0.6.0");
  });

  it("rolled back is an error with the reason", () => {
    const s = status({
      supervisor: { present: true, switch: { phase: "rolled_back", to: "v0.5.0", from: "v0.4.0", detail: "router never answered /health", at: "" } },
    });
    const v = view({ status: s });
    expect(v.tone).toBe("bad");
    expect(v.text).toContain("went back to v0.4.0");
    expect(v.text).toContain("router never answered /health");
  });

  it("failed switch is an error too", () => {
    const s = status({ supervisor: { present: true, switch: { phase: "failed", to: "v0.5.0", detail: "not installed", at: "" } } });
    expect(view({ status: s })).toMatchObject({ tone: "bad", text: "The update to v0.5.0 didn't happen. not installed" });
  });

  it("links to the release when the manifest has a newer app", () => {
    const v = view({ check: { ...checkNewer, app_update_available: true, app_release_url: "https://example.test/r" } });
    expect(v.appNotice).toEqual({ url: "https://example.test/r" });
    expect(view({ check: checkNewer }).appNotice).toBeUndefined();
  });

  it("prefers a fresh check over the status's older one", () => {
    const s = status({ check: checkNewer });
    expect(view({ status: s, check: checkUpToDate }).text).toBe("You’re on the latest release.");
    expect(view({ status: s }).text).toBe("Update available v0.5.0");
  });
});

describe("needsPolling", () => {
  it("is quiet when nothing is in progress", () => {
    expect(needsPolling(null, false)).toBe(false);
    expect(needsPolling(status(), false)).toBe(false);
    expect(needsPolling(status({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } }), false)).toBe(false);
  });

  it("polls during a download, a pending request, a switch, and a restart", () => {
    expect(needsPolling(status({ stage: { phase: "downloading", version: "v", done: 0, total: 1 } }), false)).toBe(true);
    expect(needsPolling(status({ pending_request: { name: "v", mode: "now", requested_at: "" } }), false)).toBe(true);
    expect(needsPolling(status({ supervisor: { present: true, switch: { phase: "switching", to: "v", at: "" } } }), false)).toBe(true);
    expect(needsPolling(status(), true)).toBe(true);
  });

  it("stops after a switch is done or rolled back", () => {
    expect(needsPolling(status({ supervisor: { present: true, switch: { phase: "done", to: "v", at: "" } } }), false)).toBe(false);
    expect(needsPolling(status({ supervisor: { present: true, switch: { phase: "rolled_back", to: "v", at: "" } } }), false)).toBe(false);
  });
});

describe("updateIndicator", () => {
  it("shows for a staged update and a pending switch only", () => {
    expect(updateIndicator(null)).toBeNull();
    expect(updateIndicator(status())).toBeNull();
    expect(updateIndicator(status({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } }))).toBe("Update v0.5.0 is ready");
    expect(updateIndicator(status({ pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "" } }))).toBe(
      "Update v0.5.0 restarts when idle",
    );
  });

  it("tolerates an answer that isn't a status", () => {
    expect(updateIndicator([] as unknown as UpdateStatus)).toBeNull();
  });
});
