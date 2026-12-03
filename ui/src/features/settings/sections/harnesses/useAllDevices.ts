import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { router } from "../../../../router/client";
import { usePairedDevices, useSelfDevice } from "../../../../router/devices";
import { HarnessActionError, peerHarnessApi, selfHarnessApi, type HarnessApi } from "../../../../router/harnessPeers";
import type { HarnessInventory, HarnessLatest, HarnessUpdateAction } from "../../../../router/types";
import {
  gridDevices,
  planKey,
  SELF,
  type DeviceInventory,
  type GridDevice,
  type GridJobs,
  type PlanItem,
} from "./allDevices";

/** Where a paired device's last good inventory is kept between visits. */
const LAST_KNOWN = "mads.harnesses.last-known.";

export function apiFor(device: string): HarnessApi {
  return device === SELF ? selfHarnessApi : peerHarnessApi(device);
}

function readLastKnown(device: string): DeviceInventory | undefined {
  try {
    const raw = localStorage.getItem(LAST_KNOWN + device);
    if (!raw) return undefined;
    const inv = JSON.parse(raw) as HarnessInventory;
    return Array.isArray(inv?.harnesses) ? { inv, asOf: inv.scanned_at } : undefined;
  } catch {
    return undefined;
  }
}

function keepLastKnown(device: string, inv: HarnessInventory) {
  if (device === SELF) return;
  try {
    localStorage.setItem(LAST_KNOWN + device, JSON.stringify(inv));
  } catch {
    // Best effort: an offline column just shows "—" next time.
  }
}

export interface UseAllDevices {
  /** This device first, then each paired device that hosts sessions and lets this one control or administer it. */
  devices: GridDevice[];
  invs: Record<string, DeviceInventory>;
  /** Newest releases, from this device's own check (decision: one check judges every device). */
  latest: Record<string, HarnessLatest>;
  jobs: GridJobs;
  running: boolean;
  /** Re-reads every device (rescan=true asks each to rescan first). */
  refresh: (rescan?: boolean) => void;
  /** Runs the plan: each item on its own device, all at once. */
  run: (plan: PlanItem[]) => void;
}

/**
 * Every shown device's agents, read in parallel, plus a run's progress.
 * An unreachable device keeps its last known inventory, marked as of when.
 */
export function useAllDevices(): UseAllDevices {
  const rows = usePairedDevices();
  const self = useSelfDevice();
  const devices = useMemo(
    () => gridDevices(rows.value ?? [], self.value?.name || "This device"),
    [rows.value, self.value?.name],
  );
  const [invs, setInvs] = useState<Record<string, DeviceInventory>>({});
  const [latest, setLatest] = useState<Record<string, HarnessLatest>>({});
  const [jobs, setJobs] = useState<GridJobs>({});
  const mounted = useRef(true);
  const aborts = useRef(new Set<AbortController>());
  useEffect(
    () => () => {
      mounted.current = false;
      aborts.current.forEach((a) => a.abort());
    },
    [],
  );

  const load = useCallback((d: GridDevice, rescan = false) => {
    if (!d.online) {
      setInvs((m) => ({ ...m, [d.key]: m[d.key]?.inv ? m[d.key] : (readLastKnown(d.key) ?? {}) }));
      return;
    }
    setInvs((m) => ({ ...m, [d.key]: { ...m[d.key], loading: true } }));
    const api = apiFor(d.key);
    (rescan ? api.rescanHarnesses() : api.getHarnesses())
      .then((inv) => {
        if (!mounted.current) return;
        keepLastKnown(d.key, inv);
        setInvs((m) => ({ ...m, [d.key]: { inv } }));
      })
      .catch((e: unknown) => {
        if (!mounted.current) return;
        if (e instanceof HarnessActionError && e.status === 404) {
          setInvs((m) => ({ ...m, [d.key]: { unsupported: true } }));
          return;
        }
        const last = readLastKnown(d.key);
        setInvs((m) => ({ ...m, [d.key]: { ...(last ?? {}), error: e instanceof Error ? e.message : String(e) } }));
      });
  }, []);

  const deviceKeys = devices.map((d) => `${d.key}:${d.online}:${d.level}`).join(",");
  useEffect(() => {
    devices.forEach((d) => load(d));
    // eslint-disable-next-line react-hooks/exhaustive-deps -- reload when the device set changes, not on every rows object
  }, [deviceKeys, load]);

  useEffect(() => {
    router
      .getHarnessLatest()
      .then((l) => mounted.current && setLatest(l && typeof l === "object" ? l : {}))
      .catch(() => {});
  }, []);

  const follow = useCallback(
    async (item: PlanItem, first: HarnessUpdateAction) => {
      const key = planKey(item.device.key, item.harness);
      const api = apiFor(item.device.key);
      const abort = new AbortController();
      aborts.current.add(abort);
      let cur = first;
      try {
        while (!cur.ended && !abort.signal.aborted) {
          cur = await api.getHarnessUpdate(item.harness, cur.id, cur.version, abort.signal);
          if (mounted.current) setJobs((j) => ({ ...j, [key]: { job: cur.job } }));
        }
      } catch (e: unknown) {
        if (mounted.current && !abort.signal.aborted)
          setJobs((j) => ({ ...j, [key]: { ...j[key], error: e instanceof Error ? e.message : String(e) } }));
      } finally {
        aborts.current.delete(abort);
        if (mounted.current) load(item.device);
      }
    },
    [load],
  );

  const run = useCallback(
    (plan: PlanItem[]) => {
      setJobs((j) => {
        const next = { ...j };
        for (const it of plan) next[planKey(it.device.key, it.harness)] = {};
        return next;
      });
      for (const it of plan) {
        const key = planKey(it.device.key, it.harness);
        apiFor(it.device.key)
          .startHarnessUpdate(it.harness)
          .then((action) => {
            if (!mounted.current) return;
            setJobs((j) => ({ ...j, [key]: { job: action.job } }));
            void follow(it, action);
          })
          .catch(
            (e: unknown) =>
              mounted.current &&
              setJobs((j) => ({ ...j, [key]: { error: e instanceof Error ? e.message : String(e) } })),
          );
      }
    },
    [follow],
  );

  const running = Object.values(jobs).some(({ job, error }) => !error && (!job || job.state === "running"));
  return {
    devices,
    invs,
    latest,
    jobs,
    running,
    refresh: (rescan = false) => devices.forEach((d) => load(d, rescan)),
    run,
  };
}
