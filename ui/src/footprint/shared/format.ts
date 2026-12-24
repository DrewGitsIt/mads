// Formatting shared by the Footprint views (docs/FOOTPRINT-DESIGN.md).

/** "349 MB", "21.4 GB", "24 KB"; "—" for unknown (-1) and "no folder" for none. */
export function formatBytes(bytes: number | undefined): string {
  if (bytes === undefined) return "no folder";
  if (bytes < 0) return "—";
  const kb = bytes / 1024;
  if (Math.round(kb) < 1000) return `${Math.round(kb)} KB`;
  const mb = kb / 1024;
  // Switch at 1000, not 1024, so nothing reads "1023 MB".
  if (Math.round(mb) < 1000) return `${Math.round(mb)} MB`;
  return `${(mb / 1024).toFixed(1)} GB`;
}

/** "Nov 8" in the user's locale. */
export function formatShortDate(iso: string): string {
  return new Date(iso).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
  });
}
