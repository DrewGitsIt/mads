import { useCallback, useEffect, useState } from "react";
import type { RouterClient } from "../../router/client";
import { eventsReady, peerEventsReady, subscribeToEvents } from "../../router/events";
import type { SessionAuth } from "../../router/types";

const AUTH_EVENT_TYPES = ["account.auth_changed"];

/**
 * The login a session runs on and whether it is signed out
 * (GET /sessions/{id}/auth, docs/AUTH-SIGNIN-DESIGN.md), kept live by
 * `account.auth_changed`. Signing in from any session flips every session on
 * that login, so any change refetches. Undefined until it answers, and on any
 * failure (a Router without the route answers 404): the conversation then
 * shows failed sends exactly as it did before sign-in existed.
 *
 * Mesh mode: `peer` names the device a remote session lives on. Its login
 * is that device's, so the change is heard on that peer's lane (its log),
 * not this device's bus; the read is the same routed GET.
 */
export function useSessionAuth(
  routerClient: RouterClient,
  sessionId: string,
  peer?: string,
): { auth: SessionAuth | undefined; refetch: () => void } {
  const [auth, setAuth] = useState<SessionAuth>();
  const [token, setToken] = useState(0);
  const refetch = useCallback(() => setToken((t) => t + 1), []);

  useEffect(() => {
    setAuth(undefined);
  }, [routerClient, sessionId]);

  useEffect(() => {
    let cancelled = false;
    function load() {
      routerClient.getSessionAuth(sessionId).then(
        (next) => !cancelled && setAuth(next),
        () => !cancelled && setAuth(undefined),
      );
    }
    const unsubscribe =
      peer === undefined
        ? subscribeToEvents({ types: AUTH_EVENT_TYPES }, load)
        : subscribeToEvents({ peer, types: AUTH_EVENT_TYPES }, load);
    // The mount read waits for the bus's ready barrier (router/events.ts
    // eventsReady, or the lane's peerEventsReady), subscribed first: the bus
    // never replays, so a read served before it fixes its cursor could miss
    // an event landing in between.
    void (peer === undefined ? eventsReady() : peerEventsReady(peer)).then(() => {
      if (!cancelled) load();
    });
    return () => {
      cancelled = true;
      unsubscribe();
    };
  }, [routerClient, sessionId, peer, token]);

  return { auth, refetch };
}
