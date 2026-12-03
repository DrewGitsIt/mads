import { useCallback, useEffect, useRef, useState } from "react";
import { peerEventsReady, subscribeToEvents } from "../../../../router/events";
import type { DeviceRow } from "../../../../router/devices";
import type { Envelope } from "../../../../router/types";
import {
  cancelRemoteUpdate,
  getRemoteUpdate,
  readPeerUpdateEvents,
  RemoteUpdateError,
  startRemoteUpdate,
  UPDATE_EVENTS,
  type RemoteUpdate,
} from "../../../../router/updateRemote";
import type { UpdateOffer } from "./model";
import { foldUpdateEvents, inProgress, type HostEpisode, progressLine, refusalText, remoteProgress, showUpdateButton, type ProgressLine, type RemoteProgress } from "./remoteUpdate";

export interface UseRemoteUpdate {
  /** Whether the Update button shows at all. */
  available: boolean;
  progress: RemoteProgress;
  line: ProgressLine | null;
  /** A refusal of the last start, in words. */
  error?: string;
  /** Asking (the POST is in flight). */
  starting: boolean;
  start: () => void;
  /** Stops a request that hasn't asked for its switch yet. */
  stop: () => void;
  canStop: boolean;
}

const ENDED = new Set(["switch_requested", "failed", "cancelled"]);

/**
 * Updating `row`'s device from here (R6). The request's own long-poll carries
 * the download; the device's update.* events, read the way any peer's events
 * are (a lane on the window's one connection, then a catch-up read behind the
 * lane's ready barrier, live winning), carry what happened, so a reload or a
 * sleep catches up; its hello version (the row) settles "updated". No timer
 * of its own: the one request is the host's long-poll.
 */
export function useRemoteUpdate(row: DeviceRow, offer: UpdateOffer | null): UseRemoteUpdate {
  const peer = row.name;
  const available = showUpdateButton(row, offer);
  const [view, setView] = useState<RemoteUpdate | null>(null);
  const [started, setStarted] = useState("");
  const [episode, setEpisode] = useState<HostEpisode | null>(null);
  const [error, setError] = useState<string>();
  const [starting, setStarting] = useState(false);
  const log = useRef(new Map<number, Envelope>());
  const abort = useRef<AbortController | null>(null);
  const viewRef = useRef<RemoteUpdate | null>(null);
  viewRef.current = view;

  const watching = row.remote?.level === "admin" && Boolean(row.fingerprint);

  const take = useCallback((envs: Envelope[]) => {
    for (const e of envs) log.current.set(e.seq, e);
    setEpisode(foldUpdateEvents([...log.current.values()]));
  }, []);

  // The device's update events: live from now, and what it already wrote.
  useEffect(() => {
    if (!watching) return;
    let live = true;
    const keep = (envs: Envelope[]) => live && take(envs);
    log.current = new Map();
    const off = subscribeToEvents({ peer, types: UPDATE_EVENTS }, (env) => keep([env]));
    void peerEventsReady(peer)
      .then(() => readPeerUpdateEvents(peer))
      .then(keep)
      .catch(() => undefined);
    return () => {
      live = false;
      off();
    };
  }, [peer, watching, take]);

  // Leaving the panel stops reading; it never stops the update.
  useEffect(() => () => abort.current?.abort(), []);

  const follow = useCallback(
    async (first: RemoteUpdate, signal: AbortSignal) => {
      let cur = first;
      setView(cur);
      while (!signal.aborted && !ENDED.has(cur.state)) {
        try {
          cur = await getRemoteUpdate(peer, cur.id, cur.version, signal);
        } catch (err) {
          if (signal.aborted) return;
          if (err instanceof RemoteUpdateError && err.status === 404) {
            // The host's Router restarted (or the request aged out): its
            // events say the rest.
            break;
          }
          await new Promise((r) => setTimeout(r, 1000));
          continue;
        }
        if (!signal.aborted) setView(cur);
      }
      // The request is over (asked, failed or gone): read what the device
      // wrote meanwhile, in case its lane hadn't delivered it.
      if (!signal.aborted) void readPeerUpdateEvents(peer, signal).then(take, () => undefined);
    },
    [peer, take],
  );

  const start = useCallback(() => {
    if (!offer || starting) return;
    abort.current?.abort();
    const ac = new AbortController();
    abort.current = ac;
    setError(undefined);
    setStarting(true);
    setStarted(offer.target);
    void (async () => {
      try {
        const first = await startRemoteUpdate(peer, offer.target);
        if (ac.signal.aborted) return;
        setStarting(false);
        await follow(first, ac.signal);
      } catch (err) {
        if (ac.signal.aborted) return;
        setStarting(false);
        setStarted("");
        setView(null);
        setError(err instanceof RemoteUpdateError ? refusalText(err.code, err.message, peer) : err instanceof Error ? err.message : String(err));
      }
    })();
  }, [offer, peer, starting, follow]);

  const stop = useCallback(() => {
    const v = viewRef.current;
    if (!v) return;
    void cancelRemoteUpdate(peer, v.id).catch(() => undefined);
  }, [peer]);

  const target = started || offer?.target || episode?.target || "";
  const progress = remoteProgress({
    target,
    view: started ? view : null,
    episode,
    version: row.mads_version,
    connected: row.reachability === "connected",
    now: Date.now(),
  });
  const canStop = Boolean(view) && !ENDED.has(view?.state ?? "") && (progress.kind === "downloading" || progress.kind === "asking" || progress.kind === "staged");
  return { available, progress, line: progressLine(progress, peer), error, starting, start, stop, canStop };
}

export { inProgress };
