import { describe, expect, it, vi } from "vitest";
import { PresenceReporter, watchWindowActivity, windowIsActive, type ActivityWindow } from "./presenceReporter";

interface Call {
  method: string;
  path: string;
  body?: Record<string, unknown>;
  auth?: string;
}

function setup(opts: { enabled?: boolean; failing?: boolean } = {}) {
  const calls: Call[] = [];
  const state = { enabled: opts.enabled ?? true, failing: opts.failing ?? false, idle: 7, now: 0 };
  const fakeFetch = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    const u = new URL(String(url));
    const method = init?.method ?? "GET";
    calls.push({
      method,
      path: u.pathname,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
      auth: (init?.headers as Record<string, string>)?.Authorization,
    });
    if (state.failing) throw new Error("connection refused");
    if (u.pathname === "/config") {
      return new Response(JSON.stringify(state.enabled ? {} : { notifications_enabled: false }), { status: 200 });
    }
    return new Response(null, { status: 204 });
  });
  let tick: (() => void) | undefined;
  const log = vi.fn();
  const reporter = new PresenceReporter({
    routerUrl: () => "http://router.test",
    token: () => "tok",
    fetch: fakeFetch as unknown as typeof fetch,
    idleSeconds: () => state.idle,
    log,
    now: () => state.now,
    setInterval: (fn) => {
      tick = fn;
      return 1;
    },
    clearInterval: () => {
      tick = undefined;
    },
  });
  const puts = () => calls.filter((c) => c.path === "/presence");
  const flush = () => new Promise((r) => setTimeout(r, 0));
  return { reporter, calls, puts, state, log, flush, tick: () => tick?.() };
}

describe("PresenceReporter", () => {
  it("reports at once on start and on every 10 s tick, with idle time and the token", async () => {
    const t = setup();
    t.reporter.start();
    await t.flush();
    expect(t.puts()).toHaveLength(1);
    expect(t.puts()[0].body).toEqual({ idle_seconds: 7 });
    expect(t.puts()[0].auth).toBe("Bearer tok");
    t.state.idle = 12;
    t.tick();
    await t.flush();
    expect(t.puts()).toHaveLength(2);
    expect(t.puts()[1].body).toEqual({ idle_seconds: 12 });
  });

  it("reports immediately when focus changes, not when it repeats", async () => {
    const t = setup();
    t.reporter.setWindowActive(true);
    await t.flush();
    const before = t.puts().length;
    t.reporter.setFocus({ session: "s1" });
    await t.flush();
    expect(t.puts()).toHaveLength(before + 1);
    expect(t.puts().at(-1)?.body).toEqual({ idle_seconds: 7, focus: { session: "s1" } });
    t.reporter.setFocus({ session: "s1" });
    await t.flush();
    expect(t.puts()).toHaveLength(before + 1);
    t.reporter.setFocus({ session: "s1", peer: "spark" });
    await t.flush();
    expect(t.puts().at(-1)?.body?.focus).toEqual({ peer: "spark", session: "s1" });
  });

  it("counts focus only while a window is focused and visible", async () => {
    const t = setup();
    t.reporter.setFocus({ session: "s1" });
    await t.flush();
    expect(t.puts().at(-1)?.body?.focus).toBeUndefined();
    t.reporter.setWindowActive(true);
    await t.flush();
    expect(t.puts().at(-1)?.body?.focus).toEqual({ session: "s1" });
    t.reporter.setWindowActive(false);
    await t.flush();
    expect(t.puts().at(-1)?.body?.focus).toBeUndefined();
  });

  it("sends off when notifications are switched off, re-reading the config each report", async () => {
    const t = setup({ enabled: false });
    await t.reporter.report();
    expect(t.puts().at(-1)?.body?.off).toBe(true);
    t.state.enabled = true;
    await t.reporter.report();
    expect(t.puts().at(-1)?.body?.off).toBeUndefined();
  });

  it("sends off at once on suspend and a normal report on resume", async () => {
    const t = setup();
    t.reporter.setSuspended(true);
    await t.flush();
    expect(t.puts().at(-1)?.body?.off).toBe(true);
    expect(t.calls.some((c) => c.path === "/config")).toBe(false);
    t.reporter.setSuspended(false);
    await t.flush();
    expect(t.puts().at(-1)?.body?.off).toBeUndefined();
  });

  it("sends one off on quit with a short timeout, and never throws", async () => {
    const t = setup();
    await t.reporter.sendOff();
    expect(t.puts().at(-1)?.body?.off).toBe(true);
    const failing = setup({ failing: true });
    await expect(failing.reporter.sendOff()).resolves.toBeUndefined();
  });

  it("swallows errors and logs at most once a minute", async () => {
    const t = setup({ failing: true });
    await t.reporter.report();
    await t.reporter.report();
    expect(t.log).toHaveBeenCalledTimes(1);
    t.state.now = 61_000;
    await t.reporter.report();
    expect(t.log).toHaveBeenCalledTimes(2);
  });

  it("coalesces changes made during a report into one follow-up", async () => {
    const t = setup();
    t.reporter.setWindowActive(true);
    t.reporter.setFocus({ session: "a" });
    t.reporter.setFocus({ session: "b" });
    await t.flush();
    await t.flush();
    expect(t.puts().at(-1)?.body?.focus).toEqual({ session: "b" });
    expect(t.puts().length).toBeLessThanOrEqual(2);
  });
});

describe("window activity", () => {
  function fakeWindow(s: { focused: boolean; visible: boolean; minimized: boolean }) {
    const listeners: Record<string, () => void> = {};
    const win: ActivityWindow = {
      isFocused: () => s.focused,
      isVisible: () => s.visible,
      isMinimized: () => s.minimized,
      on: (e, l) => {
        listeners[e] = l;
      },
    };
    return { win, listeners };
  }

  it("is active only when focused, visible and not minimized", () => {
    const s = { focused: true, visible: true, minimized: false };
    const { win } = fakeWindow(s);
    expect(windowIsActive(win)).toBe(true);
    s.minimized = true;
    expect(windowIsActive(win)).toBe(false);
    s.minimized = false;
    s.visible = false;
    expect(windowIsActive(win)).toBe(false);
    s.visible = true;
    s.focused = false;
    expect(windowIsActive(win)).toBe(false);
  });

  it("notifies on focus, blur, show, hide, minimize, restore and close", () => {
    const { win, listeners } = fakeWindow({ focused: true, visible: true, minimized: false });
    const onChange = vi.fn();
    watchWindowActivity(win, onChange);
    expect(Object.keys(listeners).sort()).toEqual(["blur", "closed", "focus", "hide", "minimize", "restore", "show"]);
    listeners.blur();
    expect(onChange).toHaveBeenCalledTimes(1);
  });
});
