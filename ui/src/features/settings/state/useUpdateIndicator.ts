import { useEffect } from "react";
import { router } from "../../../router/client";
import { getUpdateStatus, setUpdateStatus, useUpdateStatusSnapshot } from "./updateStore";
import { updateIndicator } from "./updateView";

/**
 * The hint for the rail's update dot, or null. Reads GET /update/status once
 * when the app loads (a local read: it never reaches the release manifest),
 * then follows whatever the About card publishes into the store. A Router
 * without the route, or one that is down, simply shows no dot.
 */
export function useUpdateIndicator(): string | null {
  const status = useUpdateStatusSnapshot();
  useEffect(() => {
    if (getUpdateStatus()) return;
    let live = true;
    router
      .getUpdateStatus()
      .then((s) => {
        if (live && !getUpdateStatus()) setUpdateStatus(s);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, []);
  return updateIndicator(status);
}
