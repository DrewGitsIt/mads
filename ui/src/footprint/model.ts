// Small derivations over the Footprint contract the Storage shell shares.
import type { FootprintItem, FootprintOwner } from "../router/types";

/** "mads" from an item id "<repo path>#<branch>". */
export function repoNameOfItem(item: FootprintItem): string {
  const path =
    item.id.slice(0, Math.max(0, item.id.lastIndexOf("#"))) || item.id;
  return baseName(path);
}

export function baseName(path: string): string {
  const parts = path.split("/").filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

/** Who made it: the session's name, or what kind of owner it is. */
export function ownerText(owner: FootprintOwner): string {
  const kind: Record<FootprintOwner["kind"], string> = {
    session: "mads session",
    task: "pipeline task",
    subagent: "subagent",
    unknown: "not made by mads",
    none: "branch only",
  };
  if (owner.session_name)
    return owner.kind === "subagent"
      ? `subagent of ${owner.session_name}`
      : owner.session_name;
  return kind[owner.kind];
}

/** The one-line name of an item: its tip's subject, else its branch. */
export function itemTitle(item: FootprintItem): string {
  return item.subject || item.branch;
}

export function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}
