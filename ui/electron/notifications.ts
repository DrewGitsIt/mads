import { authHeaders } from "./localToken";

/** One frame of GET /notifications/stream. */
export type NotificationFrame =
  | {
      type: "show";
      id: string;
      session_id: string;
      kind: "done" | "approval" | "crashed" | "pipeline";
      title: string;
      body: string;
      at: string;
      host: string;
      remote?: boolean;
    }
  | { type: "clear"; id: string; session_id: string }
  | { type: "synced" };

/** The slice of Electron's Notification the controller uses. */
export interface NotificationLike {
  show(): void;
  close(): void;
  on(event: "click", listener: () => void): unknown;
}

export interface NotificationDeps {
  routerUrl: () => string;
  token: () => string;
  fetch: typeof fetch;
  isSupported: () => boolean;
  create: (options: { title: string; body: string; silent: boolean }) => NotificationLike;
  /** A notification was clicked: bring mads forward on this session. */
  openSession: (sessionId: string) => void;
  /** This device's switch: off, nothing shows here whatever arrives. */
  enabled?: () => boolean;
  log: (message: string) => void;
  sleep?: (ms: number) => Promise<void>;
}

const BACKOFF_START_MS = 1_000;
const BACKOFF_MAX_MS = 30_000;

/** Splits an SSE byte stream's text into the `data:` payload of each event; comments (keepalives) are dropped. */
export class SseParser {
  private buffer = "";

  push(text: string): string[] {
    this.buffer += text;
    const out: string[] = [];
    for (;;) {
      const m = /\r\n\r\n|\n\n|\r\r/.exec(this.buffer);
      if (!m) break;
      const block = this.buffer.slice(0, m.index);
      this.buffer = this.buffer.slice(m.index + m[0].length);
      const data: string[] = [];
      for (const line of block.split(/\r\n|\n|\r/)) {
        if (!line.startsWith("data:")) continue;
        data.push(line.slice(5).replace(/^ /, ""));
      }
      if (data.length > 0) out.push(data.join("\n"));
    }
    return out;
  }
}

/**
 * Shows the Router's notify stream as OS notifications. Main subscribes (not
 * a window), so they appear even with no window open. A show for an id that's
 * already up does nothing, so a reconnect's replay never buzzes twice; a
 * clear closes the copy. After a reconnect's catch-up ("synced"), anything
 * shown before the drop that the replay didn't repeat is gone on the host, so
 * it's closed here too.
 */
export class NotificationController {
  private readonly shown = new Map<string, NotificationLike>();
  private stopped = true;
  private abort: AbortController | undefined;
  /** Ids shown before this connection, and the ones its replay has repeated so far. */
  private before = new Set<string>();
  private replayed = new Set<string>();

  constructor(private readonly deps: NotificationDeps) {}

  start(): void {
    if (!this.stopped || !this.deps.isSupported()) return;
    this.stopped = false;
    void this.run();
  }

  stop(): void {
    this.stopped = true;
    this.abort?.abort();
    for (const n of this.shown.values()) n.close();
    this.shown.clear();
  }

  /** Ids currently up, for tests and diagnostics. */
  get shownIds(): string[] {
    return [...this.shown.keys()];
  }

  handle(frame: NotificationFrame): void {
    switch (frame.type) {
      case "show":
        this.replayed.add(frame.id);
        if (this.shown.has(frame.id)) return;
        this.show(frame);
        return;
      case "clear":
        this.drop(frame.id);
        return;
      case "synced":
        for (const id of this.before) if (!this.replayed.has(id)) this.drop(id);
        this.before = new Set();
        return;
    }
  }

  private show(frame: Extract<NotificationFrame, { type: "show" }>): void {
    if (this.deps.enabled && !this.deps.enabled()) return;
    const title = frame.remote ? `${frame.title} · ${frame.host}` : frame.title;
    const n = this.deps.create({ title, body: frame.body, silent: false });
    n.on("click", () => this.deps.openSession(frame.session_id));
    this.shown.set(frame.id, n);
    n.show();
  }

  private drop(id: string): void {
    const n = this.shown.get(id);
    if (!n) return;
    this.shown.delete(id);
    n.close();
  }

  private async run(): Promise<void> {
    const sleep = this.deps.sleep ?? ((ms: number) => new Promise<void>((r) => setTimeout(r, ms)));
    let backoff = BACKOFF_START_MS;
    while (!this.stopped) {
      try {
        if (await this.connect()) backoff = BACKOFF_START_MS;
      } catch (err) {
        if (!this.stopped) this.deps.log(`notification stream: ${err instanceof Error ? err.message : String(err)}`);
      }
      if (this.stopped) return;
      await sleep(backoff);
      backoff = Math.min(backoff * 2, BACKOFF_MAX_MS);
    }
  }

  /** One connection, until it ends. True when it got as far as streaming. */
  private async connect(): Promise<boolean> {
    this.abort = new AbortController();
    this.before = new Set(this.shown.keys());
    this.replayed = new Set();
    const res = await this.deps.fetch(new URL("/notifications/stream", this.deps.routerUrl()).toString(), {
      headers: { ...authHeaders(this.deps.token()), Accept: "text/event-stream" },
      signal: this.abort.signal,
    });
    if (!res.ok || !res.body) throw new Error(`GET /notifications/stream: ${res.status}`);
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    const parser = new SseParser();
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return true;
      for (const data of parser.push(decoder.decode(value, { stream: true }))) {
        let frame: NotificationFrame;
        try {
          frame = JSON.parse(data) as NotificationFrame;
        } catch {
          continue;
        }
        this.handle(frame);
      }
    }
  }
}

/** The slice of BrowserWindow the click handler needs. */
export interface OpenerWindow {
  isLoading(): boolean;
  send(channel: string, ...args: unknown[]): void;
}

export interface SessionOpenerDeps {
  /** The app's window, if one exists. */
  window: () => OpenerWindow | undefined;
  /** Bring the window forward, reopening one if none is left. */
  focusWindow: () => void;
}

/**
 * What a notification click does: bring mads forward, then tell the page to
 * open the session. A page that isn't loaded yet (the window was closed, or is
 * reloading) can't hear it, so the id waits for the page to ask
 * (`takePending`, called once its listener is attached).
 */
export class SessionOpener {
  private pending: string | null = null;

  constructor(private readonly deps: SessionOpenerDeps) {}

  open(sessionId: string): void {
    const win = this.deps.window();
    const ready = !!win && !win.isLoading();
    this.deps.focusWindow();
    if (ready) win.send("notifications:open-session", sessionId);
    else this.pending = sessionId;
  }

  takePending(): string | null {
    const id = this.pending;
    this.pending = null;
    return id;
  }
}
