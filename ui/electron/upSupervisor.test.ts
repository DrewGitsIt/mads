import { EventEmitter } from "node:events";
import type { ChildProcess } from "node:child_process";
import { describe, expect, it, vi } from "vitest";
import { childGone, describeExit, UpSupervisor } from "./upSupervisor";
import type { UpHandle } from "./services";
import { errorPageHtml, RESTART_HREF, startingPageHtml, stoppedPageHtml } from "./services";

class FakeChild extends EventEmitter {
  exitCode: number | null = null;
  signalCode: NodeJS.Signals | null = null;
  die(code: number | null, signal: NodeJS.Signals | null = null) {
    this.exitCode = signal ? null : code;
    this.signalCode = signal;
    this.emit("exit", code, signal);
  }
}

const handle = (url = "http://127.0.0.1:1"): { h: UpHandle; child: FakeChild } => {
  const child = new FakeChild();
  return { h: { url, child: child as unknown as ChildProcess }, child };
};

function setup(start: () => Promise<UpHandle> = async () => handle().h) {
  const shown: string[] = [];
  const sup = new UpSupervisor({
    start,
    showStopped: (r) => shown.push(`stopped:${r}`),
    showStarting: () => shown.push("starting"),
    showApp: (h) => void shown.push(`app:${h.url}`),
  });
  return { sup, shown };
}

describe("describeExit / childGone", () => {
  it("words a code and a signal", () => {
    expect(describeExit(1, null)).toBe("mads up exited with code 1");
    expect(describeExit(null, "SIGKILL")).toBe("mads up was killed by SIGKILL");
    expect(childGone({ exitCode: null, signalCode: null })).toBe(false);
    expect(childGone({ exitCode: 0, signalCode: null })).toBe(true);
    expect(childGone({ exitCode: null, signalCode: "SIGTERM" })).toBe(true);
  });
});

describe("UpSupervisor", () => {
  it("shows the stopped page when the child dies on its own", () => {
    const { sup, shown } = setup();
    const { h, child } = handle();
    sup.attach(h);
    expect(sup.needsStop()).toBe(true);
    child.die(null, "SIGKILL");
    expect(sup.phase).toBe("stopped");
    expect(sup.down).toBe(true);
    expect(sup.needsStop()).toBe(false); // quitting now has nothing to wait for
    expect(shown).toEqual(["stopped:mads up was killed by SIGKILL, and with it the services."]);
  });

  it("is quiet about an exit that is part of our own quit", () => {
    const { sup, shown } = setup();
    const { h, child } = handle();
    sup.attach(h);
    sup.beginQuit();
    child.die(0);
    expect(shown).toEqual([]);
    expect(sup.phase).toBe("quitting");
  });

  it("notices a child that was already gone when attached", () => {
    const { sup, shown } = setup();
    const { h, child } = handle();
    child.exitCode = 1;
    sup.attach(h);
    expect(shown).toEqual(["stopped:mads up exited with code 1, and with it the services."]);
  });

  it("restarts only on request, then shows the app, and watches the new child", async () => {
    const next = handle();
    const start = vi.fn(async () => next.h);
    const { sup, shown } = setup(start);
    const first = handle();
    sup.attach(first.h);
    await sup.restart(); // running: ignored
    expect(start).not.toHaveBeenCalled();
    first.child.die(1);
    await sup.restart();
    await sup.restart(); // running again: ignored
    expect(start).toHaveBeenCalledTimes(1);
    expect(shown.slice(1)).toEqual(["starting", "app:http://127.0.0.1:1"]);
    expect(sup.phase).toBe("running");
    next.child.die(2);
    expect(sup.phase).toBe("stopped"); // the new one is watched too, and nothing restarts by itself
    expect(start).toHaveBeenCalledTimes(1);
  });

  it("ignores a second click while a restart is under way", async () => {
    let release!: (h: UpHandle) => void;
    const start = vi.fn(() => new Promise<UpHandle>((r) => (release = r)));
    const { sup } = setup(start);
    const first = handle();
    sup.attach(first.h);
    first.child.die(1);
    const a = sup.restart();
    await sup.restart();
    expect(start).toHaveBeenCalledTimes(1);
    release(handle().h);
    await a;
    expect(sup.phase).toBe("running");
  });

  it("goes back to the stopped page, with the reason, when the restart fails", async () => {
    const { sup, shown } = setup(async () => {
      throw new Error("no ready line");
    });
    const first = handle();
    sup.attach(first.h);
    first.child.die(1);
    await sup.restart();
    expect(sup.phase).toBe("stopped");
    expect(shown.at(-1)).toBe("stopped:mads couldn't start its services again: no ready line");
    expect(sup.reason).toContain("no ready line");
  });

  it("does not report a restart that finishes after quit began", async () => {
    let release!: (h: UpHandle) => void;
    const { sup, shown } = setup(() => new Promise<UpHandle>((r) => (release = r)));
    const first = handle();
    sup.attach(first.h);
    first.child.die(1);
    const p = sup.restart();
    sup.beginQuit();
    release(handle().h);
    await p;
    expect(sup.phase).toBe("quitting");
    expect(shown).toEqual(["stopped:mads up exited with code 1, and with it the services.", "starting"]);
  });
});

describe("the services pages", () => {
  it("the stopped page names the log dir and carries the restart button; the others don't", () => {
    const html = stoppedPageHtml("mads up was killed by SIGKILL <x>", "/h/logs");
    expect(html).toContain("&#60;x&#62;");
    expect(html).toContain("/h/logs");
    expect(html).toContain(`href="${RESTART_HREF}"`);
    expect(html).toContain("Start mads again");
    expect(errorPageHtml("r", "/l")).not.toContain(RESTART_HREF);
    expect(startingPageHtml()).not.toContain(RESTART_HREF);
  });
});
