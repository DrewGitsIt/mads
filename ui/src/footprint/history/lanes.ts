// Lane order and the default unfolded lane (pure).
import {
  FOOTPRINT_HOST_BEFORE_REWRITE,
  FOOTPRINT_HOST_CENTRAL,
} from "../../router/types";
import type { FootprintRepo } from "../../router/types";

/** Disk used by a repo's folders (unmeasured folders count as 0). */
export function repoBytes(repo: FootprintRepo): number {
  let b = 0;
  for (const it of repo.items)
    if (it.folder && it.folder.bytes > 0) b += it.folder.bytes;
  return b;
}

/** Like the Storage view: bytes desc, then item count desc, then name. */
export function laneOrder(repos: FootprintRepo[]): FootprintRepo[] {
  return [...repos].sort(
    (a, b) =>
      repoBytes(b) - repoBytes(a) ||
      b.items.length - a.items.length ||
      a.name.localeCompare(b.name),
  );
}

/** A tree worth unfolding: ≥2 branches and something hangs off a branch (or main was rewritten). */
export function hasTree(repo: FootprintRepo): boolean {
  if (repo.items.length < 2) return false;
  if (repo.history.before_rewrite) return true;
  const names = new Set(repo.items.map((i) => i.branch));
  return repo.items.some((i) => {
    const h = i.history.host;
    return (
      h !== FOOTPRINT_HOST_CENTRAL &&
      h !== FOOTPRINT_HOST_BEFORE_REWRITE &&
      names.has(h)
    );
  });
}

/** Default unfolded lane: most items among repos with a non-trivial tree, else most items. */
export function defaultOpen(repos: FootprintRepo[]): string | null {
  const withItems = repos.filter((r) => r.items.length > 0);
  const pool = withItems.some(hasTree) ? withItems.filter(hasTree) : withItems;
  let best: FootprintRepo | null = null;
  for (const r of pool)
    if (!best || r.items.length > best.items.length) best = r;
  return best?.path ?? null;
}
