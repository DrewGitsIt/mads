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
    const three = [
      peer({ id: "per_a", name: "alpha" }),
      peer({ id: "per_b", name: "bravo" }),
      peer({ id: "per_c", name: "charlie" }),
      peer({ id: "per_d", name: "delta" }),
    ];

    beforeEach(() => {
      localStorage.setItem("mads.mesh.scope", "all");
      resetMeshForTests();
      servePeers(three);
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
      // jsdom lays nothing out: a 200px row, an 80px dropdown, 40px entries, a 30px +N.
      const width = (el: HTMLElement) =>
        el.dataset.deviceScope ? 200 : el.getAttribute("aria-haspopup") ? 80 : el.textContent?.startsWith("+") ? 30 : 40;
      vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(function (this: HTMLElement) {
        return width(this);
      });
      vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
        return width(this);
      });
      render(<DeviceScopeBar counts={{ alpha: 4, bravo: 3, charlie: 2, delta: 1 }} />);
      await act(() => refreshPeers());
      // 116px of room: +N (30) and two entries (42 each with the gap).
      expect(keys()).toEqual(["alpha 4", "bravo 3"]);
      fireEvent.click(screen.getByRole("button", { name: "2 more devices: open the list" }));
      const items = screen.getAllByRole("menuitemradio").map((i) => i.textContent);
      expect(items).toEqual(["This device", "All devices", "alpha4", "bravo3", "charlie2", "delta1"]);
    });
  });
});
