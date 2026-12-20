import { useEffect, useMemo } from "react";
import { attentionCount } from "./attentionCount";
import { getBadgeBridge } from "../badgeBridge";
import { useRelativeNow } from "../../../utils/relativeTime";
import type { OpenTaskBreakdown, SessionAgentState } from "../../sessions/rail/railGroups";
import type { Session } from "../../../router/types";

/** Derives the attention count and pushes it to the Electron dock badge whenever it changes. */
export function useAttentionBadge(
  sessions: Session[],
  agentStates: Record<string, SessionAgentState>,
  openTaskCounts: Record<string, OpenTaskBreakdown>,
): number {
  // The rail's clock, so a session the rail calls stalled counts as stalled here.
  const now = useRelativeNow();
  const count = useMemo(
    () => attentionCount(sessions, agentStates, openTaskCounts, now),
    [sessions, agentStates, openTaskCounts, now],
  );

  useEffect(() => {
    getBadgeBridge()?.setCount(count);
  }, [count]);

  return count;
}
