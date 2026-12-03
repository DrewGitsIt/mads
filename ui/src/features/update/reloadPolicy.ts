/** After the services change, how long the banner shows before the window reloads. */
export const RELOAD_DELAY_MS = 3000;
/**
 * How long after asking for the reload a window that is still alive counts as
 * one whose reload didn't happen. A shell older than the will-navigate fix
 * cancels the page's own location.reload() (ui/electron/externalLinks.ts
 * isReload); a working reload replaces the page well inside this.
 */
export const RELOAD_STUCK_MS = 4000;
/** A focused text field with a keystroke this recent holds the reload back. */
export const TYPING_QUIET_MS = 4000;

/** Why the window should reload, or null. A failed lazy chunk always means the old bundle is gone. */
export type ReloadReason = "version" | "preload";

/**
 * The window booted against `boot`; `current` is what /version says now.
 * Unknown on either side (never read, Router down) is no change: a window
 * must not reload on a guess.
 */
export function servicesChanged(boot: string | null, current: string | null): boolean {
  return Boolean(boot && current && boot !== current);
}

export function reloadReason(input: {
  boot: string | null;
  current: string | null;
  preloadError: boolean;
}): ReloadReason | null {
  if (input.preloadError) return "preload";
  return servicesChanged(input.boot, input.current) ? "version" : null;
}

/**
 * Milliseconds to wait before reloading; 0 means reload now. At least the
 * banner delay after the change, and, while the user is typing in a text
 * field, until they have been still for TYPING_QUIET_MS.
 */
export function reloadWaitMs(input: {
  now: number;
  switchedAt: number;
  lastKeyAt: number | null;
  editing: boolean;
}): number {
  const base = input.switchedAt + RELOAD_DELAY_MS - input.now;
  const typing = input.editing && input.lastKeyAt !== null ? input.lastKeyAt + TYPING_QUIET_MS - input.now : 0;
  return Math.max(0, base, typing);
}

/** Whether the focused element takes text, so a reload could eat what's being typed. */
export function isEditingText(el: Element | null): boolean {
  if (!el) return false;
  if (el instanceof HTMLTextAreaElement) return true;
  if (el instanceof HTMLInputElement) {
    return !["button", "checkbox", "radio", "submit", "reset", "range", "color", "file", "image"].includes(el.type);
  }
  return el instanceof HTMLElement && el.isContentEditable;
}

/** The key that reloads a window the page couldn't reload itself: the View menu's reload role. */
export function reloadKeyHint(platform: string): string {
  return /^Mac|iPhone|iPad/i.test(platform) ? "\u2318R" : "Ctrl+R";
}
