import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../../router/fixtures";
import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";
import { describeUpdate, downloadingText, needsPolling, updateIndicator, waitingText, type UpdateViewInput } from "./updateView";

const checkUpToDate: UpdateCheckResult = { current_version: "v0.4.0", latest_version: "v0.4.0", update_available: false };
const checkNewer: UpdateCheckResult = {
  current_version: "v0.4.0",
  latest_version: "v0.5.0",
  update_available: true,
  notes: "Faster startup.",
};

function status(over: Partial<UpdateStatus> = {}): UpdateStatus {
  return { ...structuredClone(fixtureUpdateStatus), current_version: "v0.4.0", supervisor: { present: true, switch: null }, ...over };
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
    expect(v).toMatchObject({ tone: "ok", text: "You’re on the latest release." });
    expect(v.primary).toBeUndefined();
  });

  it("an update found but not downloaded (automatic downloads off): the one button downloads, then updates", () => {
    const v = view({ check: checkNewer });
    expect(v).toMatchObject({ text: "v0.5.0 is available", notes: "Faster startup.", primary: { label: "Update to v0.5.0", action: "update" } });
    expect(v.primary?.disabled).toBeUndefined();
  });

  it("explains a dev build instead of failing, with no button", () => {
    const v = view({
      check: { current_version: "x", update_available: false, dev_build: true, detail: "This is a dev build; updates are for releases." },
    });
    expect(v).toMatchObject({ tone: "muted", text: "This is a dev build; updates are for releases." });
    expect(v.primary).toBeUndefined();
    expect(v.cancel).toBeUndefined();
  });

  it("a check that couldn't run reads as its detail", () => {
    const v = view({ check: { ...checkUpToDate, detail: "could not check for updates: offline" } });
    expect(v).toMatchObject({ tone: "warn", text: "could not check for updates: offline" });
  });

  it("downloading: a progress line with percent and size, and the button there but disabled", () => {
    const v = view({
      check: checkNewer,
      status: status({ stage: { phase: "downloading", version: "v0.5.0", done: 62_000_000, total: 100_000_000 } }),
    });
    expect(v).toMatchObject({
      text: "v0.5.0 is available",
      progress: { done: 62_000_000, total: 100_000_000, text: "Downloading v0.5.0… 62% of 100 MB" },
      notes: "Faster startup.",
      primary: { label: "Update to v0.5.0", action: "update", disabled: true },
    });
  });

  it("the app package's download says so, and an unknown size has no percent", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "downloading", part: "app", version: "v0.5.0", done: 5, total: 20 } }) });
    expect(v.progress?.text).toBe("Downloading the app for v0.5.0… 25% of 1 MB");
    expect(downloadingText({ version: "v0.5.0", done: 0, total: 0 })).toBe("Downloading v0.5.0…");
  });

  it("a failed download names the reason and offers a retry", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "failed", version: "v0.5.0", done: 0, total: 0, detail: "sha256 mismatch" } }) });
    expect(v).toMatchObject({ tone: "bad", text: "Download failed: sha256 mismatch", primary: { label: "Try again", action: "retry_download" } });
  });

  it("downloaded: ready to install, a Downloaded chip, notes, and exactly one primary button", () => {
    const v = view({ check: checkNewer, status: status({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 }, supervisor: { present: true, switch: null } }) });
    expect(v).toMatchObject({
      text: "v0.5.0 is ready to install",
      chip: "Downloaded",
      notes: "Faster startup.",
      primary: { label: "Update to v0.5.0", action: "update" },
    });
    expect(v.cancel).toBeUndefined();
    expect(v.wait).toBeUndefined();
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

  it("after the click: waiting for N sessions, with the live count and a Cancel, and no button", () => {
    const v = view({ status: requested("when_idle") });
    expect(v).toMatchObject({
      text: "v0.5.0 is ready to install",
      wait: { text: "Waiting for 3 sessions to finish…", hint: "mads updates as soon as they're idle." },
      cancel: true,
    });
    expect(v.primary).toBeUndefined();
  });

  it("the count is singular for one, and reads as getting ready once nothing is left", () => {
    expect(view({ status: requested("when_idle", true, { turns: 1, pipeline_tasks: 0 }) }).wait?.text).toBe("Waiting for 1 session to finish…");
    expect(view({ status: requested("when_idle", true, { turns: 0, pipeline_tasks: 0 }) }).wait?.text).toBe("Getting ready to restart…");
    expect(waitingText(2)).toBe("Waiting for 2 sessions to finish…");
  });

  it("another device asked: the card says who, and still lets this device cancel", () => {
    const s = requested("when_idle");
    s.pending_request = { ...s.pending_request!, by: { device: "FP", name: "laptop" } };
    const v = view({ status: s });
    expect(v.text).toBe("laptop is updating this device to v0.5.0.");
    expect(v.cancel).toBe(true);
  });

  it("the countdown before a switch: everything is idle, restarting in a moment, and is polled", () => {
    const counting = status({
      stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
      pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "2026-12-02T00:00:00Z" },
      supervisor: {
        present: true,
        version: "v0.4.0",
        switch: { phase: "countdown", to: "v0.5.0", at: "2026-12-02T00:00:00Z", deadline: "2026-12-02T00:00:07Z", countdown_seconds: 3 },
      },
    });
    const v = view({ status: counting });
    expect(v).toMatchObject({ text: "v0.5.0 is ready to install", wait: { text: "Everything is idle.", hint: "mads restarts in a moment." }, cancel: true });
    expect(v.primary).toBeUndefined();
    expect(needsPolling(counting, false)).toBe(true);
  });

  it("a request from the CLI's --now is already restarting: nothing to cancel", () => {
    expect(view({ status: requested("now") })).toMatchObject({ cancel: false, wait: { text: "Everything is idle." } });
  });

  it("no mads up: says it can't switch here and how to finish, with Cancel for a pending request and no button", () => {
    const v = view({ status: requested("when_idle", false) });
    expect(v.text).toMatch(/can't switch/);
    expect(v.text).toMatch(/weren't started by `mads up`/);
    expect(v.text).toMatch(/open the installed mads app/);
    expect(v.cancel).toBe(true);
    expect(v.primary).toBeUndefined();
  });

  it("staged with no mads up: no button that would do nothing", () => {
    const s = status({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 }, supervisor: { present: false, switch: null } });
    const v = view({ status: s });
    expect(v.text).toMatch(/^v0\.5\.0 is ready, but this mads can't switch to it/);
    expect(v.primary).toBeUndefined();
  });

  it("found but nothing here could switch to it: says why, no button", () => {
    const v = view({ check: checkNewer, status: status({ supervisor: { present: false, switch: null } }) });
    expect(v.text).toMatch(/^v0\.5\.0 is available, but this mads can't switch to it/);
    expect(v.primary).toBeUndefined();
  });

  it("no mads up right after one carried a switch out is a handoff, not a failure", () => {
    const v = view({ status: requested("when_idle", false), sawSupervised: true });
    expect(v).toMatchObject({ tone: "muted", text: "Restarting to v0.5.0…" });
    expect(v.primary).toBeUndefined();
  });

  it("switching, and the Router restarting", () => {
    const s = status({ supervisor: { present: true, switch: { phase: "switching", to: "v0.5.0", at: "" } } });
    expect(view({ status: s })).toMatchObject({ text: "Restarting to v0.5.0…" });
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
    expect(v.text).toBe("v0.6.0 is available");
  });

  it("rolled back is an error with the reason, and a staged release can be tried again", () => {
    const s = status({
      stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
      supervisor: { present: true, switch: { phase: "rolled_back", to: "v0.5.0", from: "v0.4.0", detail: "router never answered /health", at: "" } },
    });
    const v = view({ status: s });
    expect(v.tone).toBe("bad");
    expect(v.text).toContain("went back to v0.4.0");
    expect(v.text).toContain("router never answered /health");
    expect(v.primary).toMatchObject({ label: "Update to v0.5.0", action: "update" });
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
    expect(view({ status: s }).text).toBe("v0.5.0 is available");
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
  const staged = { phase: "staged" as const, version: "v0.5.0", done: 0, total: 0 };
  const checkOf = (over: Partial<UpdateCheckResult>): UpdateCheckResult => ({ current_version: "v0.4.0", update_available: false, ...over });
  const newerCheck = checkOf({ update_available: true, latest_version: "v0.5.0", notes: "x" });
  const known = { version: "v0.5.0", checked_at: "", manifest_url: "u", notes: "n" };

  it.each([
    ["nothing", null, null],
    ["an idle status", status(), null],
    ["a staged update (accent)", status({ stage: staged }), { tone: "pending", hint: "Update v0.5.0 is ready" }],
    [
      "a pending switch (accent)",
      status({ pending_request: { name: "v0.5.0", mode: "when_idle", requested_at: "" } }),
      { tone: "pending", hint: "Update v0.5.0 restarts when idle" },
    ],
    ["the check saying update_available (info)", status({ check: newerCheck }), { tone: "available", hint: "Update v0.5.0 available" }],
    [
      "a saved check newer than this build (info)",
      status({ newest_known: known, newest_newer: true }),
      { tone: "available", hint: "Update v0.5.0 available" },
    ],
    ["a saved check that is not newer", status({ newest_known: known, newest_newer: false }), null],
    ["an older Update Service without newest_newer", status({ newest_known: known }), null],
    ["a check that found nothing newer", status({ check: checkOf({ latest_version: "v0.4.0" }) }), null],
    [
      "staged outranks available",
      status({ check: newerCheck, stage: staged }),
      { tone: "pending", hint: "Update v0.5.0 is ready" },
    ],
    [
      "pending outranks staged and available",
      status({ check: newerCheck, stage: staged, pending_request: { name: "v0.5.0", mode: "now", requested_at: "" } }),
      { tone: "pending", hint: "Update v0.5.0 restarts when idle" },
    ],
    [
      "a download in flight is still available",
      status({ check: newerCheck, stage: { phase: "downloading", version: "v0.5.0", done: 1, total: 4 } }),
      { tone: "available", hint: "Update v0.5.0 available" },
    ],
    ["a dev build never shows itself as behind", status({ check: checkOf({ update_available: true, latest_version: "v0.5.0", dev_build: true }), newest_known: known, newest_newer: false }), null],
    ["a dev build's check, even if a stale flag said newer", status({ check: checkOf({ dev_build: true, latest_version: "v0.5.0" }) }), null],
  ])("%s", (_name, input, want) => {
    expect(updateIndicator(input as UpdateStatus | null)).toEqual(want);
  });

  it("tolerates an answer that isn't a status", () => {
    expect(updateIndicator([] as unknown as UpdateStatus)).toBeNull();
  });
});
