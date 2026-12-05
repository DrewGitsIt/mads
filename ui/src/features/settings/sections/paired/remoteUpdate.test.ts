import { describe, expect, it } from "vitest";
import type { Envelope } from "../../../../router/types";
import type { RemoteUpdate } from "../../../../router/updateRemote";
import { updateOffer } from "./model";
import {
  canUpdateRemotely,
  confirmCopy,
  foldUpdateEvents,
  inProgress,
  OUTCOME_FRESH_MS,
  progressLine,
  refusalText,
  remoteProgress,
  showUpdateButton,
  type HostEpisode,
  type ProgressInput,
} from "./remoteUpdate";
import { MAC, row } from "./testRouter";

const NOW = Date.parse("2026-12-03T12:00:00Z");
const ev = (seq: number, type: string, payload: object, at = "2026-12-03T11:59:00Z"): Envelope => ({ seq, timestamp: at, type, actor: "update", payload });
const view = (state: RemoteUpdate["state"], over: Partial<RemoteUpdate> = {}): RemoteUpdate => ({ id: "u1", target: "v0.2.0", state, version: 3, ...over });
const input = (over: Partial<ProgressInput>): ProgressInput => ({ target: "v0.2.0", view: null, episode: null, connected: true, now: NOW, ...over });
const ep = (stage: HostEpisode["stage"], over: Partial<HostEpisode> = {}): HostEpisode => ({ target: "v0.2.0", stage, working: 0, at: "2026-12-03T11:59:00Z", ...over });

describe("the Update button", () => {
  const behind = { newest_known: { version: "v0.2.0", checked_at: "2026-12-03T08:00:00" }, behind: ["v0.1.0"] };
  const admin = row({ ...MAC, mads_version: "v0.1.0", remote: { ...MAC.remote, level: "admin", as_of: "2026-12-03T11:00:00Z" } });
  const control = row({ ...MAC, mads_version: "v0.1.0", remote: { ...MAC.remote, level: "control", as_of: "2026-12-03T11:00:00Z" } });

  it("shows with an offer and the admin level there, never otherwise", () => {
    const offer = updateOffer("v0.1.0", behind);
    expect(showUpdateButton(admin, offer)).toBe(true);
    expect(showUpdateButton(control, offer)).toBe(false);
    expect(showUpdateButton(admin, null)).toBe(false);
    expect(showUpdateButton({ ...admin, fingerprint: undefined }, offer)).toBe(false);
    // A device running active work or an unstamped build has no offer (decision 7).
    expect(showUpdateButton(admin, updateOffer("v0.1.0-1-gabc-dirty", behind))).toBe(false);
  });
  it("asks only a device that answers", () => {
    expect(canUpdateRemotely({ ...admin, reachability: "connected" })).toBe(true);
    expect(canUpdateRemotely({ ...admin, reachability: "unreachable" })).toBe(false);
    expect(canUpdateRemotely({ ...control, reachability: "connected" })).toBe(false);
  });
  it("confirms with what will happen", () => {
    expect(confirmCopy("spark", "v0.2.0")).toEqual({
      title: "Update spark to v0.2.0?",
      description: "spark downloads and checks v0.2.0, then installs it when it's idle. Its user can cancel it during the countdown on spark.",
      confirm: "Update to v0.2.0",
    });
  });
});

describe("folding a device's update events", () => {
  it("is null with none", () => expect(foldUpdateEvents([])).toBeNull());
  it("follows one update through its milestones, whatever order they arrive in", () => {
    const evs = [
      ev(5, "update.waiting", { version: "v0.2.0", busy: { turns: 2, pipeline_tasks: 1 } }),
      ev(3, "update.requested", { version: "v0.2.0", by: { device: "FP", name: "mac" } }),
      ev(4, "update.staged", { version: "v0.2.0", by: { device: "FP", name: "mac" } }),
    ];
    expect(foldUpdateEvents(evs.slice(0, 1))).toMatchObject({ target: "v0.2.0", stage: "waiting", working: 3 });
    expect(foldUpdateEvents(evs)).toMatchObject({ target: "v0.2.0", stage: "waiting", working: 3, by: "mac" });
    expect(foldUpdateEvents([...evs, ev(6, "update.switched", { from: "v0.1.0", to: "v0.2.0" })])).toMatchObject({ target: "v0.2.0", stage: "switched", by: "mac" });
    expect(foldUpdateEvents([...evs, ev(6, "update.rolled_back", { from: "v0.1.0", to: "v0.2.0", reason: "data exited" })])).toMatchObject({
      stage: "rolled_back",
      reason: "data exited",
    });
  });
  it("a new request starts a new episode", () => {
    const evs = [
      ev(1, "update.requested", { version: "v0.2.0" }),
      ev(2, "update.rolled_back", { from: "v0.1.0", to: "v0.2.0", reason: "no" }),
      ev(3, "update.requested", { version: "v0.2.0" }),
    ];
    expect(foldUpdateEvents(evs)?.stage).toBe("requested");
    expect(foldUpdateEvents(evs)).not.toHaveProperty("reason", "no");
  });
});

describe("the progress line", () => {
  const rows: [string, ProgressInput, string | null][] = [
    ["nothing to update to", input({ target: "" }), null],
    ["the request is in flight", input({ view: view("checking") }), "Asking spark to update to v0.2.0…"],
    ["downloading, with its percentage", input({ view: view("downloading", { done: 5_242_880, total: 20_971_520 }) }), "spark is downloading v0.2.0: 25% of 20.0 MB"],
    ["downloading, size not known yet", input({ view: view("downloading") }), "spark is downloading v0.2.0…"],
    ["staged", input({ view: view("staged") }), "v0.2.0 is ready on spark."],
    ["asked to switch", input({ view: view("switch_requested") }), "Asked spark to switch to v0.2.0 when it's idle."],
    ["its log says it waits", input({ view: view("switch_requested"), episode: ep("waiting", { working: 2 }) }), "Waiting for spark to be idle (2 working) to switch to v0.2.0."],
    ["waiting with nothing working", input({ episode: ep("waiting") }), "spark will switch to v0.2.0 when it's idle."],
    ["its Router stopped answering after the ask", input({ view: view("switch_requested"), connected: false }), "spark is restarting to v0.2.0…"],
    ["waiting, then gone", input({ episode: ep("waiting", { working: 1 }), connected: false }), "spark is restarting to v0.2.0…"],
    ["switched, by its log", input({ view: view("switch_requested"), episode: ep("switched") }), "spark updated to v0.2.0."],
    ["switched, by its hello version, an event missed", input({ view: view("switch_requested"), version: "v0.2.0" }), "spark updated to v0.2.0."],
    ["rolled back", input({ view: view("switch_requested"), episode: ep("rolled_back", { reason: "data exited" }) }), "spark couldn't switch to v0.2.0 and went back: data exited"],
    ["refused to start the download", input({ view: view("failed", { reason: "sha256 mismatch" }) }), "Couldn't update spark: sha256 mismatch"],
    ["stopped before the ask", input({ view: view("cancelled") }), "Stopped before spark was asked to switch."],
    ["from its log alone after a reload: staged", input({ episode: ep("staged") }), "v0.2.0 is ready on spark."],
    ["from its log alone after a reload: requested", input({ episode: ep("requested") }), "Asking spark to update to v0.2.0…"],
  ];
  it.each(rows)("%s", (_n, inp, want) => {
    expect(progressLine(remoteProgress(inp), "spark")?.text ?? null).toBe(want);
  });

  it("the log outranks the live view for how it ended", () => {
    expect(remoteProgress(input({ view: view("downloading"), episode: ep("switched") })).kind).toBe("updated");
    expect(remoteProgress(input({ view: view("failed", { reason: "x" }), episode: ep("rolled_back") })).kind).toBe("rolled_back");
  });
  it("a hello version alone is not a request of ours", () => {
    expect(remoteProgress(input({ version: "v0.2.0" })).kind).toBe("idle");
  });
  it("an old outcome in the log is history unless this window asked", () => {
    const old = ep("switched", { at: new Date(NOW - OUTCOME_FRESH_MS - 60_000).toISOString() });
    expect(remoteProgress(input({ episode: old })).kind).toBe("idle");
    expect(remoteProgress(input({ episode: old, view: view("switch_requested") })).kind).toBe("updated");
    expect(remoteProgress(input({ episode: ep("switched") })).kind).toBe("updated");
  });
  it("another version's episode isn't this one's", () => {
    expect(remoteProgress(input({ episode: ep("waiting", { target: "v0.1.5" }) })).kind).toBe("idle");
  });
  it("tones and what is still moving", () => {
    const kinds = [view("downloading"), view("staged"), view("switch_requested")].map((v) => inProgress(remoteProgress(input({ view: v }))));
    expect(kinds).toEqual([true, true, true]);
    expect(inProgress(remoteProgress(input({ episode: ep("switched") })))).toBe(false);
    expect(progressLine(remoteProgress(input({ episode: ep("switched") })), "spark")?.tone).toBe("ok");
    expect(progressLine(remoteProgress(input({ episode: ep("rolled_back") })), "spark")?.tone).toBe("bad");
  });
});

describe("refusals", () => {
  it("words each of the host's codes", () => {
    expect(refusalText("dev_build", "", "spark")).toBe("spark runs a development build, which isn't updated this way.");
    expect(refusalText("not_supervised", "", "spark")).toMatch(/^spark can't switch versions: its services weren't started by mads up/);
    expect(refusalText("not_offered", "", "spark")).toContain("spark's own check doesn't offer that release");
    expect(refusalText("update_in_progress", "", "spark")).toBe("Another device is already updating spark.");
    expect(refusalText("not_admin", "", "spark")).toBe("This device may no longer administer spark.");
    expect(refusalText("other", "boom", "spark")).toBe("boom");
  });
});
