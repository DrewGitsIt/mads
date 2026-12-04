/**
 * The harness routes, on this device or on a paired one through
 * /peers/<device>/… (docs/HARNESS-DETECTION-DESIGN.md increment 4). Reading
 * a device's agents needs control there; updating or choosing a copy needs
 * administer, and runs on that device's hostaction runner, so its activity
 * log names this device as the one who asked.
 */
import { router } from "./client";
import { peerBase } from "./sessionHosts";
import type { HarnessInventory, HarnessUpdateAction } from "./types";

/** A refusal from the device: status, its code, its words. */
export class HarnessActionError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = "HarnessActionError";
  }
}

async function read<T>(res: Response): Promise<T> {
  if (res.status === 204) return undefined as T;
  const body = (await res.json().catch(() => ({}))) as { code?: string; error?: string };
  if (!res.ok)
    throw new HarnessActionError(res.status, body.code ?? "", body.error ?? `The device answered ${res.status}.`);
  return body as T;
}

/** What a card or grid calls, whichever device it shows. */
export interface HarnessApi {
  getHarnesses(): Promise<HarnessInventory>;
  rescanHarnesses(): Promise<HarnessInventory>;
  pinHarness(id: string, path: string): Promise<HarnessInventory>;
  clearHarnessPin(id: string): Promise<HarnessInventory>;
  startHarnessUpdate(id: string): Promise<HarnessUpdateAction>;
  getHarnessUpdate(id: string, action: string, after: number, signal?: AbortSignal): Promise<HarnessUpdateAction>;
}

/** This device's own harness routes. */
export const selfHarnessApi: HarnessApi = {
  getHarnesses: () => router.getHarnesses(),
  rescanHarnesses: () => router.rescanHarnesses(),
  pinHarness: (id, path) => router.pinHarness(id, path),
  clearHarnessPin: (id) => router.clearHarnessPin(id),
  startHarnessUpdate: (id) => router.startHarnessUpdate(id),
  getHarnessUpdate: (id, action, after) => router.getHarnessUpdate(id, action, after),
};

/** A paired device's harness routes, through this Router's peer forward. */
export function peerHarnessApi(peer: string): HarnessApi {
  const base = `${peerBase(peer)}/harnesses`;
  const h = (id: string) => `${base}/${encodeURIComponent(id)}`;
  const json = (method: string, body?: unknown): RequestInit => ({
    method,
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  return {
    getHarnesses: async () => read<HarnessInventory>(await fetch(base)),
    rescanHarnesses: async () => read<HarnessInventory>(await fetch(`${base}/rescan`, json("POST"))),
    pinHarness: async (id, path) => read<HarnessInventory>(await fetch(`${h(id)}/pin`, json("PUT", { path }))),
    clearHarnessPin: async (id) => read<HarnessInventory>(await fetch(`${h(id)}/pin`, json("DELETE"))),
    startHarnessUpdate: async (id) => read<HarnessUpdateAction>(await fetch(`${h(id)}/update`, json("POST"))),
    getHarnessUpdate: async (id, action, after, signal) =>
      read<HarnessUpdateAction>(
        await fetch(`${h(id)}/update?${new URLSearchParams({ action, after: String(after) })}`, { signal }),
      ),
  };
}
