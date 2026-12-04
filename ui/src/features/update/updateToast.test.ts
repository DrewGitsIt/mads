import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateStatus } from "../../router/types";
import { availableTitle, toastedUpdate, whatsNewOffered } from "./updateToast";

const status = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  ...structuredClone(fixtureUpdateStatus),
  current_version: "v0.5.0",
  check: { current_version: "v0.5.0", latest_version: "v0.6.0", update_available: true, notes: "- a\n- b\n- c" },
  ...over,
});

describe("toastedUpdate", () => {
  it("offers an available update that wasn't dismissed", () => {
    expect(toastedUpdate(status(), null)).toMatchObject({ version: "v0.6.0" });
    expect(toastedUpdate(status(), "v0.5.9")).toMatchObject({ version: "v0.6.0" });
  });

  it("never offers a dismissed version again, and a newer one re-arms", () => {
    expect(toastedUpdate(status(), "v0.6.0")).toBeNull();
    const newer = status({ check: { current_version: "v0.5.0", latest_version: "v0.7.0", update_available: true } });
    expect(toastedUpdate(newer, "v0.6.0")).toMatchObject({ version: "v0.7.0" });
  });

  it("stays quiet once downloaded or pending (the dot says it)", () => {
    expect(toastedUpdate(status({ stage: { phase: "staged", version: "v0.6.0", done: 0, total: 0 } }), null)).toBeNull();
    expect(toastedUpdate(status({ pending_request: { name: "v0.6.0", mode: "now", requested_at: "" } }), null)).toBeNull();
  });

  it("stays quiet for a dev build and for nothing", () => {
    const dev = status({ check: { current_version: "dev", latest_version: "v0.6.0", update_available: false, dev_build: true } });
    expect(toastedUpdate(dev, null)).toBeNull();
    expect(toastedUpdate(null, null)).toBeNull();
  });
});

describe("availableTitle", () => {
  it("counts the changes", () => {
    expect(availableTitle("v0.6.0", "- a\n- b\n- c")).toBe("mads v0.6.0 is available · 3 changes");
    expect(availableTitle("0.6.0", "- a")).toBe("mads v0.6.0 is available · 1 change");
    expect(availableTitle("v0.6.0", "")).toBe("mads v0.6.0 is available");
  });
});

describe("whatsNewOffered", () => {
  const known = { version: "v0.6.0", checked_at: "", manifest_url: "u", notes: "- a" };
  it("is offered once per version, when the saved check has notes for it", () => {
    expect(whatsNewOffered("v0.6.0", status({ newest_known: known }), null)).toBe(true);
    expect(whatsNewOffered("0.6.0", status({ newest_known: known }), null)).toBe(true);
    expect(whatsNewOffered("v0.6.0", status({ newest_known: known }), "v0.6.0")).toBe(false);
    expect(whatsNewOffered("v0.6.0", status({ newest_known: known }), "v0.5.0")).toBe(true);
  });
  it("is not offered without notes for that version", () => {
    expect(whatsNewOffered("v0.6.0", status(), null)).toBe(false);
    expect(whatsNewOffered("v0.6.0", status({ newest_known: { ...known, notes: " " } }), null)).toBe(false);
    expect(whatsNewOffered("v0.7.0", status({ newest_known: known }), null)).toBe(false);
    expect(whatsNewOffered("", status({ newest_known: known }), null)).toBe(false);
  });
});
