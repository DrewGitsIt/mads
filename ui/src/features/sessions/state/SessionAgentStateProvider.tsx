import { createContext, useContext, useMemo, useState, type ReactNode } from "react";
import { router } from "../../../router/client";
import { delegateFadeMs } from "../rail/DelegateRows";
import type { SessionAgentState } from "../rail/railGroups";
import { useDelegateSettings } from "./useDelegateSettings";
import { useSessionAgentState } from "./useSessionAgentState";
import { useSessionsList } from "./useSessionsList";

interface SessionAgentStateContextValue {
  agentStates: Record<string, SessionAgentState>;
  /** The Sessions surface reports the session it has open: opening one retires its sticky "Done · your turn". */
  setOpenSessionId: (id: string | undefined) => void;
}

const SessionAgentStateContext = createContext<SessionAgentStateContextValue | undefined>(undefined);

/**
 * The one live fold of every session's agent state, mounted at App level so it
 * outlives the Sessions surface: the dock badge counts "Done · your turn" and
 * "Needs approval" while Settings is showing, and the rail reads the very same
 * states, so the two cannot disagree (and there is one stream subscription and
 * one sticky `done`, not two that drift).
 */
export function SessionAgentStateProvider({ children }: { children: ReactNode }) {
  const { sessions } = useSessionsList();
  const [openSessionId, setOpenSessionId] = useState<string>();
  const fadeMs = delegateFadeMs(useDelegateSettings(router).fade);
  const agentStates = useSessionAgentState(sessions, openSessionId, fadeMs);
  const value = useMemo(() => ({ agentStates, setOpenSessionId }), [agentStates]);
  return <SessionAgentStateContext.Provider value={value}>{children}</SessionAgentStateContext.Provider>;
}

export function useSessionAgentStates(): SessionAgentStateContextValue {
  const value = useContext(SessionAgentStateContext);
  if (!value) throw new Error("useSessionAgentStates needs a SessionAgentStateProvider above it");
  return value;
}
