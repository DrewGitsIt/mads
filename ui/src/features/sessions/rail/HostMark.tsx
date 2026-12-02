import { DeviceSigil } from "../../../components/DeviceSigil/DeviceSigil";
import { peerOfHost, useMesh } from "../../../router/mesh";
import type { SessionHost } from "../../../router/types";
import styles from "./SessionRail.module.css";

/**
 * Where a session from another device lives (docs/MESH-MODE-DESIGN.md,
 * "Device identity"): that device's sigil, after the agent mark, so the card
 * ends "claude code on tower". This device's sessions carry none: no mark
 * means here. The name is in words for a screen reader and the tooltip; the
 * sigil is the glance.
 */
export function HostMark({ host }: { host: SessionHost }) {
  const { peers } = useMesh();
  return (
    <span
      className={styles.hostMark}
      title={host.reachable ? `Runs on ${host.name}` : `${host.name} isn't answering — this is its last-known state`}
      data-rail-host={host.name}
    >
      <DeviceSigil device={peerOfHost(peers, host) ?? host} stale={!host.reachable} />
      <span className={styles.srOnly}>{host.name}</span>
    </span>
  );
}
