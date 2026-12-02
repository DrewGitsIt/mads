import { useLayoutEffect, useRef, useState } from "react";
import { Caret } from "../../../components/Caret/Caret";
import { DeviceSigil } from "../../../components/DeviceSigil/DeviceSigil";
import { Popover } from "../../../components/Popover/Popover";
import { effectiveScope, scopePeer, setMeshScope, useMesh, type MeshScope } from "../../../router/mesh";
import type { PeerStatus } from "../../../router/types";
import styles from "./SessionRail.module.css";

export interface DeviceScopeBarProps {
  /** Cards in the list now, by the name of the other device they're on. */
  counts?: Readonly<Record<string, number>>;
  /** A device to pick out (its cards stay, the rest dim), or none. */
  onSpot?: (device: string | undefined) => void;
}

/**
 * Which devices' sessions the list shows (docs/MESH-MODE-DESIGN.md D5):
 * This device, All devices, or any one other device. Only there once a
 * device has been added: a single-device install never sees it, and the
 * default is this device, so nothing changes until the user asks.
 *
 * On All devices the rest of the row is the sigils' key ("Device
 * identity"): each other device with cards in the list, or that can't be
 * read, most cards first. Hover or focus picks its cards out; a click shows
 * only them. As many as fit; the rest go behind "+N", which opens the
 * dropdown, where every device has its sigil and count too.
 */
export function DeviceScopeBar({ counts = {}, onSpot }: DeviceScopeBarProps) {
  const mesh = useMesh();
  const [open, setOpen] = useState(false);
  const visible = mesh.peers.filter((p) => !p.hidden);
  const scope = effectiveScope(mesh);
  const onlyPeer = scopePeer(scope);
  const all = scope === "all";
  const keyed = all
    ? visible
        .filter((p) => (counts[p.name] ?? 0) > 0 || isDown(p))
        .sort((a, b) => (counts[b.name] ?? 0) - (counts[a.name] ?? 0) || a.name.localeCompare(b.name))
    : [];
  const fit = useFit(keyed.map((p) => `${p.name}:${counts[p.name] ?? 0}:${isDown(p)}`).join(","));
  if (visible.length === 0) return null;
  const label = scope === "self" ? "This device" : all ? "All devices" : onlyPeer!;
  // One other device: no key, so its trouble is said in words.
  const down = all ? [] : visible.filter((p) => p.name === onlyPeer && isDown(p));
  const shownKeys = keyed.slice(0, fit.count);
  const hidden = keyed.slice(fit.count);

  function choose(next: MeshScope) {
    setMeshScope(next);
    setOpen(false);
    onSpot?.(undefined);
  }

  const option = (value: MeshScope, text: string, peer?: PeerStatus) => (
    <button
      key={value}
      type="button"
      role="menuitemradio"
      aria-checked={scope === value}
      className={[styles.deviceOption, scope === value ? styles.deviceOptionOn : ""].filter(Boolean).join(" ")}
      onClick={() => choose(value)}
      onMouseEnter={peer && all ? () => onSpot?.(peer.name) : undefined}
      onFocus={peer && all ? () => onSpot?.(peer.name) : undefined}
    >
      {peer && <DeviceSigil fingerprint={peer.fingerprint ?? peer.name} palette={peer.remote?.palette} stale={isDown(peer)} />}
      {text}
      {peer && peer.reachability !== "connected" && <span className={styles.deviceOptionNote}>{shortState(peer)}</span>}
      {peer && all && <span className={styles.deviceOptionCount}>{counts[peer.name] ?? 0}</span>}
    </button>
  );

  const keyItem = (p: PeerStatus) => {
    const n = counts[p.name] ?? 0;
    const sessions = `${n} ${n === 1 ? "session" : "sessions"}`;
    return (
      <button
        key={p.name}
        type="button"
        className={styles.deviceKeyItem}
        aria-label={`${p.name}: ${sessions}${isDown(p) ? `, ${shortState(p)}` : ""}. Show only these`}
        title={`${isDown(p) ? describePeer(p) : p.name} · ${sessions} · hover to pick them out, click to show only these`}
        data-device-key={p.name}
        data-devices-down={isDown(p) ? `${p.name} ${shortState(p)}` : undefined}
        onMouseEnter={() => onSpot?.(p.name)}
        onFocus={() => onSpot?.(p.name)}
        onClick={() => choose(`peer:${p.name}`)}
      >
        <DeviceSigil fingerprint={p.fingerprint ?? p.name} palette={p.remote?.palette} stale={isDown(p)} />
        {n}
        {isDown(p) && <span className={styles.deviceKeyDown} aria-hidden="true" />}
      </button>
    );
  };

  return (
    <div ref={fit.rowRef} className={[styles.filterBar, styles.deviceScopeRow].join(" ")} data-device-scope={scope}>
      <Popover
        open={open}
        onClose={() => {
          setOpen(false);
          onSpot?.(undefined);
        }}
        anchor={
          <button
            ref={fit.triggerRef}
            type="button"
            className={[styles.chip, scope !== "self" ? styles.chipOn : ""].filter(Boolean).join(" ")}
            aria-haspopup="menu"
            aria-expanded={open}
            aria-label={`Show sessions from: ${label}`}
            onClick={() => setOpen((o) => !o)}
          >
            {label}
            <Caret />
          </button>
        }
      >
        <div className={styles.deviceMenu} role="menu" aria-label="Show sessions from" onMouseLeave={() => onSpot?.(undefined)}>
          {option("self", "This device")}
          {option("all", "All devices")}
          <div className={styles.deviceMenuRule} role="separator" />
          {[...visible].sort((a, b) => a.name.localeCompare(b.name)).map((p) => option(`peer:${p.name}`, p.name, p))}
        </div>
      </Popover>
      {keyed.length > 0 && (
        <div
          className={styles.deviceKey}
          role="group"
          aria-label="Devices in the list"
          onMouseLeave={() => onSpot?.(undefined)}
          onBlur={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget as Node | null)) onSpot?.(undefined);
          }}
        >
          {shownKeys.map(keyItem)}
          {hidden.length > 0 && (
            <button
              type="button"
              className={styles.deviceKeyMore}
              aria-label={`${hidden.length} more ${hidden.length === 1 ? "device" : "devices"}: open the list`}
              title={hidden.map((p) => `${p.name} · ${counts[p.name] ?? 0}${isDown(p) ? ` · ${shortState(p)}` : ""}`).join("\n")}
              data-devices-down={hidden.some(isDown) ? hidden.filter(isDown).map((p) => `${p.name} ${shortState(p)}`).join(", ") : undefined}
              onClick={() => setOpen(true)}
            >
              +{hidden.length}
              {hidden.some(isDown) && <span className={styles.deviceKeyDown} aria-hidden="true" />}
            </button>
          )}
          {/* The whole key, unseen: what each entry and +N measure. */}
          <div ref={fit.measureRef} className={styles.deviceKeyMeasure} aria-hidden="true">
            {keyed.map((p) => (
              <span key={p.name} className={styles.deviceKeyItem}>
                <DeviceSigil fingerprint={p.fingerprint ?? p.name} palette={p.remote?.palette} />
                {counts[p.name] ?? 0}
              </span>
            ))}
            <span className={styles.deviceKeyMore}>+{keyed.length}</span>
          </div>
        </div>
      )}
      {down.length > 0 && (
        <span className={styles.deviceDown} title={down.map(describePeer).join("\n")} data-devices-down={down.length}>
          {`${down[0].name} ${shortState(down[0])}`}
        </span>
      )}
    </div>
  );
}

/** The row's gap and the key's, as the CSS has them (--space-1, 2px). */
const ROW_GAP = 4;
const KEY_GAP = 2;

/**
 * How many key entries fit beside the dropdown: all of them, or as many as
 * leave room for "+N". Measured from an unseen copy of the whole key, on
 * mount, when the key changes and when the rail is resized.
 */
function useFit(signature: string) {
  const rowRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const measureRef = useRef<HTMLDivElement>(null);
  const [count, setCount] = useState(Infinity);
  useLayoutEffect(() => {
    const row = rowRef.current;
    const measure = measureRef.current;
    if (!row || !measure) return;
    const compute = () => {
      const room = row.clientWidth - (triggerRef.current?.offsetWidth ?? 0) - ROW_GAP;
      const widths = [...measure.children].map((c) => (c as HTMLElement).offsetWidth);
      const more = widths.pop() ?? 0;
      const total = widths.reduce((sum, w) => sum + w + KEY_GAP, 0);
      // Nothing laid out (a test's DOM, a hidden rail): show them all.
      if (row.clientWidth === 0 || total <= room) return setCount(Infinity);
      let used = more;
      let n = 0;
      for (const w of widths) {
        if (used + w + KEY_GAP > room) break;
        used += w + KEY_GAP;
        n++;
      }
      setCount(n);
    };
    compute();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(compute);
    observer.observe(row);
    return () => observer.disconnect();
  }, [signature]);
  return { rowRef, triggerRef, measureRef, count };
}

/** Can't be read right now (unknown is still checking, not down). */
function isDown(p: PeerStatus): boolean {
  return p.reachability !== "connected" && p.reachability !== "unknown";
}

function shortState(p: PeerStatus): string {
  switch (p.reachability) {
    case "denied":
      return "denied";
    case "version_mismatch":
      return "needs update";
    case "unpaired":
      return "not paired";
    case "unknown":
      return "checking";
    default:
      return "offline";
  }
}

function describePeer(p: PeerStatus): string {
  return `${p.name}: ${p.reachability.replace("_", " ")}${p.reason ? ` (${p.reason})` : ""}`;
}
