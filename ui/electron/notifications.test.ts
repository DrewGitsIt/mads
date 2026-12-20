import { describe, expect, it, vi } from "vitest";
import {
  NotificationController,
  SessionOpener,
  SseParser,
  type NotificationFrame,
  type NotificationLike,
} from "./notifications";

class FakeNotification implements NotificationLike {
  shown = 0;
  closed = 0;
  click: (() => void) | undefined;
  constructor(readonly options: { title: string; body: string; silent: boolean }) {}
  show() {
    this.shown++;
  }
  close() {
    this.closed++;
  }
  on(_e: "click", l: () => void) {
    this.click = l;
  }
}

function show(id: string, extra: Partial<Extract<NotificationFrame, { type: "show" }>> = {}): NotificationFrame {
  return { type: "show", id, session_id: `ses_${id}`, kind: "done", title: `t-${id}`, body: "Done · your turn", at: "", host: "mac", ...extra };
}

function setup(supported = true, enabled?: () => boolean) {
  const made: FakeNotification[] = [];
  const openSession = vi.fn();
  const c = new NotificationController({
    enabled,
    routerUrl: () => "http://router.test",
    token: () => "tok",
    fetch: vi.fn() as unknown as typeof fetch,
    isSupported: () => supported,
    create: (o) => {
      const n = new FakeNotification(o);
      made.push(n);
      return n;
    },
    openSession,
    log: vi.fn(),
  });
  return { c, made, openSession };
}

describe("NotificationController frames", () => {
  it("shows once per id, not silent, and doesn't re-buzz a repeat", () => {
    const { c, made } = setup();
    c.handle(show("a"));
    c.handle(show("a"));
    expect(made).toHaveLength(1);
    expect(made[0].shown).toBe(1);
    expect(made[0].options).toEqual({ title: "t-a", body: "Done · your turn", silent: false });
  });

  it("shows nothing while this device's switch is off", () => {
    let on = false;
    const { c, made } = setup(true, () => on);
    c.handle(show("a"));
    expect(made).toHaveLength(0);
    on = true;
    c.handle(show("b"));
    expect(made).toHaveLength(1);
  });

  it("names the device in the title only for a remote session", () => {
    const { c, made } = setup();
    c.handle(show("a", { remote: true, host: "spark" }));
    c.handle(show("b"));
    expect(made[0].options.title).toBe("t-a · spark");
    expect(made[1].options.title).toBe("t-b");
  });

  it("closes and forgets on clear, so a later show appears again", () => {
    const { c, made } = setup();
    c.handle(show("a"));
    c.handle({ type: "clear", id: "a", session_id: "ses_a" });
    expect(made[0].closed).toBe(1);
    expect(c.shownIds).toEqual([]);
    c.handle({ type: "clear", id: "zzz", session_id: "x" });
    c.handle(show("a"));
    expect(made).toHaveLength(2);
  });

  it("click asks to open the notification's session", () => {
    const { c, made, openSession } = setup();
    c.handle(show("a"));
    made[0].click?.();
    expect(openSession).toHaveBeenCalledWith("ses_a");
  });
});

describe("NotificationController stream", () => {
  function streamOf(chunks: string[]): Response {
    const enc = new TextEncoder();
    return new Response(
      new ReadableStream({
        start(ctl) {
          for (const c of chunks) ctl.enqueue(enc.encode(c));
          ctl.close();
        },
      }),
      { status: 200 },
    );
  }
  const sse = (f: NotificationFrame) => `data: ${JSON.stringify(f)}\n\n`;

  it("reconciles after synced: closes what the replay didn't repeat, keeps what it did", async () => {
    const made: FakeNotification[] = [];
    const responses = [
      () => streamOf([sse(show("a")), ": keepalive\n\n", sse(show("b")), sse({ type: "synced" })]),
      () => streamOf([sse(show("b")), sse(show("c")), sse({ type: "synced" })]),
    ];
    const urls: string[] = [];
    const headers: unknown[] = [];
    let calls = 0;
    let done: () => void;
    const finished = new Promise<void>((r) => (done = r));
    const c: NotificationController = new NotificationController({
      routerUrl: () => "http://router.test",
      token: () => "tok",
      fetch: (async (url: string, init: RequestInit) => {
        urls.push(url);
        headers.push(init.headers);
        const make = responses[calls++];
        if (!make) {
          done();
          return new Promise(() => {}) as never; // third connection never answers
        }
        return make();
      }) as unknown as typeof fetch,
      isSupported: () => true,
      create: (o) => {
        const n = new FakeNotification(o);
        made.push(n);
        return n;
      },
      openSession: vi.fn(),
      log: vi.fn(),
      sleep: async () => {},
    });
    c.start();
    await finished;
    c.stop();
    expect(urls[0]).toBe("http://router.test/notifications/stream");
    expect(headers[0]).toMatchObject({ Authorization: "Bearer tok" });
    expect(made.map((n) => n.options.title)).toEqual(["t-a", "t-b", "t-c"]); // b not shown twice
    expect(made[0].closed).toBe(1); // a: gone on the host
    expect(made[1].closed).toBe(1); // closed by stop(), not by the sync
  });

  it("does nothing where notifications aren't supported", () => {
    const { c } = setup(false);
    const f = vi.spyOn(globalThis, "fetch");
    c.start();
    expect(f).not.toHaveBeenCalled();
    f.mockRestore();
  });
});

describe("SseParser", () => {
  it("joins chunks, skips comments, handles CRLF", () => {
    const p = new SseParser();
    expect(p.push('data: {"a"')).toEqual([]);
    expect(p.push(":1}\n\n: ping\n\ndata: x\r\n\r\n")).toEqual(['{"a":1}', "x"]);
  });
});

describe("SessionOpener", () => {
  it("sends the id to a loaded window after focusing it", () => {
    const order: string[] = [];
    const send = vi.fn(() => order.push("send"));
    const o = new SessionOpener({
      window: () => ({ isLoading: () => false, send }),
      focusWindow: () => order.push("focus"),
    });
    o.open("ses_1");
    expect(order).toEqual(["focus", "send"]);
    expect(send).toHaveBeenCalledWith("notifications:open-session", "ses_1");
    expect(o.takePending()).toBeNull();
  });

  it("holds the id for a page that isn't ready, handing it out once", () => {
    const send = vi.fn();
    const o = new SessionOpener({ window: () => undefined, focusWindow: vi.fn() });
    o.open("ses_1");
    expect(o.takePending()).toBe("ses_1");
    expect(o.takePending()).toBeNull();
    const loading = new SessionOpener({ window: () => ({ isLoading: () => true, send }), focusWindow: vi.fn() });
    loading.open("ses_2");
    expect(send).not.toHaveBeenCalled();
    expect(loading.takePending()).toBe("ses_2");
  });
});
