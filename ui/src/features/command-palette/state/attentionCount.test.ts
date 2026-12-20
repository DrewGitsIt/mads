import { describe, expect, it } from "vitest";
import { attentionCount } from "./attentionCount";
import { WORKING_STALE_AFTER_MS, type SessionAgentState } from "../../sessions/rail/railGroups";
import type { Session } from "../../../router/types";

const NOW = Date.parse("2026-12-20T12:00:00Z");

function makeSession(overrides: Partial<Session>): Session {
  return {
    id: "s1",
    name: "session",
    activity: "active",
    created_at: "2026-07-01T00:00:00Z",
    updated_at: "2026-07-01T00:00:00Z",
    ...overrides,
  };
}

function agent(overrides: Partial<SessionAgentState>): SessionAgentState {
  return { subagents: 0, ...overrides };
}

const count = (
  sessions: Session[],
  agentStates: Record<string, SessionAgentState> = {},
  openTaskCounts: Record<string, { running: number; ready: number; blocked: number }> = {},
) => attentionCount(sessions, agentStates, openTaskCounts, NOW);

describe("attentionCount", () => {
  it("is 0 when no sessions need attention", () => {
    expect(count([makeSession({ id: "s1", activity: "active" })])).toBe(0);
  });

  it("counts a session parked on an approval", () => {
    expect(count([makeSession({})], { s1: agent({ awaitingSince: "2026-12-20T11:59:00Z" }) })).toBe(1);
  });

  it("counts a crashed session", () => {
    expect(count([makeSession({})], { s1: agent({ crashed: true }) })).toBe(1);
  });

  it("counts a stalled session but not a recently active one", () => {
    const stale = new Date(NOW - WORKING_STALE_AFTER_MS - 1000).toISOString();
    const fresh = new Date(NOW - 1000).toISOString();
    const sessions = [makeSession({ id: "s1" }), makeSession({ id: "s2" })];
    expect(
      count(sessions, {
        s1: agent({ workingSince: stale, lastHeardAt: stale }),
        s2: agent({ workingSince: fresh, lastHeardAt: fresh }),
      }),
    ).toBe(1);
  });

  it("counts a sleeping session with blocked work, not one with only running/ready work", () => {
    const sessions = [
      makeSession({ id: "s1", activity: "inactive" }),
      makeSession({ id: "s2", activity: "inactive" }),
      makeSession({ id: "s3", activity: "inactive" }),
    ];
    expect(
      count(sessions, {}, {
        s1: { running: 0, ready: 0, blocked: 2 },
        s2: { running: 3, ready: 2, blocked: 0 },
      }),
    ).toBe(1);
  });

  it("never counts an active session for blocked work alone", () => {
    expect(count([makeSession({})], {}, { s1: { running: 0, ready: 0, blocked: 5 } })).toBe(0);
  });

  it("counts a plain Done · your turn", () => {
    expect(count([makeSession({})], { s1: agent({ done: true }) })).toBe(1);
  });

  it("does not count Done · subagents waiting or Done · waiting on processes", () => {
    const sessions = [makeSession({ id: "s1" }), makeSession({ id: "s2" })];
    expect(
      count(sessions, {
        s1: agent({ done: true, waitingSubagents: 1 }),
        s2: agent({ done: true, background: 1 }),
      }),
    ).toBe(0);
  });

  it("does not count working or idle sessions", () => {
    const sessions = [makeSession({ id: "s1" }), makeSession({ id: "s2" })];
    expect(count(sessions, { s1: agent({ workingSince: "2026-12-20T11:59:00Z" }) })).toBe(0);
    expect(count(sessions)).toBe(0);
  });

  it("counts a remote session the same as a local one", () => {
    const sessions = [makeSession({ id: "r1", host: { name: "peer-a", self: false, peer_id: "p1", reachable: true } }), makeSession({ id: "s2" })];
    expect(count(sessions, { r1: agent({ done: true }) })).toBe(1);
  });
});
