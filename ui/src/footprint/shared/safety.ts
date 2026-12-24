import type {
  FootprintCheckId,
  FootprintItem,
  FootprintReason,
  FootprintSafety,
  FootprintVerdictKind,
} from "../../router/types";

// Safety scale colors, validated with the dataviz palette validator against
// the dark surface (#1c1914): all-pairs ΔE ≥ 12.7 under CVD, ≥ 21.4 normal.
// Keep is < 3:1 on the surface, so it always carries the 135° hatch and a
// text label (docs/FOOTPRINT-DESIGN.md, UI notes).
export const SAFETY_COLOR: Record<FootprintSafety, string> = {
  safe: "#3fa35a",
  review: "#e8bb4d",
  keep: "#625b50",
  checkout: "#b2aa97",
};

export const SAFETY_HATCH =
  "repeating-linear-gradient(135deg, rgba(255,255,255,.14) 0 2px, transparent 2px 6px)";

export const SAFETY_LABEL: Record<FootprintSafety, string> = {
  safe: "Safe",
  review: "Look first",
  keep: "Keep",
  checkout: "Checkout",
};

/** Display order of the cleanable classes (header meter, legend). */
export const SAFETY_ORDER: Exclude<FootprintSafety, "checkout">[] = [
  "safe",
  "review",
  "keep",
];

export const CHECK_LABEL: Record<FootprintCheckId, string> = {
  ancestor: "In main by history",
  landed: "Landed by mads",
  patch_id: "Same patches in main",
  squash: "Squashed into main",
  merge_tree: "Merging adds nothing",
  contained: "Kept by a branch",
};

export const REASON_LABEL: Record<FootprintReason, string> = {
  uncommitted: "uncommitted files",
  locked: "folder is locked",
  live_session: "a session is working in it",
  live_process: "a process is running in it",
  unlanded: "unlanded work that still applies",
  kept_by_review: "kept only by a branch that needs a look",
  diverged: "diverged from main",
  too_new: "moved in the last day",
  shallow: "shallow clone: can't verify against main",
};

/** One line saying where the work is: "In main", "Kept by ios-port", "Diverged from main". */
export function verdictText(item: FootprintItem): string {
  const v = item.verdict;
  const kinds: Record<FootprintVerdictKind, string> = {
    in_main: "In main",
    equivalent: "In main, as other commits",
    kept: `Kept by ${v.kept_by ?? "another branch"}`,
    diverged: "Diverged from main",
    unknown: "Unknown: shallow clone",
    not_in_main: `${v.ahead} commit${v.ahead === 1 ? "" : "s"} not in main`,
  };
  return kinds[v.kind];
}

/** Items the user may select for removal. */
export function isSelectable(item: FootprintItem): boolean {
  return item.safety === "safe" || item.safety === "review";
}
