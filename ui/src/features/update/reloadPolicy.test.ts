import { describe, expect, it } from "vitest";
import { isEditingText, reloadKeyHint, reloadReason, reloadWaitMs, RELOAD_DELAY_MS, servicesChanged, TYPING_QUIET_MS } from "./reloadPolicy";

describe("reloadReason", () => {
  it.each([
    ["version changed", { boot: "v1", current: "v2", preloadError: false }, "version"],
    ["same version", { boot: "v1", current: "v1", preloadError: false }, null],
    ["Router unreachable", { boot: "v1", current: null, preloadError: false }, null],
    ["never booted against a version", { boot: null, current: "v2", preloadError: false }, null],
    ["lazy chunk failed, same version", { boot: "v1", current: "v1", preloadError: true }, "preload"],
    ["lazy chunk failed, Router unreachable", { boot: "v1", current: null, preloadError: true }, "preload"],
  ] as const)("%s", (_n, input, want) => {
    expect(reloadReason(input)).toBe(want);
  });
  it("servicesChanged ignores unknowns", () => {
    expect(servicesChanged("a", "b")).toBe(true);
    expect(servicesChanged("a", "a")).toBe(false);
    expect(servicesChanged(null, "a")).toBe(false);
  });
});

describe("reloadWaitMs", () => {
  const at = 10_000;
  it("waits out the banner delay", () => {
    expect(reloadWaitMs({ now: at, switchedAt: at, lastKeyAt: null, editing: false })).toBe(RELOAD_DELAY_MS);
    expect(reloadWaitMs({ now: at + RELOAD_DELAY_MS, switchedAt: at, lastKeyAt: null, editing: false })).toBe(0);
  });
  it("defers while typing in a text field", () => {
    const now = at + RELOAD_DELAY_MS;
    expect(reloadWaitMs({ now, switchedAt: at, lastKeyAt: now - 500, editing: true })).toBe(TYPING_QUIET_MS - 500);
    expect(reloadWaitMs({ now, switchedAt: at, lastKeyAt: now - TYPING_QUIET_MS, editing: true })).toBe(0);
  });
  it("keystrokes outside a text field don't defer", () => {
    const now = at + RELOAD_DELAY_MS;
    expect(reloadWaitMs({ now, switchedAt: at, lastKeyAt: now - 100, editing: false })).toBe(0);
  });
});

describe("isEditingText", () => {
  it("knows text fields", () => {
    const input = document.createElement("input");
    const box = document.createElement("input");
    box.type = "checkbox";
    const ta = document.createElement("textarea");
    expect(isEditingText(input)).toBe(true);
    expect(isEditingText(ta)).toBe(true);
    expect(isEditingText(box)).toBe(false);
    expect(isEditingText(document.createElement("div"))).toBe(false);
    expect(isEditingText(null)).toBe(false);
  });
});

describe("reloadKeyHint", () => {
  it("names the key per platform", () => {
    expect(reloadKeyHint("MacIntel")).toBe("\u2318R");
    expect(reloadKeyHint("Linux x86_64")).toBe("Ctrl+R");
    expect(reloadKeyHint("Win32")).toBe("Ctrl+R");
  });
});
