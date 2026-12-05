import { describe, expect, it } from "vitest";
import { fixtureUpdateStatus } from "../../../router/fixtures";
import type { UpdateStatus } from "../../../router/types";
import { availableUpdate, changeCount, checkedAgo, NOTES_PREVIEW_LINES, previewNotes, releasePageUrl } from "./updateNotes";

const DEFAULT_URL = "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json";
const lines = (n: number) => Array.from({ length: n }, (_, i) => `- change ${i + 1}`).join("\n");

describe("previewNotes", () => {
  it("shows notes of up to 4 lines whole", () => {
    expect(NOTES_PREVIEW_LINES).toBe(4);
    expect(previewNotes(lines(4))).toEqual({ shown: ["change 1", "change 2", "change 3", "change 4"], rest: [] });
  });

  it("shows the first 4 lines and keeps the rest for + N more", () => {
    const t = previewNotes(lines(9));
    expect(t.shown).toHaveLength(4);
    expect(t.rest).toEqual(["change 5", "change 6", "change 7", "change 8", "change 9"]);
  });

  it("skips blank lines and bare headings, and strips list markers", () => {
    expect(previewNotes("## What changed\n\n- a\n* b\n1. c\n2) d\ntext").shown).toEqual(["a", "b", "c", "d"]);
    expect(previewNotes("## What changed\n\n- a\n* b\n1. c\n2) d\ntext").rest).toEqual(["text"]);
  });
});

describe("changeCount", () => {
  it.each([
    ["bullets", "## Changes\n- a\n- b\n* c\n\nthanks", 3],
    ["numbered", "1. a\n2) b", 2],
    ["plain lines when there are no bullets", "Faster startup.\nFewer crashes.", 2],
    ["headings alone", "# Notes", null],
    ["empty", "", null],
    ["absent", undefined, null],
  ])("%s", (_n, notes, want) => expect(changeCount(notes)).toBe(want));
});

describe("releasePageUrl", () => {
  it.each([
    ["the stable default uses the version as the tag", DEFAULT_URL, "v0.6.0", "https://github.com/DrewGitsIt/mads/releases/tag/v0.6.0"],
    [
      "a release's own manifest names its tag",
      "https://github.com/DrewGitsIt/mads/releases/download/v0.6.0-rc.1/manifest.json",
      "v0.6.0-rc.1",
      "https://github.com/DrewGitsIt/mads/releases/tag/v0.6.0-rc.1",
    ],
    [
      "another repo's release",
      "https://github.com/someone/fork/releases/download/v1.2.3/manifest.json",
      "v1.2.3",
      "https://github.com/someone/fork/releases/tag/v1.2.3",
    ],
    ["a mirror has no page", "https://mirror.example.com/mads/manifest.json", "v0.6.0", null],
    ["a plain-http github look-alike", "http://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json", "v0.6.0", null],
    ["a github URL of another shape", "https://github.com/DrewGitsIt/mads/raw/main/manifest.json", "v0.6.0", null],
    ["no URL", undefined, "v0.6.0", null],
  ])("%s", (_n, url, version, want) => expect(releasePageUrl(url, version)).toBe(want));
});

describe("availableUpdate", () => {
  const base = (over: Partial<UpdateStatus>): UpdateStatus => ({ ...structuredClone(fixtureUpdateStatus), current_version: "v0.5.0", ...over });
  const known = { version: "v0.6.0", checked_at: "", manifest_url: "u", notes: "from the saved check" };

  it("reads the last check's verdict, with its notes", () => {
    const s = base({ check: { current_version: "v0.5.0", latest_version: "v0.6.0", update_available: true, notes: "from the check" } });
    expect(availableUpdate(s)).toEqual({ version: "v0.6.0", notes: "from the check" });
  });

  it("falls back to the saved check's notes for the same version", () => {
    const s = base({ check: { current_version: "v0.5.0", latest_version: "v0.6.0", update_available: true }, newest_known: known });
    expect(availableUpdate(s)).toEqual({ version: "v0.6.0", notes: "from the saved check" });
  });

  it("reads a saved check the service says is newer than this build", () => {
    expect(availableUpdate(base({ newest_known: known, newest_newer: true }))).toEqual({ version: "v0.6.0", notes: "from the saved check" });
  });

  it("is nothing for a dev build, an up-to-date build, or an older service", () => {
    expect(availableUpdate(base({ check: { current_version: "dev", latest_version: "v0.6.0", update_available: false, dev_build: true }, newest_known: known }))).toBeNull();
    expect(availableUpdate(base({ newest_known: known, newest_newer: false }))).toBeNull();
    expect(availableUpdate(base({ newest_known: known }))).toBeNull();
    expect(availableUpdate(null)).toBeNull();
  });
});

describe("checkedAgo", () => {
  const now = Date.parse("2026-12-04T12:00:00Z");
  it.each([
    ["2026-12-04T11:59:40Z", "checked just now"],
    ["2026-12-04T11:15:00Z", "checked 45 min ago"],
    ["2026-12-04T09:00:00Z", "checked 3 h ago"],
    ["2026-12-01T12:00:00Z", "checked 3 days ago"],
    ["", ""],
    ["nonsense", ""],
  ])("%s", (iso, want) => expect(checkedAgo(iso, now)).toBe(want));
});
