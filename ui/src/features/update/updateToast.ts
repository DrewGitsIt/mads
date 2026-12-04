import type { UpdateStatus } from "../../router/types";
import { availableUpdate, changeCount, type AvailableUpdate } from "../settings/state/updateNotes";
import { showVersion } from "../settings/state/updateView";

/** The newest version whose toast the user has dealt with (a dismissal, Update or What's new). One value: a newer version re-arms. */
export const DISMISSED_KEY = "mads.update.dismissed";
/** The version whose post-update "What's new" has been offered. */
export const WHATS_NEW_KEY = "mads.update.whatsNew";

export function readKey(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

export function writeKey(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value);
  } catch {
    /* private mode or a full disk: the toast may show again, which is harmless */
  }
}

/**
 * The update to toast about, or null: one that is available (not yet
 * downloaded, nothing pending) and whose version isn't the dismissed one.
 * Dismissing never hides the Settings dot, only this.
 */
export function toastedUpdate(status: UpdateStatus | null, dismissed: string | null): AvailableUpdate | null {
  if (!status || status.pending_request || status.stage?.phase === "staged") return null;
  const update = availableUpdate(status);
  if (!update || update.version === dismissed) return null;
  return update;
}

/** "mads v0.6.0 is available · 14 changes": the toast's line. */
export function availableTitle(version: string, notes: string | undefined): string {
  const n = changeCount(notes);
  const base = `mads ${showVersion(version)} is available`;
  return n === null ? base : `${base} · ${n} ${n === 1 ? "change" : "changes"}`;
}

/** Whether "What's new" should be offered with the "Updated to vX" confirmation: once per version, and only with notes to show. */
export function whatsNewOffered(version: string, status: UpdateStatus | null, seen: string | null): boolean {
  if (!version || (seen && showVersion(version) === showVersion(seen))) return false;
  const known = status?.newest_known;
  return Boolean(known && showVersion(known.version) === showVersion(version) && known.notes?.trim());
}
