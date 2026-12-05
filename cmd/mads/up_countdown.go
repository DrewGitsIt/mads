package main

// The two handshakes between `mads up` and the app that started it around a
// switch (docs/RELEASES-DESIGN.md decisions 30 and 32; "As built (one-click
// mechanism)").
//
// Before the switch, a countdown. With a shell attached, an idle device does
// not stop its services at once: `mads up` writes phase "countdown" with a
// deadline, and the window counts down 3 seconds. The window answers
// (POST /update/countdown) with proceed, which releases the switch early, or
// cancel, which withdraws the request. `mads up` goes ahead at the deadline
// whether or not anything answered: 3 seconds plus a grace for the window to
// notice, so a host nobody is looking at, a closed window, a window of a shell
// too old to count, and a remote update are held up by at most that. No shell
// (headless), and a request in mode now (a developer at the terminal), skip
// it.
//
// After the switch, a record. The new `mads up` asks the Update Service to put
// the outcome's milestone (update.switched or update.rolled_back) in the log
// and marks the switch "recorded" in run/up.json once it is there. A shell that
// relaunches itself waits for that mark: quitting clears up.json, and the
// Update Service's own watcher (a 2 s poll) would never have read the outcome
// (the spike's relaunch right after "done" lost the event 3 times of 3). The
// writer of the event, not a timer, says it is safe to go.

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
)

const (
	// upCountdown is the seconds the window counts; upCountdownGrace what
	// `mads up` adds before it stops waiting for an answer.
	upCountdown      = 3 * time.Second
	upCountdownGrace = 4 * time.Second
	upCountdownPoll  = 100 * time.Millisecond

	// upRecordFor bounds how long the new `mads up` keeps asking the Update
	// Service to record the outcome (it may still be starting).
	upRecordFor   = 30 * time.Second
	upRecordEvery = 250 * time.Millisecond
)

// envCountdown and envCountdownGrace override the two durations (Go syntax,
// "0s" for none). They exist for tests and the end-to-end script; nothing in
// the product sets them.
const (
	envCountdown      = "MADS_UP_COUNTDOWN"
	envCountdownGrace = "MADS_UP_COUNTDOWN_GRACE"
)

func envDuration(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return def
}

type countdownResult int

const (
	countdownGo      countdownResult = iota // go ahead and switch
	countdownStopped                        // withdrawn, replaced or shutting down: not switching
	countdownBusy                           // something started working meanwhile: back to waiting
)

// wantsCountdown: a shell is attached to take it, and this is not a request
// that asked to skip waiting.
func (u *upRun) wantsCountdown(req upctl.Request) bool {
	return req.Mode == upctl.ModeWhenIdle && u.app.HasApp()
}

// runCountdown holds the switch for the window's countdown. It blocks (up to
// the deadline) in `mads up`'s own loop: the services it supervises are about
// to be stopped by the switch anyway.
func (u *upRun) runCountdown(ctx context.Context, req upctl.Request) countdownResult {
	_ = upctl.ClearProceed(u.home)
	defer func() { _ = upctl.ClearProceed(u.home) }()
	deadline := time.Now().Add(u.countdown + u.countdownGrace)
	u.logf("update to %s: idle; counting down %s (going ahead at the latest in %s)", req.Name, u.countdown, time.Until(deadline).Round(time.Second))
	u.setSwitch(forRequest(&upctl.SwitchState{
		Phase: upctl.PhaseCountdown, To: req.Name, Mode: req.Mode,
		Deadline: deadline.UTC(), CountdownSeconds: int(u.countdown / time.Second),
	}, req))
	tick := time.NewTicker(upCountdownPoll)
	defer tick.Stop()
	for {
		cur, err := upctl.ReadRequest(u.home)
		switch {
		case err != nil || cur == nil:
			u.logf("update to %s withdrawn during the countdown", req.Name)
			u.setSwitch(nil)
			return countdownStopped
		case !sameRequest(*cur, req):
			return countdownStopped // replaced: the next poll starts over with it
		}
		if upctl.ProceedFor(u.home, req.RequestedAt) {
			u.logf("update to %s: the window finished its countdown", req.Name)
			break
		}
		if !time.Now().Before(deadline) {
			u.logf("update to %s: no answer from the window; going ahead", req.Name)
			break
		}
		select {
		case <-ctx.Done():
			return countdownStopped
		case <-tick.C:
		}
	}
	// Someone may have started something in those seconds.
	busy, idle, detail := busyCheck(ctx, http.DefaultClient, u.routerAddr, u.token)
	if !idle {
		sw := forRequest(&upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: req.Name, Mode: req.Mode, Detail: detail}, req)
		if detail == "" {
			sw.Busy = &busy
		}
		u.setSwitch(sw)
		r := req
		u.pending, u.lastIdle = &r, time.Now()
		return countdownBusy
	}
	return countdownGo
}

// recordOutcome asks the Update Service to write the carried outcome's
// milestone and, once it says it is in the log, hands the outcome to the
// supervise loop to mark recorded. It gives up after upRecordFor (the
// Update Service is not critical); the shell then waits out its own bound.
func (u *upRun) recordOutcome(ctx context.Context, sw upctl.SwitchState) {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(upRecordFor)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		if u.flushMilestone(ctx, client) {
			select {
			case u.recorded <- sw:
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(upRecordEvery):
		}
	}
	u.logf("the Update Service did not record the %s of %s in %s; a shell that waits for it will go on without", sw.Phase, sw.To, upRecordFor)
}

func (u *upRun) flushMilestone(ctx context.Context, client *http.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+u.updateAddr+"/update/milestones/flush", nil)
	if err != nil {
		return false
	}
	localauth.SetBearer(req, u.token)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// markRecorded sets Recorded on the switch the supervise loop still carries,
// if it is the one that was recorded (a newer request's state is not ours to edit).
func (u *upRun) markRecorded(done upctl.SwitchState) {
	if u.sw == nil || u.sw.Phase != done.Phase || !u.sw.RequestedAt.Equal(done.RequestedAt) || u.sw.To != done.To {
		return
	}
	sw := *u.sw
	sw.Recorded = true
	u.setSwitch(&sw)
}
