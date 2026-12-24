import { describe, expect, it } from "vitest";
import type { Envelope } from "../../../../router/types";
import {
  activityLine,
  hostWord,
  kindOf,
  letsCell,
  levelOf,
  needsConfirm,
  relTime,
  selfUpdateNote,
  selfVersion,
  updateBadge,
  isCustomBuild,
  hostsSessions,
  isViewed,
  noAddress,
  updateOffer,
  versionDetail,
  versionNote,
  shortFingerprint,
  showSessionsWhy,
  statusCell,
} from "./model";
import { DISPLAY, fp, MAC, PHONE, row, SELF, STUDIO } from "./testRouter";

const NOW = new Date().toISOString();

const text = (env: Envelope, rows = [MAC, PHONE, DISPLAY]) =>
  activityLine(env, rows)
    .parts.map((p) => (typeof p === "string" ? p : p.bold))
    .join("");
const env = (type: string, payload: object, actor = "router"): Envelope => ({ seq: 1, timestamp: new Date().toISOString(), type, actor, payload });

describe("paired devices model", () => {
  it("detects a device's kind from its platform, never asks", () => {
    expect(["darwin", "linux", "windows"].map(kindOf)).toEqual(["computer", "computer", "computer"]);
    expect(["ios", "android"].map(kindOf)).toEqual(["phone", "phone"]);
    expect([undefined, "", "plan9"].map(kindOf)).toEqual(["unknown", "unknown", "unknown"]);
  });

  it("names this device by its short word", () => {
    expect(hostWord(SELF)).toBe("pop-os");
    expect(hostWord({ ...SELF, name: "Alexs-MacBook-Air" })).toBe("MacBook-Air");
    expect(hostWord(undefined)).toBe("device");
  });

  it("asks before raising to control or administer, never before lowering", () => {
    expect(needsConfirm("view", "control")).toBe(true);
    expect(needsConfirm("control", "admin")).toBe(true);
    expect(needsConfirm("none", "chat")).toBe(false);
    expect(needsConfirm("admin", "control")).toBe(false);
  });

  describe("Lets this … ", () => {
    it("reads — for a device that doesn't host mads", () => {
      const c = letsCell(PHONE, "pop-os");
      expect(c.text).toBe("—");
      expect(c.tip).toContain("doesn't host mads sessions");
    });
    it("reads — (Not reached yet) for a host never reached", () => {
      const c = letsCell(row({ name: "spark", fingerprint: fp("K"), mesh_url: "http://spark:1" }), "pop-os");
      expect(c).toMatchObject({ text: "—", tip: "Not reached yet." });
    });
    it("reads the host's verb, and its last known one, marked stale, while it's offline", () => {
      expect(letsCell(STUDIO, "pop-os")).toMatchObject({ text: "administer", stale: false });
      expect(letsCell(MAC, "pop-os")).toMatchObject({ text: "not use", level: "none" });
      const off = letsCell({ ...STUDIO, reachability: "unreachable" }, "pop-os");
      expect(off).toMatchObject({ text: "administer", stale: true });
      expect(off.tip).toMatch(/^Last known, as of .*\. This pop-os can't reach mac-studio right now\.$/);
      expect(letsCell({ ...STUDIO, reachability: "no_shared_network" }, "pop-os")).toMatchObject({ stale: true });
    });
  });

  describe("Status", () => {
    it("a host says whether this device reaches it: one word, the path only in the tooltip", () => {
      const conn = statusCell({ ...STUDIO, path: { addr: "100.101.4.7:17380", kind: "overlay", label: "Tailscale", rtt_ms: 38, since: NOW } }, "pop-os");
      expect(conn).toMatchObject({ text: "Connected", dot: "ok" });
      expect(conn.tip).toBe("Connected via Tailscale · 38 ms. It has never used this pop-os.");
      expect(conn.text + conn.tip).not.toContain("100.101");
      expect(statusCell(STUDIO, "pop-os").tip).toBe("Connected · 9 ms. It has never used this pop-os.");
      const off = statusCell({ ...STUDIO, reachability: "unreachable" }, "pop-os");
      expect(off).toMatchObject({ text: "Offline", dot: "bad" });
      expect(off.tip).toBe("mac-studio isn't answering. It may be asleep, or mads isn't running there. Open the row to troubleshoot.");
      const denied = statusCell(MAC, "pop-os");
      // Only granting is the normal state: one plain word, a neutral dot (Q7).
      expect(denied).toMatchObject({ text: "Reachable", dot: "muted" });
      expect(denied.tip).toContain("That's set on Alexs-MacBook-Air.");
      expect(denied.tip).toContain("It has never used this pop-os.");
    });
    it("a host on no network this device is on is Not reachable from this network", () => {
      const c = statusCell({ ...STUDIO, reachability: "no_shared_network" }, "pop-os");
      expect(c).toMatchObject({ text: "Not reachable from this network", dot: "bad" });
      expect(c.tip).toBe("mac-studio uses a network this pop-os isn't on right now. Open the row to see why.");
    });
    it("Tailscale's sign-in: expiring soon while connected, probably signed out once it stops answering", () => {
      const now = new Date("2026-11-23T12:00:00Z");
      const expiring = statusCell(
        { ...STUDIO, diagnosis: "tailscale_key_expiring", remote: { ...STUDIO.remote!, tailscale_key_expiry: "2026-11-28T10:00:00Z" } },
        "pop-os",
        now,
      );
      expect(expiring).toMatchObject({ text: "Connected · Tailscale sign-in expires in 5 days", dot: "warn" });
      expect(expiring.tip).toContain("Turn off key expiry for mac-studio now, while it's reachable.");
      const tomorrow = statusCell({ ...STUDIO, diagnosis: "tailscale_key_expiring", remote: { ...STUDIO.remote!, tailscale_key_expiry: "2026-11-24T10:00:00Z" } }, "pop-os", now);
      expect(tomorrow.text).toBe("Connected · Tailscale sign-in expires tomorrow");
      for (const reachability of ["unreachable", "no_shared_network"] as const) {
        expect(statusCell({ ...STUDIO, reachability, diagnosis: "tailscale_signed_out" }, "pop-os")).toMatchObject({
          text: "Probably signed out of Tailscale",
          dot: "bad",
        });
      }
    });
    it("a phone or a display says when it last used this device", () => {
      const used = statusCell(PHONE, "pop-os");
      expect(used).toMatchObject({ text: "Last used this pop-os 5 min ago", dot: "ok" });
      expect(used.tip).toContain("doesn't host mads, so this pop-os never connects to it");
      expect(statusCell(DISPLAY, "pop-os")).toMatchObject({ text: "Never used this pop-os", dot: "off" });
    });
  });

  it("Show sessions is off limits with a reason only when there's nothing to show", () => {
    expect(showSessionsWhy(PHONE, "pop-os")).toBe("Drews-iPhone doesn't host mads sessions.");
    expect(showSessionsWhy(MAC, "pop-os")).toBe("Alexs-MacBook-Air lets this pop-os not use mads, so there are no sessions to show.");
    expect(showSessionsWhy(STUDIO, "pop-os")).toBe("");
    // Never reached: not known to refuse, so it may be tried.
    expect(showSessionsWhy(row({ name: "spark", fingerprint: fp("K"), mesh_url: "http://spark:1" }), "pop-os")).toBe("");
  });

  it("words the activity log", () => {
    expect(text(env("device.paired", { fingerprint: PHONE.fingerprint, name: "old-name", level: "chat", how: "code" }))).toBe(
      "Drews-iPhone paired with a pairing code; may chat with",
    );
    expect(text(env("device.grant_changed", { fingerprint: MAC.fingerprint, level: "control", previous_level: "admin" }))).toBe(
      "Alexs-MacBook-Air changed from administer to control, by this device",
    );
    expect(
      text(env("device.introduced", { fingerprint: DISPLAY.fingerprint, level: "view" }, `device:Alexs-MacBook-Air/${shortFingerprint(MAC.fingerprint!)}`)),
    ).toBe("kitchen-display introduced by Alexs-MacBook-Air; may view");
    expect(text(env("device.refused", { fingerprint: PHONE.fingerprint, code: "full_trust_chat_refused" }))).toContain(
      "Drews-iPhone sent a message to a Full access session. Refused",
    );
    expect(text(env("device.settings_changed", { require_tailnet: false }, "user"))).toBe(
      "Only accept devices on my tailnet turned off, by this device",
    );
    expect(activityLine(env("device.refused", { code: "no_access" }), []).chip).toEqual({ tone: "bad", label: "Refused" });
  });

  it("says who removed a device: itself (F6 R1), or because it no longer has this one paired (R4)", () => {
    const fpx = { name: "macbook", fingerprint: fp("Q") };
    expect(text(env("device.unpaired", { ...fpx, by: "itself" }))).toBe("macbook removed this device, so it was removed here too");
    expect(text(env("device.unpaired", { ...fpx, by: "reconcile" }))).toBe("macbook removed: it no longer has this device paired");
    expect(text(env("device.unpaired", fpx))).toBe("macbook removed, by this device");
  });

  it("a grant at level \"\" is none, with its limits kept", () => {
    expect(levelOf({ ...MAC, grant: { level: "", ceilings: { full_trust_chat: "refused" } } })).toBe("none");
    expect(levelOf({ ...MAC, grant: undefined })).toBe("none");
  });

  it("reads who changed a setting from its payload, not the store's actor", () => {
    const line = activityLine(
      { seq: 1, timestamp: new Date().toISOString(), type: "device.settings_changed", actor: "settings", payload: { require_tailnet: true, by: "user" } },
      [],
    );
    expect(line.parts.map((p) => (typeof p === "string" ? p : p.bold)).join("")).toBe("Only accept devices on my tailnet turned on, by this device");
  });

  it("says an entry can't be read instead of wording it from missing fields", () => {
    for (const payload of [{ invalid_payload: "{not json" }, "text", null, [1]]) {
      const l = activityLine({ seq: 9, timestamp: new Date().toISOString(), type: "device.paired", actor: "router", payload }, []);
      expect(l.chip).toEqual({ tone: "neutral", label: "Unreadable" });
      expect(l.parts.join("")).toBe("device paired (its details can't be read)");
    }
  });

  it("says times the way the log does", () => {
    const now = new Date("2026-11-19T12:00:00Z");
    expect(relTime("2026-11-19T11:59:30Z", now)).toBe("just now");
    expect(relTime("2026-11-19T11:55:00Z", now)).toBe("5 min ago");
    expect(relTime("2026-11-19T09:00:00Z", now)).toBe("3 h ago");
    expect(relTime("2026-11-17T09:00:00Z", now)).toMatch(/^Nov 1[67]$/);
  });
});

describe("mads version (docs/RELEASES-DESIGN.md R1)", () => {
  const at = (mads_version: string | undefined, version_compare: Parameters<typeof versionNote>[0]["version_compare"]) =>
    row({ ...MAC, mads_version, version_compare });

  it("warns only on a different version", () => {
    expect(versionNote(at("v0.4.1", "different"), "computer")).toMatchObject({ text: "Different mads", tone: "warn" });
    expect(versionNote(at("v0.4.0", "same"), "computer")).toBeNull();
    expect(versionNote(at(undefined, "unknown"), "computer")).toBeNull();
  });

  it("shows a peer's custom build without warning, and not this device's on every row", () => {
    const note = versionNote(at("v0.4.0-2-gabc1234-dirty", "peer_active_work"), "computer");
    expect(note).toMatchObject({ text: "Custom build", tone: "muted" });
    expect(note?.tip).toContain("v0.4.0-2-gabc1234-dirty");
    expect(versionNote(at("v0.4.0", "local_active_work"), "computer")).toBeNull();
  });

  it("tells a clean release from a custom build", () => {
    for (const v of ["v0.1.0", "v0.1.0-rc.9", "0.4.1", "v1.2.3-beta.2.1"]) expect(isCustomBuild(v)).toBe(false);
    for (const v of ["v0.4.0-2-gabc1234-dirty", "v0.1.0-1-gabc1234", "v0.1.0-dirty", "unstamped", "dev"]) expect(isCustomBuild(v)).toBe(true);
    expect(isCustomBuild(undefined)).toBe(false);
  });

  it("the details row is the version, labelled for what it is, and nothing before a hello", () => {
    expect(versionDetail(at("v0.4.0", "same"), null)).toEqual({ label: "mads version", value: "v0.4.0" });
    expect(versionDetail(at("v0.4.1", "different"), null)).toEqual({ label: "mads version", value: "v0.4.1" });
    expect(versionDetail(at("v0.4.0", "local_active_work"), null)).toEqual({ label: "mads version", value: "v0.4.0" });
    expect(versionDetail(at("v0.4.0-2-gabc1234-dirty", "peer_active_work"), null)).toEqual({ label: "Custom build", value: "v0.4.0-2-gabc1234-dirty" });
    expect(versionDetail(at("v0.4.0-2-gabc1234", "different"), null)).toEqual({ label: "Custom build", value: "v0.4.0-2-gabc1234" });
    expect(versionDetail(at("unstamped", "different"), null)).toEqual({ label: "Custom build", value: "unstamped" });
    expect(versionDetail(at(undefined, "unknown"), null)).toEqual({ label: "mads version", value: "Unknown", note: "Too old to report one." });
    expect(versionDetail(at(undefined, undefined), null)).toBeNull();
  });

  it("with an update waiting the row is Update: the versions, and when this device last checked", () => {
    const offer = { target: "v0.4.2", checkedAt: "2026-12-01T08:12:00" };
    expect(versionDetail(at("v0.4.1", "different"), offer)).toEqual({ label: "Update", value: "v0.4.1 → v0.4.2", note: "Last checked: Dec 1, 08:12" });
    expect(versionDetail(at("v0.4.1", "different"), { target: "v0.4.2", checkedAt: "" })).toEqual({ label: "Update", value: "v0.4.1 → v0.4.2" });
  });

  it("this device's own version marks a custom build", () => {
    expect(selfVersion("v0.4.0")).toEqual({ text: "mads v0.4.0", activeWork: false });
    expect(selfVersion("v0.4.0-1-gabc1234-dirty")).toEqual({ text: "mads v0.4.0-1-gabc1234-dirty · custom build", activeWork: true });
    expect(selfVersion(undefined)).toBeNull();
  });
});

describe("update events in the activity log (R6)", () => {
  const dev = "device:mac/ABCD-EFGH";
  it("words what a device asked, and the host's own milestones", () => {
    expect(text({ ...env("update.requested", { version: "v0.2.0", by: { device: "FP", name: "mac" } }), actor: dev })).toBe("mac asked this device to update to v0.2.0");
    expect(activityLine(env("update.requested", { version: "v0.2.0" }, dev), [MAC, PHONE, DISPLAY]).chip).toEqual({ tone: "info", label: "Update" });
    expect(text(env("update.staged", { version: "v0.2.0", by: { device: "FP", name: "mac" } }, "update"))).toBe("mac asked: v0.2.0 is ready on this device");
    expect(text(env("update.staged", { version: "v0.2.0" }, "update"))).toBe("v0.2.0 is ready on this device");
    expect(text(env("update.waiting", { version: "v0.2.0", busy: { turns: 1, pipeline_tasks: 0 } }, "update"))).toBe("v0.2.0 waits for this device to be idle");
    expect(text(env("update.switched", { from: "v0.1.0", to: "v0.2.0" }, "update"))).toBe("this device now runs v0.2.0");
    expect(text(env("update.rolled_back", { from: "v0.1.0", to: "v0.2.0", reason: "data exited" }, "update"))).toBe(
      "v0.2.0 didn't come up, so this device went back to v0.1.0: data exited",
    );
  });
});

describe("update available (docs/RELEASES-DESIGN.md R5)", () => {
  const behind = { newest_known: { version: "v0.2.0", checked_at: "2026-12-01T08:12:00" }, behind: ["v0.1.0", "v0.1.0-rc.1"] };

  it("offers only to a version the Update Service listed as behind", () => {
    expect(updateOffer("v0.1.0", behind)).toEqual({ target: "v0.2.0", checkedAt: "2026-12-01T08:12:00" });
    expect(updateOffer("v0.2.0", behind)).toBeNull();
    // Active work, dev and unstamped builds are never listed, so never offered (decision 7).
    expect(updateOffer("v0.1.0-1-gabc1234-dirty", behind)).toBeNull();
    expect(updateOffer("unstamped", behind)).toBeNull();
    expect(updateOffer(undefined, behind)).toBeNull();
  });

  it("offers nothing before this device has a verified check", () => {
    expect(updateOffer("v0.1.0", undefined)).toBeNull();
    expect(updateOffer("v0.1.0", { newest_known: null, behind: [] })).toBeNull();
  });

  it("words the badge and this device's note from one source", () => {
    const offer = updateOffer("v0.1.0", behind);
    expect(updateBadge(offer, "spark")).toEqual({
      text: "Update available",
      tone: "info",
      tip: "spark runs an older mads than v0.2.0. Last checked Dec 1, 08:12.",
    });
    expect(selfUpdateNote(offer, "pop-os")).toEqual({
      text: "Update available: v0.2.0",
      tip: "This pop-os runs an older mads than v0.2.0. Last checked Dec 1, 08:12. Update it in Settings → About.",
    });
    expect([updateBadge(null, "x"), selfUpdateNote(null, "y")]).toEqual([null, null]);
  });

  it("replaces the different-mads warning when both would show", () => {
    const r = row({ ...MAC, mads_version: "v0.1.0", version_compare: "different" });
    const offer = updateOffer(r.mads_version, behind);
    expect(versionNote(r, "computer", offer)).toBeNull();
    expect(updateBadge(offer, r.name)).toMatchObject({ text: "Update available" });
    // No update to offer (already the newest, or nothing known): the warning stays.
    expect(versionNote(r, "computer", null)).toMatchObject({ text: "Different mads" });
    expect(versionNote(r, "computer")).toMatchObject({ text: "Different mads" });
  });
});

describe("harness actions in the activity log", () => {
  const dev = "device:mac/ABCD-EFGH";
  it("names the device and the agent", () => {
    expect(text(env("harness.update_requested", { harness: "goose", command: "/u/goose update" }, dev))).toBe("mac asked to update goose (/u/goose update)");
    expect(text(env("harness.update_done", { harness: "codex", from_version: "0.172.0", to_version: "0.173.0" }, dev))).toBe(
      "mac updated Codex (ChatGPT) 0.172.0 → 0.173.0",
    );
    expect(text(env("harness.update_done", { harness: "goose", from_version: "1.45.0", to_version: "1.45.0" }, dev))).toBe("mac updated goose: still 1.45.0");
    // The Antigravity CLI's catalog id is its binary, agy.
    expect(text(env("harness.update_done", { harness: "agy", from_version: "1.6.3", to_version: "1.6.4" }, dev))).toBe(
      "mac updated Antigravity (Gemini) 1.6.3 → 1.6.4",
    );
    expect(text(env("harness.update_failed", { harness: "goose", error: "cancelled: This device's access here changed" }, dev))).toBe(
      "mac couldn't update goose: cancelled: This device's access here changed",
    );
    expect(text(env("harness.pin_changed", { harness: "goose", path: "/usr/lib/goose/resources/bin/goose" }, dev))).toBe(
      "mac chose which copy of goose runs: /usr/lib/goose/resources/bin/goose",
    );
    expect(activityLine(env("harness.update_failed", { harness: "goose" }, dev), [MAC]).chip).toEqual({ tone: "bad", label: "Agents" });
  });
});

describe("which devices count as viewed, hosting, or missing an address", () => {
  type Over = Partial<Parameters<typeof row>[0]>;
  const d = (over: Over) => row({ name: "d", ...over });
  const ADDR = "http://d.ts.net:17380";

  it("a device is viewed when this one has its address and hasn't turned the view off", () => {
    const cases: [string, Over, boolean][] = [
      ["address, no choice made", { mesh_url: ADDR }, true],
      ["address, view on", { mesh_url: ADDR, viewed: true }, true],
      ["address, view off", { mesh_url: ADDR, viewed: false }, false],
      ["no address, no choice made", {}, false],
      ["no address, view on", { viewed: true }, false],
      ["an empty address", { mesh_url: "", viewed: true }, false],
    ];
    for (const [name, over, want] of cases) expect(isViewed(d(over)), name).toBe(want);
  });

  it("a device hosts sessions as it says; when silent, unless it's a phone or has no address", () => {
    const cases: [string, Over, boolean][] = [
      ["says yes, though a phone with no address", { remote: { platform: "ios", hosts_sessions: true } }, true],
      ["says no, though a computer with an address", { mesh_url: ADDR, remote: { platform: "linux", hosts_sessions: false } }, false],
      ["silent computer with an address", { mesh_url: ADDR, remote: { platform: "linux" } }, true],
      ["silent computer, no address", { remote: { platform: "linux" } }, false],
      ["silent phone with an address", { mesh_url: ADDR, remote: { platform: "ios" } }, false],
      ["no hello, an address", { mesh_url: ADDR }, true],
      ["no hello, no address", {}, false],
    ];
    for (const [name, over, want] of cases) expect(hostsSessions(d(over)), name).toBe(want);
  });

  it("a host with no address is flagged; a device that hosts nothing, or has an address, is not", () => {
    const cases: [string, Over, boolean][] = [
      ["has an address", { mesh_url: ADDR, remote: { platform: "linux", hosts_sessions: true } }, false],
      ["says it hosts, no address, though a phone", { remote: { platform: "ios", hosts_sessions: true } }, true],
      ["says it hosts nothing, a computer", { remote: { platform: "linux", hosts_sessions: false } }, false],
      ["silent computer", { remote: { platform: "linux" } }, true],
      ["silent phone", { remote: { platform: "ios" } }, false],
      ["no hello at all", {}, false],
    ];
    for (const [name, over, want] of cases) expect(noAddress(d(over)), name).toBe(want);
  });
});

describe("the pairing window in the activity log", () => {
  const at = "2026-12-01T10:00:00.000Z";
  const shift = (ms: number) => new Date(Date.parse(at) + ms).toISOString();
  const line = (payload: object) => text({ ...env("device.discoverable", payload), timestamp: at });

  it("reads as open only while it has an end still ahead", () => {
    expect(line({ until: shift(60_000) })).toMatch(/^Setup opened/);
    expect(line({ until: shift(1) })).toMatch(/^Setup opened/);
  });

  it("reads as closed once it ended, at the very moment included", () => {
    expect(line({ until: shift(0) })).toMatch(/^Setup closed/);
    expect(line({ until: shift(-1) })).toMatch(/^Setup closed/);
    expect(line({ until: shift(-60_000) })).toMatch(/^Setup closed/);
  });

  it("reads as closed when it says so or has no end, whatever the clock", () => {
    expect(line({ closed_at: shift(0), until: shift(60_000) })).toMatch(/^Setup closed/);
    expect(line({ until: undefined })).toMatch(/^Setup closed/);
    expect(line({})).toMatch(/^Setup closed/);
    expect(line({ closed_at: shift(0) })).toMatch(/^Setup closed/);
  });
});

describe("telling a dev build from a clean release", () => {
  it("accepts any number of digits in each part, and a multi-character prerelease", () => {
    for (const v of ["v10.20.30", "v0.10.0", "v0.0.10", "v1.2.3-rc.10", "v1.2.3-beta.2.10"]) expect(isCustomBuild(v), v).toBe(false);
  });

  it("takes a release only when the whole string is one", () => {
    for (const v of ["xv1.2.3", "a 1.2.3", "v1.2.3 ", "v1.2.3+build", "v1.2.3.4", "v1.2", "v1.2.3-"]) expect(isCustomBuild(v), v).toBe(true);
  });
});
