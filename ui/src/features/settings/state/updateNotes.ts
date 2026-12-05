import type { UpdateStatus } from "../../../router/types";

/** How many lines of release notes show before "+ N more". */
export const NOTES_PREVIEW_LINES = 8;

/** A release the user could move to, from the Update Service's local status alone. */
export interface AvailableUpdate {
  version: string;
  notes: string;
}

/**
 * The newer release this device could take, or null. "Available" is the last
 * check saying update_available, or the saved check (newest_known) being newer
 * than this build; a dev build is never behind (the service says so through
 * dev_build and newest_newer, so no version is compared here). What other
 * paired devices are on is not asked: their badges live in Paired devices.
 */
export function availableUpdate(status: UpdateStatus | null | undefined): AvailableUpdate | null {
  if (!status || typeof status !== "object") return null;
  const check = status.check;
  const known = status.newest_known;
  if (check?.update_available && !check.dev_build && check.latest_version) {
    const sameAsKnown = known?.version === check.latest_version ? known.notes : undefined;
    return { version: check.latest_version, notes: check.notes || sameAsKnown || "" };
  }
  if (status.newest_newer && known?.version) return { version: known.version, notes: known.notes ?? "" };
  return null;
}

/** The note lines worth counting: non-empty, and not a bare heading. */
function noteLines(notes: string): string[] {
  return notes
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "" && !/^#{1,6}(\s|$)/.test(l));
}

/** "14 changes": bullet lines when the notes have any, else every content line. Null when the notes say nothing. */
export function changeCount(notes: string | undefined): number | null {
  if (!notes) return null;
  const lines = noteLines(notes);
  const bullets = lines.filter((l) => /^([-*•]|\d+[.)])\s/.test(l));
  const n = bullets.length > 0 ? bullets.length : lines.length;
  return n > 0 ? n : null;
}

export interface NotesPreview {
  /** The first lines, as written. */
  shown: string;
  /** The rest, empty when everything fits. */
  rest: string;
  /** How many lines "+ N more" holds. */
  more: number;
}

/** The first `max` non-blank lines of the notes, and how many lines are left. */
export function truncateNotes(notes: string, max = NOTES_PREVIEW_LINES): NotesPreview {
  const lines = notes.replace(/\s+$/, "").split(/\r?\n/);
  const kept: number[] = [];
  lines.forEach((l, i) => {
    if (l.trim() !== "") kept.push(i);
  });
  if (kept.length <= max) return { shown: lines.join("\n"), rest: "", more: 0 };
  const cut = kept[max]; // the index of the first line that doesn't fit
  return { shown: lines.slice(0, cut).join("\n").replace(/\s+$/, ""), rest: lines.slice(cut).join("\n"), more: kept.length - max };
}

const GITHUB_RELEASES = /^https:\/\/github\.com\/([^/]+)\/([^/]+)\/releases\/(latest\/download|download\/([^/]+))\/[^/]+$/;

/**
 * The release page for `version`, from the manifest URL the check used. The
 * stable default (…/releases/latest/download/manifest.json) names no tag, so
 * the version supplies it; a custom URL that is one release's download
 * (…/releases/download/<tag>/manifest.json) names its own tag. Any other
 * shape (a mirror, a local file) has no page to link: null.
 */
export function releasePageUrl(manifestUrl: string | undefined, version: string): string | null {
  const m = manifestUrl ? GITHUB_RELEASES.exec(manifestUrl.trim()) : null;
  if (!m) return null;
  const tag = m[4] ?? (version ? encodeURIComponent(version) : "");
  if (!tag) return null;
  return `https://github.com/${m[1]}/${m[2]}/releases/tag/${tag}`;
}

/** "checked 3 h ago", from a timestamp; "" when there is none. */
export function checkedAgo(iso: string | undefined, now: number = Date.now()): string {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return "";
  const mins = Math.max(0, Math.round((now - t) / 60_000));
  if (mins < 1) return "checked just now";
  if (mins < 60) return `checked ${mins} min ago`;
  const hours = Math.round(mins / 60);
  if (hours < 48) return `checked ${hours} h ago`;
  return `checked ${Math.round(hours / 24)} days ago`;
}
