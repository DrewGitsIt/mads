import { useEffect, useState } from "react";
import type { RouterClient } from "../../../router/client";
import { eventsReady, subscribeToEvents } from "../../../router/events";
import { getAllEvents } from "../../../router/eventPages";
import type { Envelope } from "../../../router/types";
import { harnessDrift, latestHarnessStart, type HarnessDrift } from "./harnessDrift";

const PROVISIONING = ["session.provisioning"];
const CHANGED = ["harness.changed", "harness.update_done"];

/**
 * Whether the harness this session's agent runs has been updated, switched
 * or removed since the agent started (docs/HARNESS-DETECTION-DESIGN.md,
 * version tracking). Event-sourced: the session's latest provider_ready
 * says what it started with; the router's global harness.changed events
 * say what changed since, from history then live. A restart's new
 * provider_ready clears it. Off for a session on another device, whose
 * harness events live on that device's log.
 */
export function useHarnessDrift(
  sessionId: string,
  routerClient: Pick<RouterClient, "getEvents">,
  enabled: boolean,
): { drift?: HarnessDrift; provider?: string } {
  const [events, setEvents] = useState<Envelope[]>([]);

  useEffect(() => {
    setEvents([]);
    if (!enabled) return;
    let cancelled = false;
    const add = (incoming: Envelope[]) =>
      setEvents((prev) => {
        const seen = new Set(prev.map((e) => e.seq));
        const fresh = incoming.filter((e) => !seen.has(e.seq));
        return fresh.length ? [...prev, ...fresh] : prev;
      });
    const unsubSession = subscribeToEvents({ sessionId, types: PROVISIONING }, (env) => add([env]));
    const unsubGlobal = subscribeToEvents({ types: CHANGED }, (env) => add([env]));
    void eventsReady(sessionId)
      .then(() => getAllEvents(routerClient, { sessionId, types: PROVISIONING }))
      .then(async (provisioning) => {
        if (cancelled) return;
        add(provisioning);
        const start = latestHarnessStart(provisioning);
        if (!start) return;
        // Global (no session): every harness change logged after the start.
        const changes = await getAllEvents(routerClient, { sessionId: "", since: start.seq, types: CHANGED });
        if (!cancelled) add(changes);
      })
      .catch(() => {
        // Best effort: live events still arrive.
      });
    return () => {
      cancelled = true;
      unsubSession();
      unsubGlobal();
    };
  }, [sessionId, routerClient, enabled]);

  const start = latestHarnessStart(events);
  return { drift: harnessDrift(start, events), provider: start?.provider };
}
