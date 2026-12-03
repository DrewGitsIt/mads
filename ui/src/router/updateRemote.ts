import { peerBase } from "./sessionHosts";
import type { Envelope } from "./types";

/**
 * Updating another device (docs/RELEASES-DESIGN.md decisions 25 and 26, R6):
 * this device's Router asks the host's, through /peers/{name}/update/remote.
 * One request does "stage this version, then switch when idle". What comes
 * back here is the live detail only the asking device reads (the download);
 * what happened is the host's own update.* events (UPDATE_EVENTS), read the
 * way any peer's events are.
 */

/** A remote update request's state, as the host's Router reports it. */
export type RemoteUpdateState = "checking" | "downloading" | "staged" | "switch_requested" | "failed" | "cancelled";

export interface RemoteUpdate {
  id: string;
  target: string;
  state: RemoteUpdateState;
  version: number;
  done?: number;
  total?: number;
  reason?: string;
}

/** A refusal with the host's code: not_offered, dev_build, update_in_progress, not_admin, … */
export class RemoteUpdateError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
    public readonly holder?: string,
  ) {
    super(message);
    this.name = "RemoteUpdateError";
  }
}

/** The host's milestones for an update, in its event log. */
export const UPDATE_EVENTS = ["update.requested", "update.staged", "update.waiting", "update.switched", "update.rolled_back"];

const START_TIMEOUT_MS = 60_000;

async function read<T>(res: Response): Promise<T> {
  if (res.status === 204) return undefined as T;
  const body = (await res.json().catch(() => ({}))) as { code?: string; error?: string; holder?: string };
  if (!res.ok) {
    throw new RemoteUpdateError(res.status, body.code ?? "", body.error ?? `The device answered ${res.status}.`, body.holder);
  }
  return body as T;
}

/** Asks the host to update to `version` (its own check must offer it). */
export async function startRemoteUpdate(peer: string, version: string): Promise<RemoteUpdate> {
  const res = await fetch(`${peerBase(peer)}/update/remote`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ version }),
    signal: AbortSignal.timeout(START_TIMEOUT_MS),
  });
  return read<RemoteUpdate>(res);
}

/** The request once its version is past `after` (the host's long-poll). */
export async function getRemoteUpdate(peer: string, id: string, after: number, signal?: AbortSignal): Promise<RemoteUpdate> {
  const res = await fetch(`${peerBase(peer)}/update/remote/${encodeURIComponent(id)}?after=${after}`, { signal });
  return read<RemoteUpdate>(res);
}

/** Stops the request before the host's switch is asked for; afterwards the host's user postpones it. */
export async function cancelRemoteUpdate(peer: string, id: string): Promise<void> {
  await read<void>(await fetch(`${peerBase(peer)}/update/remote/${encodeURIComponent(id)}`, { method: "DELETE" }));
}

/** The host's update.* events so far (oldest first), for catching up after a reload or a sleep. */
export async function readPeerUpdateEvents(peer: string, signal?: AbortSignal): Promise<Envelope[]> {
  const q = new URLSearchParams({ since: "0", types: UPDATE_EVENTS.join(",") });
  const res = await fetch(`${peerBase(peer)}/events?${q}`, { signal });
  if (!res.ok) return [];
  const body = (await res.json().catch(() => [])) as unknown;
  return Array.isArray(body) ? (body as Envelope[]) : [];
}
