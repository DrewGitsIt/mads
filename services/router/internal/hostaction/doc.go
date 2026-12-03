// Package hostaction is the Router's runner for actions a paired device asks
// this host to take (docs/RELEASES-DESIGN.md decisions 25 and 26): sign in to
// a session's login, update this host (internal/hostupdate), and later pin a
// harness. It owns what
// every such action shares and nothing about any one of them:
//
//   - Starter binding. An action belongs to whoever started it: a paired
//     device, by the fingerprint the Mesh Service stamped on the relayed
//     request (and its name), or this device's own user. Every lookup by id
//     answers ErrNotFound for anyone else, so another device can't tell an
//     action exists. A local caller (Device "") sees only local actions, as
//     a device sees only its own.
//   - Live private state with a long-poll. The kind keeps its state in
//     Action.Data, under the runner's lock; every change calls Action.Bump,
//     and Runner.Wait holds a GET open (LongPoll, 25 s) until the version
//     passes the caller's. This state is never written to the event log.
//   - One at a time per key. Start answers *BusyError, naming the holder,
//     when another starter's live action has the same key; the same starter
//     replaces its own.
//   - Durable milestones. A device-started action's start and end (and any
//     the kind adds with Runner.Record) are handed, in order, to the sink
//     (Options.Record; AppendTo appends them to the Data Service) under the
//     start request's context values, so the Data Service stamps the device
//     as the event's actor and they show in the device activity log. A
//     milestone names its own event type and payload and never carries a
//     secret. Events may have no session id (Milestone.SessionID ""): the
//     Data Service stores it as NULL and the device activity query selects
//     on the actor, so an update's events appear there too.
//   - Grant following. FollowGrants watches device.grant_changed and
//     device.unpaired and cancels a device's live actions once its level here
//     drops below the kind's Level, or it is unpaired.
//   - Request identity. Identify turns a request into its Starter (refusing
//     a relayed request that names no device); RelayedLevel and HasLevel read
//     the level the Mesh Service stamped.
//
// # Writing a kind
//
// A kind is a type implementing Kind plus the code that does the work. The
// kind owns one Runner (New(kind, Options)), so keys never collide between
// kinds and a Router runs one Runner per kind; give FollowGrants and the
// shutdown path each of them. The shape of a kind:
//
//	type thing struct{ ... }   // the kind's live state, kept in Action.Data
//
//	a, err := runner.Start(hostaction.StartRequest{
//	    Scope: ..., Key: ..., Starter: st, Data: &thing{}, Context: r.Context(),
//	    ReplaceReason: "...",
//	}, func(a *hostaction.Action) error {
//	    // Under the lock: begin the work (spawn it, or start a goroutine
//	    // with runner.Track) and capture the first view to return.
//	})
//
// and later, from handlers:
//
//	runner.With(id, scope, st, func(a *hostaction.Action) error { ... })
//	runner.Wait(ctx, id, scope, st, after, func(a *hostaction.Action) { v = view(a) })
//
// Locking: Runner.Lock guards every Action's Data. Code that changes the
// state outside a Runner method (a goroutine reading the work's output)
// takes Lock, changes it, calls a.Bump, and Unlock; to end the action it
// calls a.Finish (under the lock) once the final state is set. Kind.Cancel
// and Kind.Milestone are called with the lock held.
//
// Scope is who else the id is bound to besides the starter: sign-in uses the
// session id (a sign-in is looked up under its own session's route), a
// per-host action uses "". Key is what is exclusive: sign-in's login
// account, an update's host, a harness pin's harness id.
package hostaction
