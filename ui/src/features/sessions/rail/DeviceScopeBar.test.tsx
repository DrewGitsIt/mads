import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getMeshSnapshot, refreshPeers, resetMeshForTests, setMeshScope } from "../../../router/mesh";
import type { PeerStatus } from "../../../router/types";
import { DeviceScopeBar } from "./DeviceScopeBar";

const peer = (over: Partial<PeerStatus> = {}): PeerStatus => ({
  id: "per_1",
  name: "pop-os",
  mesh_url: "http://pop-os.ts.net:17380",
  created_at: "",
  updated_at: "",
  reachability: "connected",
  ...over,
});

function servePeers(peers: PeerStatus[]) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(peers), { status: 200 })),
  );
}

describe("DeviceScopeBar", () => {
  beforeEach(() => {
    localStorage.clear();
    resetMeshForTests();
  });
  afterEach(() => {
    resetMeshForTests();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("isn't there on a single-device install", async () => {
    servePeers([]);
    const { container } = render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    expect(container.innerHTML).toBe("");
  });

  it("isn't there when every device is hidden", async () => {
    servePeers([peer({ hidden: true })]);
    const { container } = render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    expect(container.innerHTML).toBe("");
  });

  it("offers This device, All devices and each device, and switches", async () => {
    servePeers([peer(), peer({ id: "per_2", name: "spark", reachability: "unreachable" })]);
    render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    const trigger = screen.getByRole("button", { name: "Show sessions from: This device" });
    fireEvent.click(trigger);
    const items = screen.getAllByRole("menuitemradio").map((i) => i.textContent);
    expect(items).toEqual(["This device", "All devices", "pop-os", "sparkoffline"]);
    fireEvent.click(screen.getByRole("menuitemradio", { name: /pop-os/ }));
    expect(getMeshSnapshot().scope).toBe("peer:pop-os");
    expect(screen.getByRole("button", { name: "Show sessions from: pop-os" })).toBeTruthy();
  });

  it("falls back to This device when the chosen device is gone", async () => {
    localStorage.setItem("mads.mesh.scope", "peer:old-box");
    resetMeshForTests();
    servePeers([peer()]);
    render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    expect(screen.getByRole("button", { name: "Show sessions from: This device" })).toBeTruthy();
  });

  // On All devices a device that can't be read stays in the key, cards or
  // not (its sessions may be the ones missing), with the reason.
  it("says which device is down, on All devices", async () => {
    localStorage.setItem("mads.mesh.scope", "all");
    resetMeshForTests();
    servePeers([peer({ reachability: "unreachable", reason: "connection refused" })]);
    render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    const key = await screen.findByRole("button", { name: "pop-os: 0 sessions, offline. Show only these" });
    expect(key.getAttribute("title")).toContain("connection refused");
    expect(key.getAttribute("data-devices-down")).toBe("pop-os offline");
  });

  it("says a device isn't paired rather than offline", async () => {
    localStorage.setItem("mads.mesh.scope", "all");
    resetMeshForTests();
    servePeers([peer({ reachability: "unpaired", reason: "no key is pinned for pop-os" })]);
    render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    const key = await screen.findByRole("button", { name: /^pop-os: 0 sessions, not paired/ });
    expect(key.getAttribute("title")).toContain("no key is pinned");
  });

  it("says one chosen device's trouble in words", async () => {
    localStorage.setItem("mads.mesh.scope", "peer:pop-os");
    resetMeshForTests();
    servePeers([peer({ reachability: "unreachable", reason: "connection refused" })]);
    render(<DeviceScopeBar />);
    await act(() => refreshPeers());
    expect((await screen.findByText("pop-os offline")).getAttribute("title")).toContain("connection refused");
  });

  describe("the key (docs/MESH-MODE-DESIGN.md, Device identity)", () => {
    const fourPeers = [
      peer({ id: "per_a", name: "alpha" }),
      peer({ id: "per_b", name: "bravo" }),
      peer({ id: "per_c", name: "charlie" }),
      peer({ id: "per_d", name: "delta" }),
    ];

    beforeEach(() => {
      localStorage.setItem("mads.mesh.scope", "all");
      resetMeshForTests();
      servePeers(fourPeers);
    });

    const keys = () =>
      [...document.querySelectorAll("[data-device-key]")].map((k) => `${k.getAttribute("data-device-key")} ${k.textContent}`);

    it("lists the devices with cards, most first, and only on All devices", async () => {
      const { rerender } = render(<DeviceScopeBar counts={{ alpha: 1, charlie: 4, bravo: 1 }} />);
      await act(() => refreshPeers());
      expect(keys()).toEqual(["charlie 4", "alpha 1", "bravo 1"]);
      act(() => setMeshScope("self"));
      rerender(<DeviceScopeBar counts={{ alpha: 1, charlie: 4, bravo: 1 }} />);
      expect(keys()).toEqual([]);
    });

    it("picks a device out on hover and focus, and shows only it on a click", async () => {
      const onSpot = vi.fn();
      render(<DeviceScopeBar counts={{ alpha: 2, bravo: 1 }} onSpot={onSpot} />);
      await act(() => refreshPeers());
      const alpha = screen.getByRole("button", { name: "alpha: 2 sessions. Show only these" });
      fireEvent.mouseEnter(alpha);
      expect(onSpot).toHaveBeenLastCalledWith("alpha");
      fireEvent.mouseLeave(alpha.parentElement!);
      expect(onSpot).toHaveBeenLastCalledWith(undefined);
      fireEvent.focus(screen.getByRole("button", { name: /^bravo/ }));
      expect(onSpot).toHaveBeenLastCalledWith("bravo");
      fireEvent.click(alpha);
      expect(getMeshSnapshot().scope).toBe("peer:alpha");
      expect(onSpot).toHaveBeenLastCalledWith(undefined);
    });

    it("shows what fits and puts the rest behind +N, which opens the dropdown", async () => {
      // jsdom lays nothing out: a key with 116px of room, 40px entries side
      // by side (no gap, as jsdom computes none), a 30px +N.
      vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(function (this: HTMLElement) {
        return this.getAttribute("aria-label") === "Devices in the list" ? 116 : 0;
      });
      vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
        return this.textContent?.startsWith("+") ? 30 : 40;
      });
      vi.spyOn(HTMLElement.prototype, "offsetLeft", "get").mockImplementation(function (this: HTMLElement) {
        return [...(this.parentElement?.children ?? [])].indexOf(this) * 40;
      });
      render(<DeviceScopeBar counts={{ alpha: 4, bravo: 3, charlie: 2, delta: 1 }} />);
      await act(() => refreshPeers());
      // Two entries (to 80px) and +N (30) fit in 116; a third wouldn't.
      expect(keys()).toEqual(["alpha 4", "bravo 3"]);
      const more = screen.getByRole("button", { name: "2 more devices: open the list" });
      expect(more.getAttribute("aria-haspopup")).toBe("menu");
      fireEvent.click(more);
      expect(more.getAttribute("aria-expanded")).toBe("true");
      const items = screen.getAllByRole("menuitemradio").map((i) => i.textContent);
      expect(items).toEqual(["This device", "All devices", "alpha4", "bravo3", "charlie2", "delta1"]);
    });

    it("lets a picked-out device go when its entry does", async () => {
      const onSpot = vi.fn();
      const { rerender } = render(<DeviceScopeBar counts={{ alpha: 2 }} spotDevice="alpha" onSpot={onSpot} />);
      await act(() => refreshPeers());
      onSpot.mockClear();
      rerender(<DeviceScopeBar counts={{ alpha: 3 }} spotDevice="alpha" onSpot={onSpot} />);
      expect(onSpot).not.toHaveBeenCalled(); // still in the key: kept
      rerender(<DeviceScopeBar counts={{}} spotDevice="alpha" onSpot={onSpot} />);
      expect(onSpot).toHaveBeenLastCalledWith(undefined);
    });
  });
});
