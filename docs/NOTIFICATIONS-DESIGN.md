# Notifications: telling you, on the device you're at

Status: design, 2026-12-20. Replaces the MESH-MODE decision "2026-11-12: Peer
attention shows as a badge only, no desktop notifications".

## The problem

One person, several devices. Events happen on the device that hosts a session;
the person's attention is on at most one device. Show each event once, on the
device where it will be seen soonest; show nothing if it's already being looked
at; and once it's seen anywhere, clear the copies everywhere else.

Clearing on seen is a core requirement: without it, noise grows with the number
of devices, which is how a notification feature gets turned off.

## What notifies

| Event | Notifies when |
|---|---|
| A turn ends (`session.turn_ended`) | The session is **primary** for that turn: the message that started it came from you, not from another session (a link inject). Delegates never notify; you can't talk to them. Nothing recorded who started a turn, so the Runner adds `origin` to the payload: `user` if any prompt in the turn came from you (the composer or a device's relayed send), else `link`, `signal`, `inbound` or `digest`. |
| An approval is needed (`session.permission_requested`) | Always, for any session the rail shows. A delegate's approval notifies as its parent session. |
| A pipeline finishes (`pipeline.completed`, `pipeline.failed`) | Always, routed like a primary turn ending, **except** a `pipeline.failed` with reason `lost`. |
| A session crashes (`session.crashed`) | Only a lone crash of a session that was mid-turn, on a Router that has been up at least 2 min (below). |

### A restart is never news

As the developer, Drew restarts mads constantly. Nothing a restart causes may
notify:

- **Clean shutdown.** `Supervisor.Shutdown` terminates each child as expected,
  so no `session.crashed` is logged. That's true already.
- **Orphans swept at boot.** `ReconcileOrphanedSessions` marks sessions inactive
  without a crash event. That's true already.
- **Lost pipeline runs.** `ReconcileLostRuns` logs `pipeline.failed {reason:
  "lost"}` at boot for runs a restart killed. Those never notify.
- **Crashes from a restart in progress.** A crash notifies only when all three
  hold:
  - the session was mid-turn;
  - this Router has been up for at least 2 min;
  - no other session or pipeline died within 10 s of it. Several dying
    together means mads, a service or the machine went down, which is a
    restart, not news.

  A crash while idle isn't worth an interruption: the session restarts on your
  next message.
- **Tests.** Every restart path is driven for real and must produce zero
  notifications: `mads restart`, `mads up`, a killed Router, a restarted Data
  Service, and a reboot sweep with lost runs.

Quiet rule: a session that's focused on a device you're using doesn't notify for
that session. Every other session still does.

## Patterns considered

Presence plus priority routing (XMPP), ring everything (SIP parallel forking,
iMessage), ring one then the next (find-me/follow-me, PagerDuty), desktop first
then phone (Slack), one active device (Spotify Connect), device arbitration
(smart speakers), and each device deciding for itself (email clients). The mockup
`docs/mockups/notification-routing.html` plays five situations under the three
that fit mads.

**Chosen: host-routed.** The host of a session decides, the way an XMPP server
routes to a user's devices:

- The host is the one place guaranteed to meet every device that can see its
  sessions. The mesh isn't fully connected (the Spark pairs only with the Mac),
  so no viewer can see the whole picture.
- The phone can't be dialled. Only a host can reach it, through Firebase.
- A desktop deciding alone can't tell "you're on the phone" from "you're away",
  or know you're already watching the session on another machine.
- Clearing on seen needs one place that knows every copy that went out.

## The shape

```
viewer UI ──focus, last input──▶ viewer Router ──presence on /mesh/hello──▶ host Mesh Service
                                                     on change, or every 10 s ──▶ host Router (table, memory only)
host event (turn ended, approval, pipeline) ──▶ host Router notifier ──policy──▶ targets
        desktops: notify stream (Router-local, never stored) · phone: Firebase push, content-free
seen anywhere ──▶ host ──▶ clear to every device it notified
```

### Presence

A device reports raw facts, never decisions, so "nearest" can change on the host
without any change on the devices:

- `idle`: seconds since the last input, measured OS-wide on a desktop
  (`powerMonitor.getSystemIdleTime()`), not only inside mads. An age, not a clock
  time, so device clocks never need to agree. The host computes last input as
  "received at" minus the age.
- `kind`: desktop or phone.
- `focus`: the session focused in a mads window, **sent only to the host that
  owns that session**. Other hosts learn nothing about it.

A Router with no mads window running reports nothing, so a desktop with the app
closed is never a target. The phone reports only while its app is open (its
focus), and says `gone` when it goes to the background. It's the fallback, so it
never reports idle time.

### The policy

One pure function on the host, `targets(event, snapshot) → devices`:

1. Any device has the session focused and was used in the last 2 min → nobody.
2. Desktops used in the last 2 min → all of them (duplicates are fine).
3. Otherwise → the phone, if this host has its push token.
4. No phone → the idle desktops, where it waits until you're back.

A device whose report has lapsed is **absent**, not active, so a stale table errs
toward the phone, never toward silence. If the host has heard no presence at all
since it started (the first ~10 s after a restart), it treats every device with a
notify stream open as a target, plus the phone.

### Clearing on seen

Opening a session anywhere sends seen to its host. The host clears every copy it
sent: over the notify stream for desktops, and as a content-free clear push for
the phone. The host keeps "who was told about what" in memory only. If it loses
that list in a restart, a seen clears that session on every device, which is
harmless because a clear can be repeated.

## Presence rides the check: the performance rules

Presence travels on the reachability check every viewer's Router already makes:
`GET /mesh/hello` to each host it views, every 5 s. It's carried in one request
header, `X-Mads-Presence: v1;kind=desktop;idle=42;focus=<id>`.

The check has to stay exactly as fast and as reliable as it is today. Presence
is a passenger: it can be dropped at any point, and the check never knows.

**On the viewer (the prober)**

- The header is read from an atomic pointer that the presence reporter keeps up
  to date. The probe takes no lock, does no I/O and never waits for presence.
- Only `idle` is computed per probe (now − last input). It's one small format.
- It's capped at 256 bytes; anything longer isn't sent.
- Presence never affects how a probe is classified.

**On the host (`handleHello`)**

- No header: exactly today's code path.
- The header is parsed only if present, with fixed fields and `strings.Cut`
  (no JSON, no regex), and is capped at 256 bytes. A malformed header is
  ignored, never a 400. It's counted so it shows up in diagnostics.
- It's kept only for a caller granted at least view: one compare and copy into
  that device's slot under a short mutex, with no I/O and no goroutine per
  hello. The Router can't call its Mesh Service (there's no channel in that
  direction), so the Mesh Service passes it on, the way the doorbell does: when
  it changes (focus, kind, gone, or last input moving more than 5 s), and at
  least every 10 s while hellos carry it. One background sender delivers to
  `POST /peers/presence`, the latest value per device winning, so a slow
  Router never holds up a hello.
- The response, its status and the doorbell are unchanged.
- The Router forgets an entry 25 s after the last one it received (two missed
  refreshes). A device
  that's asleep or offline simply drops out. A Mac going to sleep sends one
  last check with a large `idle` so it drops out at once.

**Immediacy without a new route.** A focus change can't wait up to 5 s, so it
triggers an immediate check of the host that owns the session. That's the same
request with the new header, coalesced to at most one a second per host, latest
wins. Idle crossing two minutes doesn't need this: the next regular check
carries it.

**Budget and how it's held**

- The host's hello handler with presence: **zero added allocations** beyond
  reading the header, and **under 2 µs** added time. A test using
  `testing.AllocsPerRun` checks allocations deterministically. A benchmark
  records the baseline and the with-presence numbers in this doc.
- On the network, about 50 bytes per existing check, plus one check per focus
  change. On disk, nothing: no table, event or log line.
- On the host, a few hundred bytes for the presence table.
- The decision is an in-memory scan of a handful of devices, only when a
  notifying event fires.
- Measured: `presence.Parse` takes 31 ns and allocates nothing (Apple M5).

**Reporting on the viewer**

The Electron main process reads system idle time every 5 s. That's a local call
with no network. It updates the Router's last-input time only when the value
moves by more than 10 s, and sends focus changes at once. The Router holds both
in memory.

## Delivery

- **Desktops.** Each viewer's Router keeps one background stream per host it
  views, carrying only `notify.*` frames for this device. It runs over the
  pinned connection the checks already use, and it's idle when nothing is
  happening. These frames live only in the host Router's memory; they're never
  written to the Data Service. On reconnect, the viewer asks the host for its
  outstanding notifications. The Electron main process subscribes to its local
  Router and shows the OS notification (macOS Notification Center, or the
  freedesktop notification service on Linux), so it works even with no window
  open. Clicking it focuses mads on the session.
- **Phone.** The host sends a content-free Firebase push. The app wakes, fetches
  the session name over the mesh, and shows the notification. Tapping it opens
  the session. The phone registers its push token with each host it's paired
  with. To see the Spark's sessions, it gets introduced to the Spark by the Mac
  (MESH-AUTH D5). The phone app still needs a step to accept introduced devices,
  and the Spark needs the P-256 key change.

## Open

- Wayland: `getSystemIdleTime()` may not work under Wayland on GNOME. Test on
  pop-os before building idle. The fallback is input in mads windows only.

## Decided

- **Crashes notify, with the restart rules above** (Drew, 2026-12-20).
- **Fix the dock badge in the same piece of work.** It counts what the rail's
  "Needs you" counts (needs approval, crashed, stalled, and sleeping sessions
  with blocked work) **plus "Done · your turn"** (Drew, 2026-12-20), for every
  device shown, not only local sessions with blocked tasks. `attentionCount`
  reuses `statusOf` and `filterBucketOf` instead of `dotState`. Remote blocked
  tasks would need the peer's task counts, which `useOpenTaskCounts` doesn't
  read today.
- **Text, to iterate on once it's visible:**
  - Desktop: title is the session name (plus its device when remote); body is
    "Done · your turn", "Needs approval · <tool>", "Crashed" or "Pipeline
    finished".
- **No action buttons** (no Allow/Deny on approvals): the notification opens the
  session, where the card shows the full call (Drew, 2026-12-20).
  - Phone lock screen: the same text. It hides content on the lock screen when
    the phone's own setting says so.
- **Controls:** one switch, "Notifications on this device", in Settings. No
  per-session mute. Switched off, the device reports no presence, so it's never
  a target, and the rest of the policy runs as if it were away.

## Built (2026-12-20, branch `notifications`)

1. `pkg/presence`: the header. Parse takes 31 ns with 0 allocations (M5), and
   is fuzzed.
2. The Mesh Service reads the header on hellos and forwards it to its Router.
   - The hello costs about 630 ns either way, with 4 allocations with or
     without presence. An allocation gate holds that.
   - A report the Router misses is re-sent by the next hello.
3. The Router: `PUT /presence` (local only) and `POST /peers/presence`
   (the Mesh Service's reports, in memory, 25 s TTL).
   - Each check to a viewed device carries this device's presence; building
     the header takes 81 ns.
   - A focus change checks the affected devices at once, at most once a
     second each, with a trailing check.
4. The Runner adds `origin` to `session.turn_ended`.
5. `services/router/internal/notify`:
   - triggers, the crash and restart rules, the pure `Targets` policy, and
     clearing on seen;
   - delivery on `GET /notifications/stream` (view; a relayed device gets
     only its own frames; a catch-up replay, then `{"type":"synced"}`);
   - `Config.notifications_enabled`, per device, left out of profiles.
6. Viewer delivery: one background follower per viewed device republishes its
   frames for this device's app with `host` and `remote`. A replay never
   re-buzzes, and after `synced` anything missed is cleared. Refused or older
   devices are parked until they come back.
7. The desktop app:
   - Electron main reports presence (OS idle age, the focused session while a
     window is focused and visible, off on switch-off, suspend or quit) and
     shows notifications. Remote titles read "title · device". A click opens
     the session.
   - Settings has one switch, in Appearance. Switched off, nothing shows here.
8. The dock badge counts "Needs you" plus "Done · your turn", from one
   App-level agent-state fold.
9. e2e `notifications.spec.ts`, on the real stack: told on a turn of yours,
   taken back on focus, quiet while you watch, quiet when switched off.

**Not done yet:**
- The restart paths have unit coverage only: following live from the head,
  lost runs skipped, and the crash uptime, mid-turn and lone rules. A real
  `mads restart` / `mads up` / killed-Router run hasn't been driven.
- Idle time on COSMIC (Wayland) is unverified: the app logs what
  `getSystemIdleTime` returns at start.
- The phone (below).

## The phone's side (for the mobile app)

- **Presence:** while the app is in the foreground, the Go core adds
  `X-Mads-Presence: v1;kind=phone;focus=<session>` to its `/mesh/hello` to
  each paired host. The focus goes only to the session's host. It sends
  `v1;gone` when the app goes to the background.
  - The phone needs no idle age: it's the fallback.
  - A phone report focused on a session counts as seen.
- **Targets:** today rule 3 takes phones from live presence, which a
  backgrounded phone doesn't have. So rule 3 has to take phones from their
  registered push tokens instead, and that needs two more pieces on the host:
  - a push-token route. The phone registers its Firebase token with each
    host; this is a new mesh route at view level, kept per device;
  - a Firebase sender on the host. It sends content-free data messages
    (`show` with an id, or `clear` with an id). The app wakes, fetches the
    session name over the mesh, and shows or clears the notification.
- **The Spark:** the Mac introduces the phone (MESH-AUTH D5). The phone app
  needs a step to accept introduced devices, and the Spark needs the P-256
  key change first.
