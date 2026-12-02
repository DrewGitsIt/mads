import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { refreshPeers, resetMeshForTests, setMeshScope } from "../../../router/mesh";
import type { PeerStatus, Session } from "../../../router/types";
import { palettes } from "../../../tokens/palettes";
import { SessionRail } from "./SessionRail";

const FP = "ZKLYCEWKDO64V6WCGGZZUI64JWTYN37YCR6E44VZQB3YLL7OJC5Q";

const session = (over: Partial<Session>): Session => ({
  id: "s1",
  name: "session",
  activity: "active",
  provider: "claude-code",
  created_at: "2026-07-01T00:00:00Z",
  updated_at: "2026-07-01T00:00:00Z",
  last_turn_at: "2026-07-01T00:00:00Z",
  ...over,
});

const tower: PeerStatus = {
  id: "per_tower",
  name: "tower",
  fingerprint: FP,
  remote: { palette: "synthwave" },
  mesh_url: "http://tower:17380",
  created_at: "",
  updated_at: "",
  reachability: "connected",
};

const card = (name: string) => screen.getByText(name).closest("[data-rail-card]") as HTMLElement;

// docs/MESH-MODE-DESIGN.md, "Device identity": the card ends with the agent
// mark, then (for another device's session) that device's sigil.
describe("SessionRail device marks", () => {
  beforeEach(() => {
    resetMeshForTests();
    document.documentElement.dataset.theme = "dark";
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify([tower]), { status: 200 })));
  });
  afterEach(() => {
    resetMeshForTests();
    vi.unstubAllGlobals();
    delete document.documentElement.dataset.theme;
  });

  it("reads 'claude code on tower': the agent mark, then the device's sigil in its palette", async () => {
    render(
      <SessionRail
        sessions={[
          session({ id: "r", name: "remote one", host: { name: "tower", self: false, peer_id: "per_tower", reachable: true } }),
          session({ id: "l", name: "local one", host: { name: "mac", self: true, reachable: true } }),
        ]}
        openTaskCounts={{}}
      />,
    );
    await act(() => refreshPeers());
    const remote = card("remote one");
    const ident = remote.querySelector('[class*="ident"]')!;
    const marks = [...ident.children];
    expect(marks.map((m) => m.getAttribute("aria-label") ?? m.getAttribute("data-rail-host"))).toEqual(["claude-code", "tower"]);
    const host = remote.querySelector('[data-rail-host="tower"]')!;
    expect(host.getAttribute("title")).toBe("Runs on tower");
    expect(host.textContent).toBe("tower"); // for a screen reader; the sigil is aria-hidden
    expect(host.querySelector("svg > rect")!.getAttribute("fill")).toBe(palettes.synthwave.dark.accent);
    // Not in the status line's live region: a state change doesn't re-announce it.
    expect(remote.querySelector('[role="status"] [data-rail-host]')).toBeNull();
    // This device's sessions carry no sigil.
    expect(card("local one").querySelector("[data-rail-host]")).toBeNull();
    expect(card("local one").querySelector('[aria-label="claude-code"]')).toBeTruthy();
  });

  it("dims every other card while a device is picked out from the key", async () => {
    render(
      <SessionRail
        sessions={[
          session({ id: "r", name: "remote one", host: { name: "tower", self: false, peer_id: "per_tower", reachable: true } }),
          session({ id: "l", name: "local one", host: { name: "mac", self: true, reachable: true } }),
        ]}
        openTaskCounts={{}}
      />,
    );
    await act(() => refreshPeers());
    act(() => setMeshScope("all"));
    const key = screen.getByRole("button", { name: "tower: 1 session. Show only these" });
    const dimmed = () => ["remote one", "local one"].filter((n) => /spotDim/.test(card(n).className));
    expect(dimmed()).toEqual([]);
    fireEvent.mouseEnter(key);
    expect(dimmed()).toEqual(["local one"]);
    fireEvent.mouseLeave(key.parentElement!);
    expect(dimmed()).toEqual([]);
  });

  it("fades the sigil and says so when the device isn't answering", async () => {
    render(
      <SessionRail
        sessions={[session({ id: "r", name: "remote one", host: { name: "tower", self: false, peer_id: "per_tower", reachable: false } })]}
        openTaskCounts={{}}
      />,
    );
    await act(() => refreshPeers());
    const host = card("remote one").querySelector('[data-rail-host="tower"]')!;
    expect(host.getAttribute("title")).toBe("tower isn't answering — this is its last-known state");
    expect(host.querySelector("[data-device-sigil]")!.className).toMatch(/stale/);
  });
});
