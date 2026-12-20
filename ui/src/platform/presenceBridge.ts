/**
 * Renderer-side accessors for the Electron presence and notification bridges
 * (ui/electron/preload.ts). Their `Window.mads` shapes are declared once in
 * ptyBridge.ts; both are absent outside Electron, where these do nothing.
 */

/** The session open in this window, and the peer hosting it (omitted for this device). */
export interface PresenceFocus {
  peer?: string;
  session: string;
}

/** Reports the open session, or null when none is. Main only counts it while the window is focused and visible. */
export function reportFocus(focus: PresenceFocus | null): void {
  if (typeof window !== "undefined") window.mads?.presence?.setFocus(focus);
}

/**
 * Calls `open` when an OS notification is clicked — including one clicked
 * before this page was ready to hear it. Returns the unsubscribe.
 */
export function listenForNotificationOpens(open: (sessionId: string) => void): () => void {
  const bridge = typeof window !== "undefined" ? window.mads?.notifications : undefined;
  if (!bridge) return () => {};
  const off = bridge.onOpenSession(open);
  void bridge.takePendingOpen().then((id) => {
    if (id) open(id);
  });
  return off;
}
