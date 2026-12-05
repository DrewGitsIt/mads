import type { UpHandle } from "./services";

/**
 * What the shell does when `mads up`, the process it runs the services
 * through, goes away on its own (crash, SIGKILL, a switch that gave up).
 *
 * A switch to a new version is not that: `mads up` exec's the new install's
 * `mads up` in the same pid (cmd/mads/up_switch.go, syscall.Exec), keeping
 * its stdin and stdout, and a rollback does the same. The child never exits
 * across either, so an exit seen here is always a real one.
 *
 * Decisions live here with the process and window work passed in, so the
 * tests (upSupervisor.test.ts) drive them with fakes. main.ts supplies the
 * real window.
 */

/** The child as far as the supervisor cares: an `exit` event and whether it has already happened. */
export interface UpChild {
  exitCode: number | null;
  signalCode: NodeJS.Signals | null;
  once(event: "exit", cb: (code: number | null, signal: NodeJS.Signals | null) => void): unknown;
}

/** True once the child has exited: nothing is left to stop. */
export function childGone(child: Pick<UpChild, "exitCode" | "signalCode">): boolean {
  return child.exitCode !== null || child.signalCode !== null;
}

/** "killed by SIGKILL" / "exited with code 1", for the page. */
export function describeExit(code: number | null, signal: NodeJS.Signals | null): string {
  return signal ? `mads up was killed by ${signal}` : `mads up exited with code ${code ?? "unknown"}`;
}

export type UpPhase = "running" | "stopped" | "restarting" | "quitting";

export interface UpSupervisorDeps {
  /** Runs the whole bootstrap (install, switch if due, `mads up`) again. Rejects with the reason; a handle it returns is one worth keeping. */
  start: () => Promise<UpHandle>;
  /** The services stopped: put the "start mads again" page up. */
  showStopped: (reason: string) => void;
  /** A restart is under way: put the "starting" page up. */
  showStarting: () => void;
  /** The services are back at `handle`: reload the app's page. */
  showApp: (handle: UpHandle) => void | Promise<void>;
  log?: (msg: string) => void;
}

/**
 * Watches the `mads up` child. On an exit that is not part of our own quit it
 * moves to "stopped" and shows the page; a restart (only ever asked for by
 * the user, never automatic, so a crash can't loop) runs the bootstrap again.
 */
export class UpSupervisor {
  phase: UpPhase = "running";
  private current: UpHandle | undefined;
  private lastReason = "";

  constructor(private readonly deps: UpSupervisorDeps) {}

  /** The handle the services are running through, or undefined when none is. */
  get handle(): UpHandle | undefined {
    return this.current;
  }

  /** Whether the window should show the stopped page rather than the app. */
  get down(): boolean {
    return this.phase === "stopped" || this.phase === "restarting";
  }

  /** The reason the last stop gave, for a window opened while the services are down. */
  get reason(): string {
    return this.lastReason;
  }

  /** Starts watching `handle`'s child. */
  attach(handle: UpHandle): void {
    this.current = handle;
    this.phase = "running";
    const child = handle.child as unknown as UpChild;
    if (childGone(child)) {
      this.onExit(handle, child.exitCode, child.signalCode);
      return;
    }
    child.once("exit", (code, signal) => this.onExit(handle, code, signal));
  }

  /** The app is quitting (will-quit): a child exit from here on is expected. */
  beginQuit(): void {
    this.phase = "quitting";
  }

  /** What quit has to wait for: a live child, not one that is already gone. */
  needsStop(): boolean {
    return !!this.current && !childGone(this.current.child as unknown as UpChild);
  }

  private onExit(handle: UpHandle, code: number | null, signal: NodeJS.Signals | null): void {
    // Our own quit, or an older child that a restart already replaced.
    if (this.phase !== "running" || this.current !== handle) return;
    this.phase = "stopped";
    this.lastReason = `${describeExit(code, signal)}, and with it the services.`;
    this.deps.log?.(`${this.lastReason} Waiting for the user to start them again.`);
    this.deps.showStopped(this.lastReason);
  }

  /** The "Start mads again" button. Ignored unless the services are stopped. */
  async restart(): Promise<void> {
    if (this.phase !== "stopped") return;
    this.phase = "restarting";
    this.deps.showStarting();
    try {
      const handle = await this.deps.start();
      if ((this.phase as UpPhase) !== "restarting") {
        // Quit began while it was starting. It ends itself when our stdin closes at exit.
        this.current = handle;
        return;
      }
      this.attach(handle);
      await this.deps.showApp(handle);
    } catch (e) {
      if ((this.phase as UpPhase) === "quitting") return;
      const why = e instanceof Error ? e.message : String(e);
      this.phase = "stopped";
      this.lastReason = `mads couldn't start its services again: ${why}`;
      this.deps.log?.(this.lastReason);
      this.deps.showStopped(this.lastReason);
    }
  }
}
