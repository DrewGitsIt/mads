import { useEffect, useState } from "react";

/**
 * How many dock terminals have something running, read once when `active`
 * turns true (the update countdown). The app's relaunch after an update ends
 * every terminal without asking (ui/electron/pty/quitGuard.ts, quitUnattended),
 * so the countdown panel is where the person is told. 0 in a plain browser or
 * when the shell host doesn't answer.
 */
export function useBusyTerminals(active: boolean): number {
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!active) return;
    const host = typeof window !== "undefined" ? window.mads?.shell : undefined;
    if (!host) return;
    let cancelled = false;
    host
      .inspect()
      .then((all) => {
        if (!cancelled) setN(all.filter((s) => s.busy).length);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [active]);
  return active ? n : 0;
}

/** The countdown panel's line about terminals; "" when there is nothing to say. */
export function terminalsWarning(busy: number): string {
  if (busy <= 0) return "";
  return busy === 1 ? "1 terminal with a running command will close." : `${busy} terminals with running commands will close.`;
}
