import { describe, expect, it } from "vitest";
import { wantsSingleInstanceLock } from "./singleInstance";

describe("wantsSingleInstanceLock", () => {
  it("locks the packaged app", () => {
    expect(wantsSingleInstanceLock({ packaged: true, userDataOverride: undefined })).toBe(true);
    expect(wantsSingleInstanceLock({ packaged: true, userDataOverride: "/tmp/x" })).toBe(true);
  });
  it("locks a dev run only when its data directory is its own", () => {
    expect(wantsSingleInstanceLock({ packaged: false, userDataOverride: "/tmp/scratch" })).toBe(true);
    // The shared "mads-ui" directory: a dev run must not be turned away by the installed app, or the reverse.
    expect(wantsSingleInstanceLock({ packaged: false, userDataOverride: undefined })).toBe(false);
    expect(wantsSingleInstanceLock({ packaged: false, userDataOverride: "" })).toBe(false);
  });
});
