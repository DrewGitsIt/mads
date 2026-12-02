import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Caret } from "../../../components/Caret/Caret";
import { DeviceSigil } from "../../../components/DeviceSigil/DeviceSigil";
import { Popover } from "../../../components/Popover/Popover";
import { effectiveScope, scopePeer, setMeshScope, useMesh, type MeshScope } from "../../../router/mesh";
import type { PeerStatus } from "../../../router/types";
import styles from "./SessionRail.module.css";

export interface DeviceScopeBarProps {
  /** Cards in the list now, by the name of the other device they're on. */
  counts?: Readonly<Record<string, number>>;
  /** The device picked out from the key, or none. */
  spotDevice?: string;
  /** Picks a device out (its cards stay, the rest dim), or none. */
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
export function DeviceScopeBar({ counts = {}, spotDevice, onSpot }: DeviceScopeBarProps) {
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
  const shownKeys = keyed.slice(0, fit.count);
  const hidden = keyed.slice(fit.count);

  // An entry that goes while it's hovered or focused (its last card went, it
  // moved behind +N) fires no leave or blur: let its cards go here instead,
  // unless the dropdown, which lists every device, is what picked it out.
  const spotGone = spotDevice !== undefined && !open && !shownKeys.some((p) => p.name === spotDevice);
  useEffect(() => {
    if (spotGone) onSpot?.(undefined);
  }, [spotGone, onSpot]);
  useEffect(() => () => onSpot?.(undefined), [onSpot]);

  if (visible.length === 0) return null;
  const label = scope === "self" ? "This device" : all ? "All devices" : onlyPeer!;
  // One other device: no key, so its trouble is said in words.
  const downPeer = all ? undefined : visible.find((p) => p.name === onlyPeer && isDown(p));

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
      {peer && <DeviceSigil device={peer} stale={isDown(peer)} />}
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
        data-devices-down={isDown(p) ? downText(p) : undefined}
        onMouseEnter={() => onSpot?.(p.name)}
        onFocus={() => onSpot?.(p.name)}
        onClick={() => choose(`peer:${p.name}`)}
      >
        <DeviceSigil device={p} stale={isDown(p)} />
        {n}
        {isDown(p) && <span className={styles.deviceKeyDown} aria-hidden="true" />}
      </button>
    );
  };

  return (
    <div className={[styles.filterBar, styles.deviceScopeRow].join(" ")} data-device-scope={scope}>
      <Popover
        open={open}
        onClose={() => {
          setOpen(false);
          onSpot?.(undefined);
        }}
        anchor={
          <button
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
          ref={fit.keyRef}
          className={styles.deviceKey}
          role="group"
          aria-label="Devices in the list"
          onMouseLeave={(e) => {
            if (!e.currentTarget.contains(document.activeElement)) onSpot?.(undefined);
          }}
          onBlur={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget as Node | null)) onSpot?.(undefined);
          }}
        >
          {shownKeys.map(keyItem)}
          {hidden.length > 0 && (
            <button
              type="button"
              className={styles.deviceKeyMore}
              aria-haspopup="menu"
              aria-expanded={open}
              aria-label={`${hidden.length} more ${hidden.length === 1 ? "device" : "devices"}: open the list`}
              title={hidden.map((p) => `${p.name} · ${counts[p.name] ?? 0}${isDown(p) ? ` · ${shortState(p)}` : ""}`).join("\n")}
              data-devices-down={hidden.some(isDown) ? hidden.filter(isDown).map(downText).join(", ") : undefined}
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
                <DeviceSigil device={p} />
                {counts[p.name] ?? 0}
              </span>
            ))}
            <span className={styles.deviceKeyMore}>+{keyed.length}</span>
          </div>
        </div>
      )}
      {downPeer && (
        <span className={styles.deviceDown} title={describePeer(downPeer)} data-devices-down={downText(downPeer)}>
          {downText(downPeer)}
        </span>
      )}
    </div>
  );
}

/**
 * How many key entries fit in the room the key gets: all of them, or as
 * many as leave room for "+N". Read from an unseen copy of the whole key,
 * laid out with the key's own gap, on mount, when the key changes and when
 * the rail is resized.
 */
function useFit(signature: string) {
  const keyRef = useRef<HTMLDivElement>(null);
  const measureRef = useRef<HTMLDivElement>(null);
  const [count, setCount] = useState(Infinity);
  useLayoutEffect(() => {
    const key = keyRef.current;
    const measure = measureRef.current;
    if (!key || !measure) return;
    const compute = () => {
      const room = key.clientWidth;
      const items = [...measure.children] as HTMLElement[];
      const more = items.pop();
      const right = (el: HTMLElement) => el.offsetLeft + el.offsetWidth;
      // Nothing laid out (a test's DOM, a hidden rail), or it all fits.
      if (room === 0 || !more || items.length === 0 || right(items[items.length - 1]) <= room) return setCount(Infinity);
      const gap = parseFloat(getComputedStyle(measure).columnGap) || 0;
      let n = 0;
      while (n < items.length && right(items[n]) + gap + more.offsetWidth <= room) n++;
      setCount(n);
    };
    compute();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(compute);
    observer.observe(key);
    return () => observer.disconnect();
  }, [signature]);
  return { keyRef, measureRef, count };
}

/** Can't be read right now (unknown is still checking, not down). */
function isDown(p: PeerStatus): boolean {
  return p.reachability !== "connected" && p.reachability !== "unknown";
}

/** "pop-os offline": a down device in words. */
function downText(p: PeerStatus): string {
  return `${p.name} ${shortState(p)}`;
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
