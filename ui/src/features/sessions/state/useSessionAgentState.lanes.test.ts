import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useSessionAgentState } from "./useSessionAgentState";
import { getPeerLaneForTests, resetEventsBusForTests } from "../../../router/events";
import { refreshPeers, resetMeshForTests, setMeshScope } from "../../../router/mesh";
import { router } from "../../../router/client";
import { FakeEventSource } from "../../../router/testFakeEventSource";
import type { Delegate, PeerStatus, Session } from "../../../router/types";

// Mesh mode, the rail: another device's sessions get their live state from
// that device's lane on this window's one connection, and their seeds from
// that device, behind that lane's barrier.

const peerRow = (name: string, extra: Partial<PeerStatus> = {}): PeerStatus => ({
  id: `per_${name}`,
  name,
  mesh_url: `http://${name}:17380`,
  reachability: "connected",
  created_at: "",
  updated_at: "",
  ...extra,
});

const remoteSession = (id: string, peer: string, extra: Partial<Session> = {}): Session => ({
  id,
  name: id,
  activity: "active",
  created_at: "2026-09-28T09:00:00Z",
  updated_at: "2026-09-28T09:00:00Z",
  host: { name: peer, self: false, reachable: true },
  ...extra,
});

const running = (sessionId: string, harnessId: string): Delegate => ({
  id: `dlg_${harnessId}`,
  session_id: sessionId,
  harness_id: harnessId,
  state: "running",
  runs: 1,
  started_at: "2026-09-28T09:30:00Z",
  created_at: "2026-09-28T09:30:00Z",
  updated_at: "2026-09-28T09:30:00Z",
});

interface Stub {
  /** Paths fetched, in order. */
  seen: string[];
  /** Answers the held head read of `peer`. */
  answerHead: (peer: string, seq: number) => void;
}

/**
 * GET /peers lists `peers`; every peer's events head is held until
 * answered; `routes` answer anything else by path (default []).
 */
function stub(peers: PeerStatus[], routes: Record<string, unknown> = {}): Stub {
  const seen: string[] = [];
  const held = new Map<string, (r: Response) => void>();
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input);
      seen.push(url.pathname);
      if (url.pathname === "/peers") return new Response(JSON.stringify(peers), { status: 200 });
      if (url.pathname === "/events/head") return new Response(JSON.stringify({ seq: 50 }), { status: 200 });
      const m = /^\/peers\/([^/]+)\/events\/head$/.exec(url.pathname);
      if (m) return new Promise<Response>((r) => held.set(decodeURIComponent(m[1]), r));
      return new Response(JSON.stringify(routes[url.pathname] ?? []), { status: 200 });
    }),
  );
  return {
    seen,
    answerHead: (peer, seq) => held.get(peer)?.(new Response(JSON.stringify({ seq }), { status: 200 })),
  };
}

const settle = () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
  });

const eventSources = () => FakeEventSource.instances.filter((s) => !s.closed);

describe("useSessionAgentState — other devices' sessions", () => {
  beforeEach(async () => {
    resetMeshForTests();
    resetEventsBusForTests(); // heads are read, as in production
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });

  afterEach(() => {
    resetMeshForTests();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function showAll() {
    await act(async () => {
      await refreshPeers();
      setMeshScope("all");
    });
  }

  it("reads a peer's delegates and approvals only behind its lane's head, then follows its lane", async () => {
    const peers = [peerRow("thinkpad")];
    const s = stub(peers, {
      "/peers/thinkpad/delegates": [running("ses_r", "h1")],
      "/sessions/ses_r/permission-requests": [{ id: "req_1", tool: "Bash", status: "pending" }],
    });
    await showAll();
    const sessions = [remoteSession("ses_r", "thinkpad")];
    const { result } = renderHook(() => useSessionAgentState(sessions));
    await settle();
    expect(s.seen).toContain("/peers/thinkpad/events/head");
    // Not before the lane's head is in: a read before the cursor is fixed
    // leaves a gap.
    expect(s.seen).not.toContain("/peers/thinkpad/delegates");
    expect(s.seen).not.toContain("/sessions/ses_r/permission-requests");
    // Never the window-wide approvals read through the mesh: it isn't exposed.
    expect(s.seen).not.toContain("/peers/thinkpad/permission-requests");

    s.answerHead("thinkpad", 9);
    await settle();
    const ordered = s.seen.indexOf("/peers/thinkpad/events/head");
    expect(s.seen.indexOf("/peers/thinkpad/delegates")).toBeGreaterThan(ordered);
    await waitFor(() => expect(result.current.ses_r?.subagents).toBe(1));
    expect(result.current.ses_r?.awaitingTool).toBe("Bash");

    // One connection, the lane on it from the head just read.
    const open = eventSources();
    expect(open).toHaveLength(1);
    const url = new URL(open[0].url);
    expect(url.pathname).toBe("/events");
    expect(url.searchParams.get("peers")).toBe("thinkpad:9");

    // The delegate finishing arrives on the lane.
    act(() => {
      open[0].emit(
        "peer-lane.event",
        JSON.stringify({
          peer: "thinkpad",
          envelope: {
            seq: 10,
            timestamp: "2026-09-28T09:40:00Z",
            type: "session.delegate_changed",
            actor: "agent",
            session_id: "ses_r",
            payload: { ...running("ses_r", "h1"), state: "completed", ended_at: new Date().toISOString() },
          },
        }),
      );
    });
    expect(result.current.ses_r?.subagents).toBe(0);
    expect(result.current.ses_r?.delegates?.map((d) => d.state)).toEqual(["completed"]);
  });

  it("follows only the device in scope, and lets a lane go when its device leaves the view", async () => {
    const peers = [peerRow("thinkpad"), peerRow("alexs-mac"), peerRow("hidden-box", { hidden: true }), peerRow("dark", { reachability: "unreachable" })];
    const s = stub(peers);
    await showAll();
    const { rerender } = renderHook(() => useSessionAgentState([]));
    await settle();
    const heads = () => s.seen.filter((p) => /^\/peers\/.*\/events\/head$/.test(p)).sort();
    expect(heads()).toEqual(["/peers/alexs-mac/events/head", "/peers/thinkpad/events/head"]);

    s.answerHead("thinkpad", 1);
    s.answerHead("alexs-mac", 1);
    await settle();
    expect(new URL(eventSources()[0].url).searchParams.get("peers")).toBe("alexs-mac:1,thinkpad:1");

    const before = FakeEventSource.instances.length;
    act(() => setMeshScope("peer:thinkpad"));
    rerender();
    await settle();
    // Leaving the view never reconnects to narrow: alexs-mac is only left
    // out of the next connection.
    expect(FakeEventSource.instances.length).toBe(before);
    expect(getPeerLaneForTests("alexs-mac")?.state).toBe("live");
    act(() => setMeshScope("self"));
    rerender();
    await settle();
    expect(FakeEventSource.instances.length).toBe(before);
  });

  it("reads remote sessions' approvals two at a time, and asks again for one that failed", async () => {
    const peers = [peerRow("thinkpad")];
    const s = stub(peers);
    await showAll();
    let inFlight = 0;
    let most = 0;
    const asked: string[] = [];
    vi.spyOn(router, "getPermissionRequests").mockImplementation(async (id: string) => {
      asked.push(id);
      inFlight++;
      most = Math.max(most, inFlight);
      await new Promise((r) => setTimeout(r, 5));
      inFlight--;
      if (id === "ses_3" && asked.filter((a) => a === id).length === 1) throw new Error("502");
      return [];
    });
    const ten = Array.from({ length: 10 }, (_, i) => remoteSession(`ses_${i}`, "thinkpad"));
    const { rerender } = renderHook(({ list }) => useSessionAgentState(list), { initialProps: { list: ten } });
    await settle();
    s.answerHead("thinkpad", 1);
    await waitFor(() => expect(asked).toHaveLength(10));
    expect(most).toBe(2);
    // The next run (the list changed) asks again for the one that failed,
    // and for the new one; never again for the rest.
    rerender({ list: [...ten, remoteSession("ses_new", "thinkpad")] });
    await waitFor(() => expect(asked).toHaveLength(12));
    expect(asked.slice(10).sort()).toEqual(["ses_3", "ses_new"]);
  });
});
