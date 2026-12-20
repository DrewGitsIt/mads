import { test, expect } from "./fixtures";
import { apiFetch } from "./lib/auth";
import { createSession, sendChatMessage, setConfig } from "./lib/seed";

// Notifications on the real stack (docs/NOTIFICATIONS-DESIGN.md): the Router's
// notifier tells the device you're at when a turn of yours ends, and takes it
// back once the session is seen. API-level, as the Electron app is a client of
// exactly these routes: PUT /presence and GET /notifications/stream.

interface Frame {
  type: "show" | "clear" | "synced";
  id?: string;
  session_id?: string;
  kind?: string;
  body?: string;
}

/** Follows GET /notifications/stream, collecting its frames. */
async function follow(routerURL: string): Promise<{ frames: Frame[]; stop: () => void }> {
  const ctrl = new AbortController();
  const res = await apiFetch(`${routerURL}/notifications/stream`, {
    headers: { Accept: "text/event-stream" },
    signal: ctrl.signal,
  });
  expect(res.status).toBe(200);
  const frames: Frame[] = [];
  const reader = res.body!.getReader();
  const decoder = new TextDecoder();
  void (async () => {
    let buf = "";
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) return;
        buf += decoder.decode(value, { stream: true });
        let i: number;
        while ((i = buf.indexOf("\n\n")) >= 0) {
          const event = buf.slice(0, i);
          buf = buf.slice(i + 2);
          for (const line of event.split("\n")) {
            if (line.startsWith("data:")) frames.push(JSON.parse(line.slice(5).trim()) as Frame);
          }
        }
      }
    } catch {
      // aborted
    }
  })();
  return { frames, stop: () => ctrl.abort() };
}

async function presence(routerURL: string, body: object): Promise<void> {
  const res = await apiFetch(`${routerURL}/presence`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  expect(res.status).toBe(204);
}

test.describe("notifications", () => {
  test.describe.configure({ mode: "serial" });

  let sessionId: string;
  let stream: Awaited<ReturnType<typeof follow>>;
  const of = (type: Frame["type"]) => stream.frames.filter((f) => f.type === type && f.session_id === sessionId);

  test.beforeAll(async () => {
    const routerURL = process.env.MADS_ROUTER_URL!;
    sessionId = (await createSession(routerURL, { name: "notify-journey" })).id;
    stream = await follow(routerURL);
    await expect.poll(() => stream.frames.some((f) => f.type === "synced")).toBe(true);
  });

  test.afterAll(async () => {
    const routerURL = process.env.MADS_ROUTER_URL!;
    stream.stop();
    await presence(routerURL, { idle_seconds: 0, off: true });
    await setConfig(routerURL, { notifications_enabled: true });
  });

  test("a turn of yours ends: this device is told; focusing the session takes it back", async ({ routerURL }) => {
    // At this desktop, looking at something else.
    await presence(routerURL, { idle_seconds: 0 });
    await sendChatMessage(routerURL, sessionId, "echo notify me");
    await expect.poll(() => of("show").length, { timeout: 20_000 }).toBe(1);
    const shown = of("show")[0];
    expect(shown).toMatchObject({ kind: "done", body: "Done · your turn" });

    await presence(routerURL, { idle_seconds: 0, focus: { session: sessionId } });
    await expect.poll(() => of("clear").map((f) => f.id), { timeout: 5_000 }).toContain(shown.id);
  });

  test("nothing for the session you're looking at", async ({ routerURL }) => {
    await presence(routerURL, { idle_seconds: 0, focus: { session: sessionId } });
    const before = of("show").length;
    await sendChatMessage(routerURL, sessionId, "echo watching");
    // The turn ends (an event we can see), and still nothing shows.
    await expect.poll(() => turnEnds(routerURL, sessionId), { timeout: 20_000 }).toBeGreaterThanOrEqual(2);
    await new Promise((r) => setTimeout(r, 1_500));
    expect(of("show").length).toBe(before);
  });

  test("switched off: this device is never told", async ({ routerURL }) => {
    await setConfig(routerURL, { notifications_enabled: false });
    await presence(routerURL, { idle_seconds: 0, off: true });
    const before = of("show").length;
    await sendChatMessage(routerURL, sessionId, "echo quiet please");
    await expect.poll(() => turnEnds(routerURL, sessionId), { timeout: 20_000 }).toBeGreaterThanOrEqual(3);
    await new Promise((r) => setTimeout(r, 1_500));
    expect(of("show").length).toBe(before);
  });
});

/** How many session.turn_ended events the session has. */
async function turnEnds(routerURL: string, sessionId: string): Promise<number> {
  const res = await apiFetch(`${routerURL}/events?types=session.turn_ended&session_id=${sessionId}&since=0`);
  if (!res.ok) return 0;
  const body = (await res.json()) as unknown;
  const list = Array.isArray(body) ? body : ((body as { events?: unknown[] }).events ?? []);
  return list.length;
}
