import { DeviceSigil } from "../../../components/DeviceSigil/DeviceSigil";
import { useMesh } from "../../../router/mesh";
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
  const peer = peers.find((p) => (host.peer_id ? p.id === host.peer_id : p.name === host.name));
  return (
    <span
      className={styles.hostMark}
      title={host.reachable ? `Runs on ${host.name}` : `${host.name} isn't answering — this is its last-known state`}
      data-rail-host={host.name}
    >
      {/* A row from before pairing has no key: its name keeps the mark stable. */}
      <DeviceSigil fingerprint={peer?.fingerprint ?? host.name} palette={peer?.remote?.palette} stale={!host.reachable} />
      <span className={styles.srOnly}>{host.name}</span>
    </span>
  );
}
