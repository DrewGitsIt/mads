import { useSyncExternalStore } from "react";
import type { UpdateStatus } from "../../../router/types";

// The last /update/status anyone read. The About card publishes into it, and
// the rail's update dot reads it, so the dot follows what Settings did without
// a second request. Nothing here fetches.
let current: UpdateStatus | null = null;
const listeners = new Set<() => void>();

export function setUpdateStatus(next: UpdateStatus | null): void {
  current = next;
  for (const l of listeners) l();
}

export function getUpdateStatus(): UpdateStatus | null {
  return current;
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

export function useUpdateStatusSnapshot(): UpdateStatus | null {
  return useSyncExternalStore(subscribe, getUpdateStatus, getUpdateStatus);
}
