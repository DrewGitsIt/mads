// What the cleanup dialog and result toast say, worded from the Router's plan
// and result (docs/FOOTPRINT-DESIGN.md "Contract": the plan drives the
// confirmation wording). Pure, so the sentences are tested directly.
import type {
  FootprintCleanupMode,
  FootprintCleanupPlan,
  FootprintCleanupResult,
  FootprintItem,
  FootprintSkip,
} from "../../router/types";
import { plural } from "../model";
import { formatBytes } from "../shared/format";

export interface PlanWording {
  title: string;
  confirmLabel: string;
  /** The main sentence: what goes, and what it frees. */
  summary: string;
  /** "kept 30 days, restore from Recently cleaned" — remove only. */
  archive?: string;
  /** Look-first work that will no longer be on any branch. */
  discards?: string;
  /** Kept-by chains the cleanup relies on. */
  dependents?: string;
  skipped: string[];
  /** Nothing the Router would do — the confirm button is disabled. */
  empty: boolean;
}

function skipLine(
  s: FootprintSkip,
  byId: ReadonlyMap<string, FootprintItem>,
): string {
  const item = byId.get(s.id);
  const name = item
    ? item.branch
    : s.id.slice(s.id.lastIndexOf("#") + 1) || s.id;
  return `${name}: ${s.reason}`;
}

export function skippedLines(
  skips: readonly FootprintSkip[],
  byId: ReadonlyMap<string, FootprintItem>,
): string[] {
  return skips.map((s) => skipLine(s, byId));
}

function inRepos(n: number): string {
  return n > 1 ? ` across ${n} repos` : "";
}

export function planWording(
  plan: FootprintCleanupPlan,
  byId: ReadonlyMap<string, FootprintItem>,
): PlanWording {
  const skipped = skippedLines(plan.skipped, byId);
  const empty = plan.actions.length === 0;
  const bytes = formatBytes(plan.bytes);
  if (plan.mode === "clear_artifacts") {
    const paths = plan.actions.reduce((s, a) => s + (a.paths?.length ?? 0), 0);
    return {
      title: empty
        ? "No test output to clear"
        : `Delete ${bytes} of test output?`,
      confirmLabel: "Delete test output",
      summary: empty
        ? "Nothing selected can be cleared."
        : `Deletes ${plural(paths, "path")} of logs and test output in ${plural(plan.actions.length, "folder")}${inRepos(plan.repos)}. Branches and your work stay.`,
      skipped,
      empty,
    };
  }
  if (plan.mode === "clear_rebuildables") {
    return {
      title: empty ? "Nothing to clear" : `Clear ${bytes} of rebuildables?`,
      confirmLabel: "Clear rebuildables",
      summary: empty
        ? "None of these folders has anything to rebuild."
        : `Deletes node_modules, build output and similar in ${plural(plan.actions.length, "folder")}${inRepos(plan.repos)}. Branches and your work stay; reinstall or rebuild to get them back.`,
      skipped,
      empty,
    };
  }
  const parts: string[] = [];
  if (plan.folders) parts.push(plural(plan.folders, "folder"));
  if (plan.branches) parts.push(plural(plan.branches, "branch", "branches"));
  const what = parts.join(" and ") || "nothing";
  const discards =
    plan.discards > 0
      ? `${plural(plan.discards, "commit")} from Look-first branches will no longer be on any branch. They stay in the archive for 30 days.`
      : undefined;
  const dependents = plan.dependents?.length
    ? `Relies on branches you're keeping: ${plan.dependents.map((d) => `kept by ${d.keeper} ×${d.count}`).join(", ")}. Keep those to keep this work reachable.`
    : undefined;
  return {
    title: empty ? "Nothing to clean up" : `Clean up ${bytes}?`,
    confirmLabel: discards ? "Clean up anyway" : "Clean up",
    summary: empty
      ? "None of the selected items can be removed right now."
      : `Removes ${what}${inRepos(plan.repos)}, freeing ${bytes}.`,
    archive:
      empty || !plan.branches
        ? undefined
        : "Each branch's tip is archived first: kept 30 days, restore from Recently cleaned.",
    discards,
    dependents,
    skipped,
    empty,
  };
}

export interface ToastWording {
  tone: "ok" | "warn";
  title: string;
  description?: string;
}

const DONE_VERB: Record<FootprintCleanupMode, string> = {
  remove: "Cleaned up",
  clear_artifacts: "Cleared test output,",
  clear_rebuildables: "Cleared rebuildables,",
};

export function resultWording(
  mode: FootprintCleanupMode,
  result: FootprintCleanupResult,
  byId: ReadonlyMap<string, FootprintItem>,
): ToastWording {
  const done = result.done.length;
  const lines: string[] = [];
  if (mode === "remove" && done) {
    const branches = result.done.filter((d) => d.archive_ref).length || done;
    lines.push(
      `${plural(branches, "branch", "branches")} removed; restore from Recently cleaned for 30 days.`,
    );
  }
  if (result.skipped.length) {
    lines.push(
      `Skipped ${result.skipped.length}: ${skippedLines(result.skipped, byId).join("; ")}`,
    );
  }
  return {
    tone: result.skipped.length ? "warn" : "ok",
    title: done
      ? `${DONE_VERB[mode]} ${formatBytes(result.bytes)}`
      : "Nothing was cleaned up",
    description: lines.join(" ") || undefined,
  };
}
