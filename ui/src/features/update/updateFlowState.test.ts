import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus, UpdateSwitchState } from "../../router/types";
import { askedBy, countdownLeft, fromUpdateStatus, OUTCOME_FRESH_MS, requestKey, switchInFlight, updateOutcome } from "./updateFlowState";

const BY = { device: "FP-LAPTOP", name: "laptop" };
const NOW = Date.parse("2026-12-05T12:00:00Z");

function status(over: Partial<UpdateStatus> = {}, sw: UpdateSwitchState | null = null): UpdateStatus {
  return {
    ...structuredClone(fixtureUpdateStatus),
    current_version: "v0.4.0",
    stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
    supervisor: { present: true, switch: sw },
    ...over,
  };
}
const request = (mode: "when_idle" | "now" = "when_idle", by?: typeof BY) => ({ name: "v0.5.0", mode, requested_at: "2026-12-05T11:59:00Z", by });
const ctx = { restarting: false };

describe("fromUpdateStatus", () => {
  it("nothing going on", () => {
    expect(fromUpdateStatus(null, ctx)).toEqual({ kind: "none" });
    expect(fromUpdateStatus(status(), ctx)).toEqual({ kind: "none" });
  });

  it("waiting for work to finish, with how much is left (the switch's count outranks the status's)", () => {
    const s = status({ pending_request: request(), busy: { turns: 9, pipeline_tasks: 9 } }, { phase: "waiting_idle", to: "v0.5.0", at: "", busy: { turns: 2, pipeline_tasks: 1 } });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "waiting", version: "v0.5.0", working: 3, by: undefined });
  });

  it("the countdown carries its deadline and length", () => {
    const s = status({ pending_request: request() }, { phase: "countdown", to: "v0.5.0", at: "", deadline: "2026-12-05T12:00:03Z", countdown_seconds: 3 });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "countdown", version: "v0.5.0", deadline: Date.parse("2026-12-05T12:00:03Z"), seconds: 3, by: undefined });
  });

  it("a countdown without a length reads as 3 seconds; one without a deadline has none to read", () => {
    const s = status({ pending_request: request() }, { phase: "countdown", to: "v0.5.0", at: "" });
    const f = fromUpdateStatus(s, ctx);
    expect(f).toMatchObject({ kind: "countdown", seconds: 3 });
    expect(Number.isNaN((f as { deadline: number }).deadline)).toBe(true);
  });

  it("a remote request names the device that asked, through waiting and the countdown", () => {
    const waiting = status({ pending_request: request("when_idle", BY) }, { phase: "waiting_idle", to: "v0.5.0", at: "", by: BY });
    expect(fromUpdateStatus(waiting, ctx)).toMatchObject({ kind: "waiting", by: "laptop" });
    const counting = status({ pending_request: request("when_idle", BY) }, { phase: "countdown", to: "v0.5.0", at: "", by: BY, deadline: "2026-12-05T12:00:03Z" });
    expect(fromUpdateStatus(counting, ctx)).toMatchObject({ kind: "countdown", by: "laptop" });
    expect(askedBy(counting)).toBe("laptop");
  });

  it("switching, the Router going away, and a --now request are restarting", () => {
    expect(fromUpdateStatus(status({}, { phase: "switching", to: "v0.5.0", at: "" }), ctx)).toMatchObject({ kind: "restarting", version: "v0.5.0" });
    expect(fromUpdateStatus(status(), { restarting: true })).toMatchObject({ kind: "restarting" });
    expect(fromUpdateStatus(null, { restarting: true })).toEqual({ kind: "restarting", version: "" });
    expect(fromUpdateStatus(status({ pending_request: request("now") }), ctx)).toMatchObject({ kind: "restarting" });
  });

  it("a supervisor that is missing right after one carried a switch out is restarting, not a failure", () => {
    const s = status({ pending_request: request(), supervisor: { present: false, switch: null } });
    expect(fromUpdateStatus(s, { restarting: false, sawSupervised: true })).toMatchObject({ kind: "restarting", version: "v0.5.0" });
    expect(fromUpdateStatus(s, ctx)).toEqual({ kind: "none" }); // never supervised: About says it can't switch
  });

  it("a finished switch is nothing in flight", () => {
    expect(fromUpdateStatus(status({}, { phase: "done", to: "v0.5.0", at: "" }), ctx)).toEqual({ kind: "none" });
    expect(fromUpdateStatus(status({}, { phase: "rolled_back", to: "v0.5.0", at: "" }), ctx)).toEqual({ kind: "none" });
  });
});

describe("countdownLeft", () => {
  const deadline = NOW + 3000;
  it.each([
    [NOW, 3],
    [NOW + 500, 3],
    [NOW + 1000, 2],
    [NOW + 2100, 1],
    [NOW + 3000, 0],
    [NOW + 9000, 0],
  ])("at +%i ms it reads %i", (at, want) => expect(countdownLeft(deadline, 3, at)).toBe(want));

  it("never reads more than it started with (a clock that disagrees), and an unreadable deadline reads in full", () => {
    expect(countdownLeft(NOW + 60_000, 3, NOW)).toBe(3);
    expect(countdownLeft(NaN, 3, NOW)).toBe(3);
  });
});

describe("switchInFlight and requestKey", () => {
  it("is in flight while pending or switching, not once finished", () => {
    expect(switchInFlight(status())).toBe(false);
    expect(switchInFlight(status({ pending_request: request() }))).toBe(true);
    expect(switchInFlight(status({}, { phase: "countdown", to: "v", at: "" }))).toBe(true);
    expect(switchInFlight(status({}, { phase: "done", to: "v", at: "" }))).toBe(false);
  });

  it("names a request by its version and when it was asked, so a dismissal is for that one", () => {
    expect(requestKey(status({ pending_request: request() }))).toBe("v0.5.0@2026-12-05T11:59:00Z");
    expect(requestKey(status({ pending_request: { ...request(), requested_at: "later" } }))).not.toBe(requestKey(status({ pending_request: request() })));
  });
});

describe("updateOutcome", () => {
  const at = "2026-12-05T11:59:50Z";
  const known = { version: "v0.5.0", checked_at: at, manifest_url: "u", notes: "- a" };

  it("confirms an update that is now running, with What's new when the notes are known", () => {
    const done = status({ current_version: "v0.5.0", newest_known: known }, { phase: "done", to: "v0.5.0", from: "v0.4.0", at });
    expect(updateOutcome(done, NOW)).toEqual({ kind: "confirmed", key: `done/v0.5.0/${at}`, version: "v0.5.0", from: "v0.4.0", whatsNew: true });
    expect(updateOutcome({ ...done, newest_known: undefined }, NOW)?.whatsNew).toBe(false);
  });

  it("says nothing for a done that isn't the running version", () => {
    expect(updateOutcome(status({ current_version: "v0.6.0" }, { phase: "done", to: "v0.5.0", at }), NOW)).toBeNull();
  });

  it("a rollback names the version tried, the one mads is on, and why", () => {
    const rolled = status({}, { phase: "rolled_back", to: "v0.5.0", from: "v0.4.0", detail: "never healthy", at });
    expect(updateOutcome(rolled, NOW)).toMatchObject({ kind: "rolled_back", version: "v0.5.0", from: "v0.4.0", detail: "never healthy" });
    expect(updateOutcome(status({}, { phase: "failed", to: "v0.5.0", at }), NOW)).toMatchObject({ kind: "rolled_back", from: "v0.4.0" });
  });

  it("is history after half an hour (About still has it); an unreadable time counts as recent", () => {
    const old = new Date(NOW - OUTCOME_FRESH_MS - 1000).toISOString();
    expect(updateOutcome(status({ current_version: "v0.5.0" }, { phase: "done", to: "v0.5.0", at: old }), NOW)).toBeNull();
    expect(updateOutcome(status({ current_version: "v0.5.0" }, { phase: "done", to: "v0.5.0", at: "" }), NOW)).not.toBeNull();
  });

  it("nothing for a switch still under way, or none at all", () => {
    expect(updateOutcome(status({}, { phase: "waiting_idle", to: "v0.5.0", at }), NOW)).toBeNull();
    expect(updateOutcome(status(), NOW)).toBeNull();
    expect(updateOutcome(null, NOW)).toBeNull();
  });
});
