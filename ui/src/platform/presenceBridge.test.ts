import { afterEach, describe, expect, it, vi } from "vitest";
import { listenForNotificationOpens, reportFocus } from "./presenceBridge";

const w = window as unknown as { mads?: unknown };

describe("presenceBridge", () => {
  afterEach(() => {
    delete w.mads;
  });

  it("does nothing outside Electron", () => {
    expect(() => reportFocus({ session: "s1" })).not.toThrow();
    const off = listenForNotificationOpens(vi.fn());
    expect(() => off()).not.toThrow();
  });

  it("forwards focus to the bridge", () => {
    const setFocus = vi.fn();
    w.mads = { presence: { setFocus } };
    reportFocus({ session: "s1", peer: "spark" });
    reportFocus(null);
    expect(setFocus.mock.calls).toEqual([[{ session: "s1", peer: "spark" }], [null]]);
  });

  it("opens a clicked notification's session, including one that waited for the page", async () => {
    let handler: ((id: string) => void) | undefined;
    const unsubscribe = vi.fn();
    w.mads = {
      notifications: {
        onOpenSession: (l: (id: string) => void) => {
          handler = l;
          return unsubscribe;
        },
        takePendingOpen: () => Promise.resolve("ses_pending"),
      },
    };
    const open = vi.fn();
    const off = listenForNotificationOpens(open);
    await Promise.resolve();
    expect(open).toHaveBeenCalledWith("ses_pending");
    handler?.("ses_2");
    expect(open).toHaveBeenCalledWith("ses_2");
    off();
    expect(unsubscribe).toHaveBeenCalled();
  });
});
