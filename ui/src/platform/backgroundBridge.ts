/**
 * Renderer-side accessor for Settings › General's Start on login and Quit to
 * tray (ui/electron/background.ts). Mirrors the preload's `background`
 * namespace. Main holds both, outside the Router's config: they belong to
 * this device's app alone, and no other device on the mesh can reach them.
 *
 * Undefined outside Electron (a plain browser tab, vitest) and in app shells
 * from before SHELL_API 2, which don't have them.
 */
export interface LoginState {
  on: boolean;
  /** False in a dev run from a checkout: only an installed app can start at login. */
  available: boolean;
  /** Why it can't be turned on here (when !available). */
  reason?: string;
  /** macOS: registered, waiting for the user to allow it in System Settings › Login Items. */
  needsApproval?: boolean;
}

export interface BackgroundState {
  startOnLogin: LoginState;
  quitToTray: boolean;
  /** Where the tray icon lives: macOS's menu bar, or the desktop's tray. */
  trayPlace: "menu bar" | "tray";
}

export interface BackgroundBridge {
  /** null when the calling page isn't the app's own. */
  get(): Promise<BackgroundState | null>;
  /** Rejects when the OS refuses; answers with the state after the change. */
  setStartOnLogin(on: boolean): Promise<BackgroundState | null>;
  setQuitToTray(on: boolean): Promise<BackgroundState | null>;
}

export function getBackgroundBridge(): BackgroundBridge | undefined {
  return typeof window !== "undefined" ? window.mads?.background : undefined;
}
