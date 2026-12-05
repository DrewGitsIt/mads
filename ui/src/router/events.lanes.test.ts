import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  getBusHealth,
  getEventsCursorForTests,
  getIncompatiblePeers,
  getPeerLaneForTests,
  peerEventsReady,
  resetEventsBusForTests,
  resumePeerBuses,
  subscribeToBusHealth,
  subscribeToEvents,
} from "./events";
import { recordSessionHosts } from "./sessionHosts";
import { resetMeshForTests } from "./mesh";
import { FakeEventSource } from "./testFakeEventSource";
import type { Envelope, Session } from "./types";

// Peer lanes (THE CONTRACT in router/events.ts, "Peer lanes"): a peer's
// whole log riding this device's one connection, each lane with its own
// head read, cursor, barrier and state.

function envelope(seq: number, type: string, sessionId: string): Envelope {
  return { seq, timestamp: new Date().toISOString(), type, actor: "user", session_id: sessionId };
}

const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
};

type Head = number | Response | (() => Promise<Response>);

/** Answers head reads per path; everything else []. Records each head read. */
function stubHeads(heads: Record<string, Head>) {
  const seen: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input);
      seen.push(url.pathname);
      const h = heads[url.pathname];
      if (h === undefined) return new Response("[]", { status: 200 });
      if (typeof h === "number") return new Response(JSON.stringify({ seq: h }), { status: 200 });
      if (typeof h === "function") return h();
      return h.clone();
    }),
  );
  return seen;
}

const json = (status: number, body: object) => new Response(JSON.stringify(body), { status });
const local = () => FakeEventSource.instances.filter((s) => new URL(s.url).pathname === "/events");
const latest = () => local()[local().length - 1];
const lanesOf = (s: FakeEventSource) => new URL(s.url).searchParams.get("peers");

function laneFrame(source: FakeEventSource, peer: string, env: Envelope) {
  source.emit("peer-lane.event", JSON.stringify({ peer, envelope: env }));
}

function statusFrame(source: FakeEventSource, peer: string, state: string, code?: string) {
  source.emit("peer-lane.status", JSON.stringify({ peer, state, code }));
}

describe("peer lanes", () => {
  const cleanups: (() => void)[] = [];
  const sub = (...args: Parameters<typeof subscribeToEvents>) => {
    const off = subscribeToEvents(...args);
    cleanups.push(off);
    return off;
  };

  beforeEach(() => {
    resetMeshForTests();
    resetEventsBusForTests(); // heads are read, as in production
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
  });

  afterEach(() => {
    for (const c of cleanups.splice(0)) c();
    resetMeshForTests();
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("a lane joins the connection only once its head answered: one widen, from every cursor", async () => {
    let answer!: (r: Response) => void;
    const seen = stubHeads({ "/events/head": 40, "/peers/thinkpad/events/head": () => new Promise((r) => (answer = r)) });
    sub({ types: ["session.created"] }, () => {});
    const got: number[] = [];
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, (e) => got.push(e.seq));
    let ready = false;
    void peerEventsReady("thinkpad").then(() => (ready = true));
    await flush();
    expect(seen).toContain("/peers/thinkpad/events/head");
    // The local connection opened without the lane: its head hasn't answered.
    expect(local()).toHaveLength(1);
    expect(lanesOf(local()[0])).toBeNull();
    expect(new URL(local()[0].url).searchParams.has("peer_types")).toBe(false);
    expect(ready).toBe(false);

    answer(json(200, { seq: 7 }));
    await flush();
    expect(ready).toBe(true);
    expect(local()).toHaveLength(2);
    expect(local()[0].closed).toBe(true);
    const url = new URL(latest().url);
    expect(url.searchParams.get("since")).toBe("40");
    expect(url.searchParams.get("types")).toBe("session.created");
    expect(url.searchParams.get("peers")).toBe("thinkpad:7");
    expect(url.searchParams.get("peer_types")).toBe("session.agent_state");

    // Its log's seqs, not this device's: 8 is new on thinkpad's log.
    laneFrame(latest(), "thinkpad", envelope(8, "session.agent_state", "ses_r"));
    expect(got).toEqual([8]);
    expect(getPeerLaneForTests("thinkpad")?.cursor).toBe(8);
    expect(getEventsCursorForTests()).toBe(40);
  });

  it("lanes admitted together share one reconnect", async () => {
    const answers: ((r: Response) => void)[] = [];
    stubHeads({
      "/events/head": 1,
      "/peers/thinkpad/events/head": () => new Promise((r) => answers.push(r)),
      "/peers/alexs-mac/events/head": () => new Promise((r) => answers.push(r)),
    });
    sub({ types: ["session.created"] }, () => {});
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    sub({ peer: "alexs-mac", types: ["session.delegate_changed"] }, () => {});
    await flush();
    expect(local()).toHaveLength(1);
    answers[0](json(200, { seq: 3 }));
    await new Promise((r) => setTimeout(r, 20)); // the second head is a beat behind
    answers[1](json(200, { seq: 9 }));
    await flush();
    expect(local()).toHaveLength(2);
    const url = new URL(latest().url);
    expect(url.searchParams.get("peers")).toBe("alexs-mac:9,thinkpad:3");
    expect(url.searchParams.get("peer_types")?.split(",").sort()).toEqual(["session.agent_state", "session.delegate_changed"]);
  });

  it("a lane's frames are deduped against its own cursor and reach only its subscribers, by type", async () => {
    // The local log unchanged at every recheck: the head is the cursor.
    stubHeads({
      "/events/head": async () => json(200, { seq: getEventsCursorForTests() ?? 100 }),
      "/peers/thinkpad/events/head": 5,
      "/peers/alexs-mac/events/head": 5,
    });
    const localGot: number[] = [];
    const tp: string[] = [];
    const mac: string[] = [];
    sub({ types: ["session.agent_state"] }, (e) => localGot.push(e.seq));
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, (e) => tp.push(`${e.seq}:${e.session_id}`));
    sub({ peer: "alexs-mac", types: ["session.agent_state"] }, (e) => mac.push(`${e.seq}`));
    await flush();
    const s = latest();
    expect(lanesOf(s)).toBe("alexs-mac:5,thinkpad:5");
    laneFrame(s, "thinkpad", envelope(5, "session.agent_state", "ses_a")); // at the cursor: delivered already
    laneFrame(s, "thinkpad", envelope(6, "session.agent_state", "ses_a"));
    laneFrame(s, "thinkpad", envelope(6, "session.agent_state", "ses_a")); // a repeat
    laneFrame(s, "thinkpad", envelope(7, "session.crashed", "ses_a")); // nobody's type
    laneFrame(s, "alexs-mac", envelope(6, "session.agent_state", "ses_b")); // the same seq on another log is new
    laneFrame(s, "nobody", envelope(9, "session.agent_state", "ses_c")); // not a lane here
    s.emit("session.agent_state", JSON.stringify(envelope(101, "session.agent_state", "ses_l")));
    expect(tp).toEqual(["6:ses_a"]);
    expect(mac).toEqual(["6"]);
    expect(localGot).toEqual([101]);
    expect(getPeerLaneForTests("thinkpad")?.cursor).toBe(7);
    expect(getEventsCursorForTests()).toBe(101);

    // A drop reconnects with every cursor.
    s.simulateError();
    await vi.waitFor(() => expect(local().length).toBeGreaterThan(1), { timeout: 3000 });
    const again = new URL(latest().url);
    expect(again.searchParams.get("since")).toBe("101");
    expect(again.searchParams.get("peers")).toBe("alexs-mac:6,thinkpad:7");
  });

  it.each([
    ["an older peer (404)", new Response("404 page not found", { status: 404 }), "unavailable"],
    ["an older Mesh Service (403 not_exposed)", json(403, { code: "not_exposed" }), "unavailable"],
    ["a refusing host (403 no_access)", json(403, { code: "no_access" }), "paused"],
  ])("%s stays out of the URL, its barrier open, rechecked by head read alone", async (_name, answer, state) => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.spyOn(console, "warn").mockImplementation(() => {});
    vi.useFakeTimers();
    const seen = stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": answer });
    sub({ types: ["session.created"] }, () => {});
    await vi.advanceTimersByTimeAsync(0);
    local()[0].emit("open", "");
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    let ready = false;
    void peerEventsReady("thinkpad").then(() => (ready = true));
    await vi.advanceTimersByTimeAsync(0);
    expect(ready).toBe(true);
    expect(getPeerLaneForTests("thinkpad")?.state).toBe(state);
    expect(getIncompatiblePeers().has("thinkpad")).toBe(state === "unavailable");
    expect(local()).toHaveLength(1);
    expect(lanesOf(local()[0])).toBeNull();
    expect(getBusHealth().state).toBe("live");

    const heads = () => seen.filter((p) => p === "/peers/thinkpad/events/head").length;
    expect(heads()).toBe(1);
    // An unavailable peer is rechecked every 30 s; a refusing one only on
    // resume or every 5 min.
    await vi.advanceTimersByTimeAsync(31_000);
    expect(heads()).toBe(state === "unavailable" ? 2 : 1);
    if (state === "paused") {
      resumePeerBuses("alexs-mac"); // another peer's resume: nothing
      await vi.advanceTimersByTimeAsync(0);
      expect(heads()).toBe(1);
      resumePeerBuses("thinkpad");
      await vi.advanceTimersByTimeAsync(0);
      expect(heads()).toBe(2);
    }
    // Never a reconnect of the local connection on its account.
    expect(local()).toHaveLength(1);
  });

  it("a head that answers after a refusal admits the lane from that head, and its subscribers re-read", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    let head: Response = json(403, { code: "no_access" });
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": async () => head.clone() });
    const reseeds = vi.fn();
    sub({ types: ["session.created"] }, () => {});
    sub({ peer: "thinkpad", types: ["session.agent_state"], onReseed: reseeds }, () => {});
    await flush();
    expect(getPeerLaneForTests("thinkpad")?.state).toBe("paused");
    head = json(200, { seq: 30 });
    resumePeerBuses("thinkpad");
    await flush();
    expect(getPeerLaneForTests("thinkpad")).toEqual({ state: "live", cursor: 30 });
    expect(reseeds).toHaveBeenCalledTimes(1);
    expect(lanesOf(latest())).toBe("thinkpad:30");
  });

  it("the Router's own peer_not_found retries the head with backoff, the barrier still shut", async () => {
    let head: Response = json(404, { code: "peer_not_found" });
    const seen = stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": async () => head.clone() });
    sub({ types: ["session.created"] }, () => {});
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    let ready = false;
    void peerEventsReady("thinkpad").then(() => (ready = true));
    await flush();
    expect(ready).toBe(false);
    expect(getPeerLaneForTests("thinkpad")?.state).toBe("pending");
    expect(getIncompatiblePeers().has("thinkpad")).toBe(false);
    head = json(200, { seq: 4 });
    await vi.waitFor(() => expect(ready).toBe(true), { timeout: 3000 });
    expect(seen.filter((p) => p === "/peers/thinkpad/events/head").length).toBeGreaterThan(1);
    await vi.waitFor(() => expect(lanesOf(latest())).toBe("thinkpad:4"));
  });

  it("a peer the Router says is gone is not asked for its head before its removal can drop the lane", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0); // the backoff alone would retry at once
    const seen = stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    const heads = () => seen.filter((p) => p === "/peers/thinkpad/events/head").length;
    sub({ types: ["session.created"] }, () => {});
    const off = subscribeToEvents({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await vi.advanceTimersByTimeAsync(0);
    expect(heads()).toBe(1);
    statusFrame(latest(), "thinkpad", "unavailable", "peer_not_found");
    await vi.advanceTimersByTimeAsync(2000);
    expect(heads()).toBe(1);
    // The peer's removal reaches the window: the subscriber goes, and no
    // head read is ever made for the gone peer.
    off();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(heads()).toBe(1);
  });

  it("a peer the Router merely doesn't have yet is retried after the grace", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0);
    const seen = stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    const heads = () => seen.filter((p) => p === "/peers/thinkpad/events/head").length;
    sub({ types: ["session.created"] }, () => {});
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await vi.advanceTimersByTimeAsync(0);
    statusFrame(latest(), "thinkpad", "unavailable", "peer_not_found");
    await vi.advanceTimersByTimeAsync(3100);
    expect(heads()).toBe(2);
  });

  it("a status frame moves only its lane, and drops it from the URL lazily", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.spyOn(console, "warn").mockImplementation(() => {});
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2, "/peers/alexs-mac/events/head": 2 });
    sub({ types: ["session.created"] }, () => {});
    const mac: number[] = [];
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    sub({ peer: "alexs-mac", types: ["session.agent_state"] }, (e) => mac.push(e.seq));
    await flush();
    const s = latest();
    s.emit("open", "");
    const opened = local().length;
    expect(lanesOf(s)).toBe("alexs-mac:2,thinkpad:2");

    statusFrame(s, "thinkpad", "reconnecting", "stream_ended"); // the Router retrying: nothing to do
    expect(getPeerLaneForTests("thinkpad")?.state).toBe("live");
    statusFrame(s, "thinkpad", "unavailable", "not_exposed");
    expect(getPeerLaneForTests("thinkpad")?.state).toBe("unavailable");
    expect(getIncompatiblePeers().has("thinkpad")).toBe(true);
    expect(getPeerLaneForTests("alexs-mac")?.state).toBe("live");
    // No reconnect to drop it; the other lane keeps flowing.
    expect(local()).toHaveLength(opened);
    expect(s.closed).toBe(false);
    laneFrame(s, "alexs-mac", envelope(3, "session.agent_state", "ses_m"));
    expect(mac).toEqual([3]);
    expect(getBusHealth().state).toBe("live");

    // The next natural reconnect (a type widen) leaves it out.
    sub({ types: ["task.created"] }, () => {});
    expect(lanesOf(latest())).toBe("alexs-mac:3");

    // A refusal pauses its lane the same way.
    statusFrame(latest(), "alexs-mac", "refused", "no_access");
    expect(getPeerLaneForTests("alexs-mac")?.state).toBe("paused");
  });

  it("a peer whose head answers but whose stream the Router stops never flaps the connection", async () => {
    // One version behind: GET /events/head answers, but its /events
    // rejects a rail type, so the Router stops the lane every time.
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    vi.useFakeTimers();
    const seen = stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    sub({ types: ["session.created"] }, () => {});
    const reseeds = vi.fn();
    sub({ peer: "thinkpad", types: ["session.agent_state"], onReseed: reseeds }, () => {});
    await vi.advanceTimersByTimeAsync(0);
    const heads = () => seen.filter((p) => p === "/peers/thinkpad/events/head").length;
    const s = latest();
    expect(lanesOf(s)).toBe("thinkpad:2");
    const opened = local().length;
    statusFrame(s, "thinkpad", "unavailable", "validation_failed");
    expect(getPeerLaneForTests("thinkpad")?.state).toBe("unavailable");
    expect(getIncompatiblePeers().has("thinkpad")).toBe(true);
    // Stopped server-side: anything else claiming that lane is ignored.
    laneFrame(s, "thinkpad", envelope(3, "session.agent_state", "ses_r"));

    // Ten old recheck periods, and a wake: no head read, no reconnect.
    for (let i = 0; i < 9; i++) await vi.advanceTimersByTimeAsync(30_000);
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(0);
    expect(heads()).toBe(1);
    expect(local()).toHaveLength(opened);

    // The stop backoff's first recheck (5 min): the head answers, one widen.
    await vi.advanceTimersByTimeAsync(30_000);
    expect(heads()).toBe(2);
    expect(local()).toHaveLength(opened + 1);
    expect(lanesOf(latest())).toBe("thinkpad:2");
    // The head answering clears nothing: the mark holds until the lane works.
    expect(getIncompatiblePeers().has("thinkpad")).toBe(true);
    statusFrame(latest(), "thinkpad", "unavailable", "validation_failed");
    // The next is twice as far out: nothing in the next 9 minutes.
    await vi.advanceTimersByTimeAsync(9 * 60_000);
    expect(heads()).toBe(2);
    expect(local()).toHaveLength(opened + 1);
    expect(errors).toHaveBeenCalledTimes(1);
    expect(getIncompatiblePeers().has("thinkpad")).toBe(true);

    // The peer changing (a peer.* event) tries it now; once the lane has
    // stayed live a while, it's working again and the mark clears.
    resumePeerBuses("thinkpad");
    await vi.advanceTimersByTimeAsync(0);
    expect(heads()).toBe(3);
    expect(lanesOf(latest())).toBe("thinkpad:2");
    expect(reseeds).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(2 * 60_000);
    expect(getIncompatiblePeers().has("thinkpad")).toBe(false);
  });

  it("a head and a Router that disagree about the peer back off, not loop at the floor", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(1);
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    sub({ types: ["session.created"] }, () => {});
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await vi.advanceTimersByTimeAsync(0);
    const start = local().length;
    let answered = latest();
    for (let i = 0; i < 60; i++) {
      // Every connection that carries the lane: the Router has no such peer.
      if (latest() !== answered || i === 0) {
        answered = latest();
        if (lanesOf(answered)) statusFrame(answered, "thinkpad", "unavailable", "peer_not_found");
      }
      await vi.advanceTimersByTimeAsync(1000);
    }
    // 1 + 2 + 4 + 8 + 16 + 30 s: at most six in a minute, not one a second.
    expect(local().length - start).toBeLessThanOrEqual(6);
  });

  it("with only lanes subscribed, the local types match nothing rather than everything", async () => {
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await flush();
    const url = new URL(latest().url);
    expect(url.searchParams.get("types")).toBe("none.none");
    expect(url.searchParams.get("peers")).toBe("thinkpad:2");
  });

  it("lane traffic never moves BusHealth", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2, "/peers/old/events/head": new Response("", { status: 404 }) });
    const healths: string[] = [];
    cleanups.push(subscribeToBusHealth((h) => healths.push(h.state)));
    sub({ types: ["session.created"] }, () => {});
    await flush();
    latest().emit("open", "");
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    sub({ peer: "old", types: ["session.agent_state"] }, () => {});
    await flush();
    latest().emit("open", "");
    const before = [...healths];
    expect(getBusHealth().state).toBe("live");
    statusFrame(latest(), "thinkpad", "reconnecting", "peer_unreachable");
    laneFrame(latest(), "thinkpad", envelope(3, "session.agent_state", "ses_r"));
    statusFrame(latest(), "thinkpad", "unavailable", "not_found");
    expect(healths).toEqual(before);
  });

  it("a host change never moves a lane's subscriber onto a per-session bus", async () => {
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    sub({ types: ["session.created"] }, () => {});
    const got: string[] = [];
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, (e) => got.push(e.session_id!));
    await flush();
    recordSessionHosts([{ id: "ses_r", host: { name: "thinkpad", self: false, reachable: true } } as Session]);
    await flush();
    expect(FakeEventSource.instances.filter((s) => new URL(s.url).pathname.startsWith("/peers/"))).toHaveLength(0);
    laneFrame(latest(), "thinkpad", envelope(3, "session.agent_state", "ses_r"));
    expect(got).toEqual(["ses_r"]);
  });

  it("a lane at zero subscribers is never narrowed away: left out at the next reconnect", async () => {
    stubHeads({ "/events/head": 1, "/peers/thinkpad/events/head": 2 });
    sub({ types: ["session.created"] }, () => {});
    const off = subscribeToEvents({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await flush();
    const opened = local().length;
    off();
    expect(local()).toHaveLength(opened);
    sub({ types: ["task.created"] }, () => {});
    expect(lanesOf(latest())).toBeNull();
    // Back again: its cursor and readiness kept, widened in at once.
    sub({ peer: "thinkpad", types: ["session.agent_state"] }, () => {});
    await flush();
    expect(lanesOf(latest())).toBe("thinkpad:2");
  });

  it("refuses a peer subscription with a session id", () => {
    expect(() => subscribeToEvents({ peer: "thinkpad", sessionId: "ses_x", types: ["session.agent_state"] }, () => {})).toThrow();
    expect(() => subscribeToEvents({ peer: "", types: ["session.agent_state"] }, () => {})).toThrow();
  });
});
