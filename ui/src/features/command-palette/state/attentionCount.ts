import {
  EMPTY_AGENT_STATE,
  EMPTY_OPEN_TASK_BREAKDOWN,
  filterBucketOf,
  statusOf,
} from "../../sessions/rail/railGroups";
import type { OpenTaskBreakdown, SessionAgentState } from "../../sessions/rail/railGroups";
import type { Session } from "../../../router/types";

/**
 * The sessions that need the user: the rail's own "Needs you" bucket plus the
 * plain "Done · your turn". Both read off `statusOf`, so the badge and the
 * rail's chips can't disagree. `sessions` is whatever the rail's device scope
 * lists, remote ones included. The "subagents waiting" and "waiting on
 * processes" Dones are the agent still being busy, so they don't count.
 */
export function attentionCount(
  sessions: Session[],
  agentStates: Record<string, SessionAgentState>,
  openTaskCounts: Record<string, OpenTaskBreakdown>,
  now: number,
): number {
  return sessions.filter((s) => {
    const status = statusOf(
      s,
      agentStates[s.id] ?? EMPTY_AGENT_STATE,
      openTaskCounts[s.id] ?? EMPTY_OPEN_TASK_BREAKDOWN,
      now,
    );
    return filterBucketOf(status) === "needs" || (status.kind === "done" && status.label === "Done · your turn");
  }).length;
}
