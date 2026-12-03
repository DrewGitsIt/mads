import { useEffect, useState } from "react";
import { devicesApi, type UpdateBehind } from "../../../../router/devices";

/**
 * Which of these devices' mads versions are older than the newest release
 * this device knows of (R5). Local to the Router (no network call out), read
 * when the set of versions changes; an older Router without the route, or an
 * Update Service that isn't answering, just shows no badge.
 */
export function useUpdateBehind(versions: (string | undefined)[]): UpdateBehind | undefined {
  const key = [...new Set(versions.filter((v): v is string => Boolean(v)))].sort().join("\n");
  const [behind, setBehind] = useState<UpdateBehind | undefined>();
  useEffect(() => {
    if (!key) return;
    let live = true;
    devicesApi.updateBehind(key.split("\n")).then(
      (b) => live && Array.isArray(b?.behind) && setBehind(b),
      () => {},
    );
    return () => {
      live = false;
    };
  }, [key]);
  return behind;
}
