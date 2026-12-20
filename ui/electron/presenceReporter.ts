import { authHeaders } from "./localToken";

/** What the renderer says is open: a session, and the peer hosting it (omitted for this device). */
export interface PresenceFocus {
  peer?: string;
  session: string;
}

/** The Router forgets a device 25 s after its last PUT; reporting every 10 s survives two misses. */
export const PRESENCE_INTERVAL_MS = 10_000;
/** The quit-time "off" is best effort: the process is going away, so don't wait on a slow Router. */
export const QUIT_PUT_TIMEOUT_MS = 500;
const REQUEST_TIMEOUT_MS = 3_000;
const LOG_EVERY_MS = 60_000;

export interface PresenceDeps {
  routerUrl: () => string;
  token: () => string;
  fetch: typeof fetch;
  /** powerMonitor.getSystemIdleTime: seconds since the last input, OS-wide. */
  idleSeconds: () => number;
  log: (message: string) => void;
  now?: () => number;
  setInterval?: (fn: () => void, ms: number) => unknown;
  clearInterval?: (handle: unknown) => void;
}

/**
 * Tells the local Router what this device is doing (PUT /presence), so the
 * host of a session can pick the device you're at (docs/NOTIFICATIONS-DESIGN.md).
 * It reports raw facts: system idle time, the session focused in a mads
 * window, and `off` when this device mustn't be notified (switched off in
 * Settings, quitting, asleep or locked). A report goes out every 10 s and at
 * once on any change; errors are swallowed, since the next report is at most
 * 10 s away and the Router simply forgets a device that goes quiet.
 */
export class PresenceReporter {
  private focus: PresenceFocus | null = null;
  private windowActive = false;
  private suspended = false;
  private timer: unknown;
  private inFlight = false;
  private again = false;
  private lastLogAt = -Infinity;
  /** Last notifications_enabled read from /config; a failed read keeps it. */
  private enabled = true;

  /** This device's notifications switch, as last read. */
  get notificationsEnabled(): boolean {
    return this.enabled;
  }

  constructor(private readonly deps: PresenceDeps) {}

  start(): void {
    if (this.timer !== undefined) return;
    this.timer = (this.deps.setInterval ?? setInterval)(() => void this.report(), PRESENCE_INTERVAL_MS);
    void this.report();
  }

  stop(): void {
    if (this.timer === undefined) return;
    (this.deps.clearInterval ?? clearInterval)(this.timer as never);
    this.timer = undefined;
  }

  /** The open session from the renderer, or null when none is. */
  setFocus(focus: PresenceFocus | null): void {
    const same = focus?.session === this.focus?.session && (focus?.peer || "") === (this.focus?.peer || "");
    this.focus = focus;
    if (!same) void this.report();
  }

  /** Whether a mads window is focused and showing; focus only counts while it is. */
  setWindowActive(active: boolean): void {
    if (active === this.windowActive) return;
    this.windowActive = active;
    void this.report();
  }

  /** Asleep or screen locked: not to be notified until resume/unlock. */
  setSuspended(suspended: boolean): void {
    if (suspended === this.suspended) return;
    this.suspended = suspended;
    void this.report();
  }

  /**
   * One best-effort "off" as the app quits, waiting at most ~500 ms. If the
   * quit is then cancelled, the next scheduled report puts the device back.
   */
  async sendOff(): Promise<void> {
    await this.put(true, QUIT_PUT_TIMEOUT_MS).catch(() => {});
  }

  /** One report now. Overlapping calls coalesce into one follow-up. */
  async report(): Promise<void> {
    if (this.inFlight) {
      this.again = true;
      return;
    }
    this.inFlight = true;
    try {
      do {
        this.again = false;
        try {
          if (!this.suspended) await this.readEnabled();
          await this.put(this.suspended || !this.enabled, REQUEST_TIMEOUT_MS);
        } catch (err) {
          this.logThrottled(`presence report failed: ${err instanceof Error ? err.message : String(err)}`);
        }
      } while (this.again);
    } finally {
      this.inFlight = false;
    }
  }

  private async readEnabled(): Promise<void> {
    const res = await this.request("/config", { method: "GET" }, REQUEST_TIMEOUT_MS);
    if (!res.ok) return;
    const cfg = (await res.json()) as { notifications_enabled?: boolean };
    this.enabled = cfg.notifications_enabled !== false;
  }

  private async put(off: boolean, timeoutMs: number): Promise<void> {
    const body: { idle_seconds: number; focus?: PresenceFocus; off?: boolean } = {
      idle_seconds: this.deps.idleSeconds(),
    };
    if (this.windowActive && this.focus) {
      body.focus = this.focus.peer ? { peer: this.focus.peer, session: this.focus.session } : { session: this.focus.session };
    }
    if (off) body.off = true;
    const res = await this.request(
      "/presence",
      { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) },
      timeoutMs,
    );
    if (!res.ok) throw new Error(`PUT /presence: ${res.status}`);
  }

  private request(path: string, init: RequestInit, timeoutMs: number): Promise<Response> {
    return this.deps.fetch(new URL(path, this.deps.routerUrl()).toString(), {
      ...init,
      headers: { ...authHeaders(this.deps.token()), ...(init.headers as Record<string, string> | undefined) },
      signal: AbortSignal.timeout(timeoutMs),
    });
  }

  private logThrottled(message: string): void {
    const now = (this.deps.now ?? Date.now)();
    if (now - this.lastLogAt < LOG_EVERY_MS) return;
    this.lastLogAt = now;
    this.deps.log(message);
  }
}

/** The slice of BrowserWindow that decides whether the person can see it. */
export interface ActivityWindow {
  isFocused(): boolean;
  isVisible(): boolean;
  isMinimized(): boolean;
  on(event: string, listener: () => void): unknown;
}

/** A window counts as being looked at only while focused, visible and not minimized. */
export function windowIsActive(win: ActivityWindow): boolean {
  return win.isFocused() && win.isVisible() && !win.isMinimized();
}

/** Calls `onChange` on every event that can change whether `win` is active (and when it closes). */
export function watchWindowActivity(win: ActivityWindow, onChange: () => void): void {
  for (const event of ["focus", "blur", "show", "hide", "minimize", "restore", "closed"]) {
    win.on(event, onChange);
  }
}
