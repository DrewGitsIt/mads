// Package harnessaction runs harness pins and updates through the Router's
// hostaction runner, so a paired device can ask this host to do them
// (docs/HARNESS-DETECTION-DESIGN.md increment 4; docs/RELEASES-DESIGN.md
// decisions 19-26). The work itself is pkg/harnessinv's: this package adds
// only what hostaction gives every remote action. That is:
//   - the action is bound to its starter;
//   - a device's action is recorded as milestones under its actor, so it
//     shows in that device's activity log;
//   - one action at a time per harness;
//   - a device's running update is cancelled when its grant here drops
//     below admin.
//
// Local requests go through the same path: the runner treats this device's
// own user as a starter and records nothing for it, so there is one code
// path, not two.
package harnessaction

import (
	"context"
	"errors"
	"strings"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
)

// Actions owns the two kinds' runners.
type Actions struct {
	svc    *harnessinv.Service
	update *hostaction.Runner
	pin    *hostaction.Runner
}

// New returns the harness actions over svc; record is hostaction's
// milestone sink (hostaction.AppendTo), nil in tests that don't read it.
func New(svc *harnessinv.Service, record func(context.Context, hostaction.Milestone)) *Actions {
	a := &Actions{svc: svc}
	a.update = hostaction.New(updateKind{a}, hostaction.Options{Record: record})
	a.pin = hostaction.New(pinKind{}, hostaction.Options{Record: record})
	return a
}

// Runners are this package's hostaction runners, for FollowGrants and
// shutdown.
func (a *Actions) Runners() []*hostaction.Runner { return []*hostaction.Runner{a.update, a.pin} }

// Close cancels whatever is running.
func (a *Actions) Close(ctx context.Context) {
	for _, r := range a.Runners() {
		r.Close(ctx, "This device is shutting down")
	}
}

// Level is what both kinds need from a relayed device: admin (releases
// decision 25: changing what runs on a host is an admin's call).
const Level = contracts.GrantAdmin

// UpdateView is an update action as its starter sees it.
type UpdateView struct {
	ID      string               `json:"id"`
	Version int64                `json:"version"`
	Ended   bool                 `json:"ended"`
	Job     harnessinv.UpdateJob `json:"job"`
	// Reason is why it was cancelled, when it was.
	Reason string `json:"reason,omitempty"`
}

type updateState struct {
	job    harnessinv.UpdateJob
	reason string
}

func updateView(a *hostaction.Action) UpdateView {
	st := a.Data.(*updateState)
	return UpdateView{ID: a.ID, Version: a.Version(), Ended: a.Ended(), Job: st.job, Reason: st.reason}
}

type updateKind struct{ a *Actions }

func (updateKind) Name() string                { return "harness-update" }
func (updateKind) Level() contracts.GrantLevel { return Level }

// Cancel stops the running command; the job's own end (failed,
// "cancelled") finishes the action.
func (k updateKind) Cancel(a *hostaction.Action, reason string) {
	st := a.Data.(*updateState)
	st.reason = reason
	a.Bump()
	k.a.svc.CancelUpdate(a.Key)
}

func (updateKind) Milestone(a *hostaction.Action) (hostaction.Milestone, bool) {
	st := a.Data.(*updateState)
	j := st.job
	p := contracts.HarnessActionPayload{Harness: j.Harness, Command: strings.Join(j.Argv, " "), FromVersion: j.FromVersion, ToVersion: j.ToVersion, Error: j.Error}
	typ := contracts.HarnessUpdateRequested
	switch j.State {
	case harnessinv.UpdateSucceeded:
		typ = contracts.HarnessUpdateDone
	case harnessinv.UpdateFailed:
		typ = contracts.HarnessUpdateFailed
		if st.reason != "" {
			p.Error = "cancelled: " + st.reason
		}
	}
	return hostaction.Milestone{Type: typ, Payload: p, Detail: updateView(a)}, true
}

// StartUpdate starts harness id's update for st. Errors: harnessinv's
// ErrUnknownHarness, ErrNoUpdateCommand, ErrUpdateRunning, or a
// *hostaction.BusyError when another device's action holds the harness.
func (a *Actions) StartUpdate(ctx context.Context, id string, st hostaction.Starter) (UpdateView, error) {
	var v UpdateView
	_, err := a.update.Start(hostaction.StartRequest{
		Key: id, Starter: st, Data: &updateState{}, Context: ctx,
		ReplaceReason: "A new update was started",
	}, func(act *hostaction.Action) error {
		job, err := a.svc.StartUpdateNotify(ctx, id, func(done harnessinv.UpdateJob) {
			a.update.Lock()
			defer a.update.Unlock()
			act.Data.(*updateState).job = done
			act.Bump()
			act.Finish()
		})
		if err != nil {
			return err
		}
		act.Data.(*updateState).job = job
		v = updateView(act)
		return nil
	})
	return v, err
}

// WaitUpdate is the starter's long-poll on its update action: answers once
// the action's version passes after (or LongPoll elapses).
func (a *Actions) WaitUpdate(ctx context.Context, actionID string, st hostaction.Starter, after int64) (UpdateView, error) {
	var v UpdateView
	err := a.update.Wait(ctx, actionID, "", st, after, func(act *hostaction.Action) { v = updateView(act) })
	return v, err
}

// CancelUpdate cancels the starter's own running update action.
func (a *Actions) CancelUpdate(actionID string, st hostaction.Starter) error {
	return a.update.With(actionID, "", st, func(act *hostaction.Action) error {
		a.update.Cancel(act, "Cancelled by "+st.String())
		return nil
	})
}

type pinState struct{ harness, path string }

type pinKind struct{}

func (pinKind) Name() string                      { return "harness-pin" }
func (pinKind) Level() contracts.GrantLevel       { return Level }
func (pinKind) Cancel(*hostaction.Action, string) {}
func (pinKind) Milestone(a *hostaction.Action) (hostaction.Milestone, bool) {
	// Instantaneous: only its end is worth a line in the activity log.
	if !a.Ended() {
		return hostaction.Milestone{}, false
	}
	st := a.Data.(*pinState)
	return hostaction.Milestone{Type: contracts.HarnessPinChanged, Payload: contracts.HarnessActionPayload{Harness: st.harness, Path: st.path}}, true
}

// SetPin pins harness id to path ("" clears it) for st, recorded like any
// host action. harnessinv's validation stands: only a found, usable copy.
func (a *Actions) SetPin(ctx context.Context, id, path string, st hostaction.Starter) (harnessinv.Inventory, error) {
	var inv harnessinv.Inventory
	act, err := a.pin.Start(hostaction.StartRequest{
		Key: id, Starter: st, Data: &pinState{harness: id, path: path}, Context: ctx,
	}, func(*hostaction.Action) error {
		var err error
		inv, err = a.svc.SetPin(ctx, id, path)
		return err
	})
	if err != nil {
		return inv, err
	}
	// Ended outside begin: Start registers the action as live only after
	// begin returns, and an action must leave the live set when it ends.
	a.pin.Lock()
	act.Finish()
	a.pin.Unlock()
	return inv, nil
}

// IsBusy reports err as another starter holding the harness.
func IsBusy(err error) (hostaction.Starter, bool) {
	var busy *hostaction.BusyError
	if errors.As(err, &busy) {
		return busy.Holder, true
	}
	return hostaction.Starter{}, false
}
