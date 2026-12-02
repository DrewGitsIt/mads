import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { HostScopeProvider } from "../../../router/hostScope";
import { refreshPeers, resetMeshForTests } from "../../../router/mesh";
import type { PeerStatus, SessionHost } from "../../../router/types";
import { palettes } from "../../../tokens/palettes";
import { useDeviceFrame } from "./useDeviceFrame";

const tower: PeerStatus = {
  id: "per_tower",
  name: "tower",
  fingerprint: "ZKLYCEWKDO64V6WCGGZZUI64JWTYN37YCR6E44VZQB3YLL7OJC5Q",
  remote: { palette: "lagoon" },
  mesh_url: "http://tower:17380",
  created_at: "",
  updated_at: "",
  reachability: "connected",
};

function Probe() {
  const frame = useDeviceFrame();
  return <div data-testid="frame" data-name={frame?.name ?? ""} style={frame?.style} />;
}

const frameOf = (host: SessionHost | undefined) => {
  const { container } = render(
    <HostScopeProvider host={host}>
      <Probe />
    </HostScopeProvider>,
  );
  return container.querySelector<HTMLElement>('[data-testid="frame"]')!;
};

describe("useDeviceFrame", () => {
  beforeEach(() => {
    resetMeshForTests();
    document.documentElement.dataset.theme = "light";
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify([tower]), { status: 200 })));
  });
  afterEach(() => {
    resetMeshForTests();
    vi.unstubAllGlobals();
    delete document.documentElement.dataset.theme;
  });

  it("frames another device's session in that device's colour", async () => {
    await act(() => refreshPeers());
    const el = frameOf({ name: "tower", self: false, peer_id: "per_tower", reachable: true });
    expect(el.dataset.name).toBe("tower");
    expect(el.style.getPropertyValue("--device-frame")).toBe(palettes.lagoon.light.accent);
    expect(el.style.getPropertyValue("--device-frame-ink")).toBe(palettes.lagoon.light.accentInk);
  });

  it("leaves this device's sessions unframed", async () => {
    await act(() => refreshPeers());
    expect(frameOf({ name: "mac", self: true, reachable: true }).dataset.name).toBe("");
    expect(frameOf(undefined).dataset.name).toBe("");
  });
});
