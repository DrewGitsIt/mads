import type { CSSProperties } from "react";
import { useDeviceColours } from "../../../components/DeviceSigil/DeviceSigil";
import { useHostScope } from "../../../router/hostScope";
import { useMesh } from "../../../router/mesh";

export interface DeviceFrame {
  /** The device's name, for the frame's tab. */
  name: string;
  reachable: boolean;
  /** --device-frame and --device-frame-ink: the device's colour and the ink on it. */
  style: CSSProperties;
}

/**
 * The frame a session from another device sits in (docs/MESH-MODE-DESIGN.md,
 * "Device identity"): that device's colour, the same as its sigil, so it's
 * plain where your next message runs. Undefined on this device's sessions,
 * which are unframed.
 */
export function useDeviceFrame(): DeviceFrame | undefined {
  const host = useHostScope();
  const { peers } = useMesh();
  const peer = host && !host.self ? peers.find((p) => (host.peer_id ? p.id === host.peer_id : p.name === host.name)) : undefined;
  const { fill, ink } = useDeviceColours(peer?.remote?.palette);
  if (!host || host.self) return undefined;
  return {
    name: host.name,
    reachable: host.reachable,
    style: { "--device-frame": fill, "--device-frame-ink": ink } as CSSProperties,
  };
}
