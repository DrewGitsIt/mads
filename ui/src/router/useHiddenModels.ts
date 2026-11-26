import { useEffect, useState } from "react";
import { useHostClient, useIsRemoteHost } from "./hostScope";
import type { Config } from "./types";

/**
 * What Settings' Providers card hides on this device (hidden_providers,
 * hidden_models), re-read whenever `open` changes: Settings may have
 * changed it since. The Launchpad's model picker and the session dock's
 * model switcher leave these out. On another device (a remote start or
 * session) nothing is hidden: its config isn't reachable over the mesh and
 * is never asked for, and guessing would hide the wrong things.
 */
export function useHiddenModels(open: boolean): Pick<Config, "hidden_providers" | "hidden_models"> {
  const client = useHostClient();
  const remote = useIsRemoteHost();
  const [hidden, setHidden] = useState<Pick<Config, "hidden_providers" | "hidden_models">>({});
  useEffect(() => {
    if (remote) {
      setHidden({});
      return;
    }
    let cancelled = false;
    // On mount, and again on every open: Settings may have changed it since.
    client
      .getConfig()
      .then((cfg) => {
        if (!cancelled) setHidden({ hidden_providers: cfg.hidden_providers, hidden_models: cfg.hidden_models });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [client, open, remote]);
  return hidden;
}
