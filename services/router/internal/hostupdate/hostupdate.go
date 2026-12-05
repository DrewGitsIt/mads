// Package hostupdate is the Router's kind of host action (internal/hostaction)
// for an update a paired admin device asks of this host
// (docs/RELEASES-DESIGN.md decisions 25 and 26): "stage this version, then
// switch to it when idle", as one request.
//
// The Router does none of the update's work. The Update Service (services/update)
// checks, downloads and verifies, and writes the switch request; `mads up`
// switches. This kind drives them in order for one starter, keeps the live
// detail only that starter should read (the download's progress), and ends
// once the switch is requested:
//
//	checking → downloading → staged → switch_requested
//	         ↘ failed | cancelled
//
// A request for a version other than the one this host's own verified check
// offers is refused up front (ErrNotOffered), and a dev, dirty or unstamped
// host refuses (ErrDevBuild), as does one whose services `mads up` didn't
// start (ErrNotSupervised): nothing there would carry out the switch. The switch is always "when idle": there is no
// remote "Restart now". Past the point of asking for the switch the action
// is over, and cancelling it (a grant drop, an unpair) is a no-op: it is this
// host's user's to postpone ("Later" in the banner).
//
// The milestones in the device activity log (update.requested, as the
// starting device) are this package's; the rest (staged, waiting, switched,
// rolled back) are the Update Service's, so they survive the restart a
// switch is. The requester reads them from this host's event stream.
package hostupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
)

// State is where an update request is.
type State string

const (
	Checking        State = "checking"
	Downloading     State = "downloading"
	Staged          State = "staged"
	SwitchRequested State = "switch_requested"
	Failed          State = "failed"
	Cancelled       State = "cancelled"
)

// Ended reports whether s is final.
func (s State) Ended() bool { return s == SwitchRequested || s == Failed || s == Cancelled }

// Key is what is exclusive: one remote update per host at a time.
const Key = "host"

// freshCheck is how recent this host's own check may be to stand for the
// request's. The asker's click is the user's decision to check (decision 15);
// a check this recent needs no second fetch.
const freshCheck = 10 * time.Minute

// pollEvery is how often the Update Service's status is read while it
// downloads: in-process, for the starter's progress.
const pollEvery = 500 * time.Millisecond

// workTimeout bounds one request's work (the Update Service's own download
// limit is 30 minutes).
const workTimeout = 40 * time.Minute

var (
	// ErrNotFound is an action that doesn't exist or isn't the caller's.
	ErrNotFound = errors.New("no such update request")
	// ErrClosed is a start after the Router began stopping.
	ErrClosed = errors.New("remote updates are shutting down")
	// ErrDevBuild is a request to a host that isn't a release build
	// (decision 7).
	ErrDevBuild = errors.New("this device runs a dev build; updates are for releases")
	// ErrNotSupervised is a request to a host whose services `mads up`
	// didn't start (a source checkout's scripts/app.sh, say): the switch
	// request would be written and never acted on, so nothing is downloaded.
	ErrNotSupervised = errors.New("this device's services weren't started by `mads up` (the mads app starts them that way), so nothing would carry out the switch")
)

// NotOfferedError is a request for a version this host's own check doesn't
// offer: older, equal, unpublished, or simply not what it found.
type NotOfferedError struct{ Want, Offered string }

func (e *NotOfferedError) Error() string {
	if e.Offered == "" {
		return fmt.Sprintf("%s is not an update for this device: its own check finds no newer release", e.Want)
	}
	return fmt.Sprintf("%s is not the release this device's own check offers (%s)", e.Want, e.Offered)
}

// BusyError is a start while another device's update request holds the host.
type BusyError struct{ Holder hostaction.Starter }

func (e *BusyError) Error() string { return "an update is being requested by " + e.Holder.String() }

// UnavailableError is the Update Service not answering or refusing.
type UnavailableError struct{ Detail string }

func (e *UnavailableError) Error() string { return e.Detail }

// Options configures a Runner.
type Options struct {
	// UpdateURL is the Update Service's base URL ("" is unconfigured: every
	// start answers *UnavailableError).
	UpdateURL string
	// Token is the install token (the Update Service's door); nil sends none
	// (tests).
	Token func() string
	// HTTP is the client for the Update Service; nil is a default.
	HTTP *http.Client
	// Milestones is where update.requested goes (hostaction.AppendTo); nil
	// records nothing.
	Milestones func(ctx context.Context, m hostaction.Milestone)
	// LongPoll is hostaction's default when zero.
	LongPoll time.Duration
	// PollEvery is how often download progress is read; 500 ms when zero.
	PollEvery time.Duration
}

// View is a request as its starter reads it.
type View struct {
	ID      string `json:"id"`
	Target  string `json:"target"`
	State   State  `json:"state"`
	Version int64  `json:"version"`
	// Done and Total are the download's bytes while Downloading.
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Runner holds this Router's remote update requests.
type Runner struct {
	opts Options
	host *hostaction.Runner
	up   *client
}

type kind struct{}

func (kind) Name() string { return "update" }

// Level is admin: an update replaces the software this host runs.
func (kind) Level() contracts.GrantLevel { return contracts.GrantAdmin }

func (kind) Cancel(a *hostaction.Action, reason string) {
	r := a.Data.(*request)
	if r.state.Ended() {
		return
	}
	r.end(a, Cancelled, reason)
}

// Milestone is update.requested, once, as the starting device.
func (kind) Milestone(a *hostaction.Action) (hostaction.Milestone, bool) {
	r := a.Data.(*request)
	if r.recorded {
		return hostaction.Milestone{}, false
	}
	r.recorded = true
	return hostaction.Milestone{
		Type:    contracts.UpdateRequested,
		Payload: contracts.UpdateRequestedPayload{Version: r.target, By: by(a.Starter)},
		Detail:  r.view(a),
	}, true
}

func by(st hostaction.Starter) *contracts.UpdateBy {
	if st.Local() {
		return nil
	}
	return &contracts.UpdateBy{Device: st.Device, Name: st.Name}
}

func upBy(st hostaction.Starter) *upctl.By {
	if st.Local() {
		return nil
	}
	return &upctl.By{Device: st.Device, Name: st.Name}
}

// request is one action's state, under the host runner's lock.
type request struct {
	target   string
	cancel   context.CancelFunc
	recorded bool

	state       State
	done, total int64
	reason      string
}

func (r *request) view(a *hostaction.Action) View {
	return View{ID: a.ID, Target: r.target, State: r.state, Version: a.Version(), Done: r.done, Total: r.total, Reason: r.reason}
}

// end settles r in a final state. Under the lock.
func (r *request) end(a *hostaction.Action, s State, reason string) {
	if r.state.Ended() {
		return
	}
	r.state, r.reason = s, reason
	r.cancel()
	a.Finish()
}

// New returns a Runner.
func New(opts Options) *Runner {
	if opts.PollEvery <= 0 {
		opts.PollEvery = pollEvery
	}
	ho := hostaction.Options{LongPoll: opts.LongPoll}
	if opts.Milestones != nil {
		ho.Record = opts.Milestones
	}
	return &Runner{opts: opts, host: hostaction.New(kind{}, ho), up: newClient(opts)}
}

// Host is the hostaction runner, for the grant follower
// (hostaction.FollowGrants).
func (r *Runner) Host() *hostaction.Runner { return r.host }

// Close cancels every request not yet past asking for its switch and waits
// (up to ctx) for the work to end.
func (r *Runner) Close(ctx context.Context) { r.host.Close(ctx, "The Router is stopping") }

func mapErr(err error) error {
	var busy *hostaction.BusyError
	switch {
	case errors.As(err, &busy):
		return &BusyError{Holder: busy.Holder}
	case errors.Is(err, hostaction.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, hostaction.ErrClosed):
		return ErrClosed
	}
	return err
}

// Start asks this host to update to target on behalf of st. It judges the
// request against this host's own check before anything is recorded or
// downloaded (so a wrong version or a dev build is an error here, not a
// failed action), then stages and requests the switch in the background.
func (r *Runner) Start(ctx context.Context, st hostaction.Starter, target string) (View, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return View{}, &NotOfferedError{}
	}
	if err := r.up.judge(ctx, target); err != nil {
		return View{}, err
	}
	wctx, cancel := context.WithTimeout(context.Background(), workTimeout)
	q := &request{target: target, cancel: cancel, state: Checking}
	var v View
	_, err := r.host.Start(hostaction.StartRequest{
		Scope: "", Key: Key, Starter: st, Data: q, Context: ctx,
		ReplaceReason: "Replaced by a new request from the same device",
	}, func(a *hostaction.Action) error {
		q.state = Downloading
		r.host.Track(func() { r.work(wctx, a, q, st) })
		v = q.view(a)
		return nil
	})
	if err != nil {
		cancel()
		return View{}, mapErr(err)
	}
	log.Printf("hostupdate: %s asked this device to update to %s", st, target)
	return v, nil
}

// work stages the release and asks for the switch.
func (r *Runner) work(ctx context.Context, a *hostaction.Action, q *request, st hostaction.Starter) {
	fail := func(err error) {
		r.host.Lock()
		defer r.host.Unlock()
		if q.state.Ended() {
			return
		}
		msg := err.Error()
		if ctx.Err() != nil {
			msg = "stopped"
		}
		log.Printf("hostupdate: update to %s for %s: %s", q.target, st, msg)
		q.end(a, Failed, msg)
	}
	by := upBy(st)

	if err := r.up.stage(ctx, q.target, by); err != nil {
		fail(err)
		return
	}
	if err := r.follow(ctx, a, q); err != nil {
		fail(err)
		return
	}

	r.host.Lock()
	if q.state.Ended() {
		r.host.Unlock()
		return
	}
	q.state, q.done = Staged, q.total
	a.Bump()
	r.host.Unlock()

	applyErr := r.up.apply(ctx, q.target, by)
	r.host.Lock()
	defer r.host.Unlock()
	if q.state.Ended() {
		// Cancelled (a grant drop) while the request was in flight: it may
		// have been written. Withdraw it; nothing past asking is ours.
		if applyErr == nil || ctx.Err() != nil {
			go func() {
				wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := r.up.withdraw(wctx); err != nil {
					log.Printf("hostupdate: withdraw the request for %s: %v", q.target, err)
				}
			}()
		}
		return
	}
	if applyErr != nil {
		log.Printf("hostupdate: update to %s for %s: %v", q.target, st, applyErr)
		q.end(a, Failed, applyErr.Error())
		return
	}
	q.end(a, SwitchRequested, "")
}

// follow reads the Update Service's status until the target is staged,
// bumping when the download's progress changes (the starter's long-poll).
func (r *Runner) follow(ctx context.Context, a *hostaction.Action, q *request) error {
	t := time.NewTicker(r.opts.PollEvery)
	defer t.Stop()
	lost := 0
	for {
		s, err := r.up.status(ctx)
		if err != nil {
			return err
		}
		switch s.Stage.Phase {
		case "failed":
			return errors.New(orDefault(s.Stage.Detail, "the download failed"))
		case "staged":
			if s.Stage.Version == q.target {
				return nil
			}
			lost++
		case "downloading":
			lost = 0
			r.host.Lock()
			if !q.state.Ended() && (q.done != s.Stage.Done || q.total != s.Stage.Total) {
				q.done, q.total = s.Stage.Done, s.Stage.Total
				a.Bump()
			}
			r.host.Unlock()
		default:
			lost++
		}
		// Idle, or staged as something else: the download this request
		// started is gone (another request replaced it, or it never took).
		if lost > 6 {
			return errors.New("the release was not staged")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Get is the request id's view once its version is past after, waiting up to
// the long-poll for it.
func (r *Runner) Get(ctx context.Context, st hostaction.Starter, id string, after int64) (View, error) {
	var v View
	err := r.host.Wait(ctx, id, "", st, after, func(a *hostaction.Action) { v = a.Data.(*request).view(a) })
	if err != nil {
		return View{}, mapErr(err)
	}
	return v, nil
}

// Cancel stops the request id before its switch is requested. After that it
// does nothing: the switch is this host's.
func (r *Runner) Cancel(st hostaction.Starter, id string) error {
	return mapErr(r.host.With(id, "", st, func(a *hostaction.Action) error {
		r.host.Cancel(a, "Cancelled by "+st.String())
		return nil
	}))
}

// client talks to the Update Service as the install token's holder.
type client struct {
	base  string
	token func() string
	http  *http.Client
}

func newClient(o Options) *client {
	h := o.HTTP
	if h == nil {
		h = &http.Client{Timeout: 45 * time.Second}
	}
	return &client{base: strings.TrimRight(o.UpdateURL, "/"), token: o.Token, http: h}
}

type checkResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version"`
	UpdateAvailable bool      `json:"update_available"`
	DevBuild        bool      `json:"dev_build"`
	Detail          string    `json:"detail"`
	CheckedAt       time.Time `json:"checked_at"`
}

type statusResult struct {
	Check      *checkResult `json:"check"`
	Supervisor struct {
		Present bool `json:"present"`
	} `json:"supervisor"`
	Stage struct {
		Phase   string `json:"phase"`
		Version string `json:"version"`
		Done    int64  `json:"done"`
		Total   int64  `json:"total"`
		Detail  string `json:"detail"`
	} `json:"stage"`
}

// do sends a request to the Update Service; a non-2xx answer is an error
// carrying its message, with the status.
func (c *client) do(ctx context.Context, method, path string, body, out any) (int, error) {
	if c.base == "" {
		return 0, &UnavailableError{Detail: "the Update Service is not configured"}
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != nil {
		localauth.SetBearer(req, c.token())
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, &UnavailableError{Detail: "the Update Service is not answering: " + err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.TrimSpace(e.Error)
		if msg == "" {
			msg = resp.Status
		}
		return resp.StatusCode, errors.New(msg)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("the Update Service's answer: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// judge is the request checked against this host's own verified check,
// running the check when the last one is stale or says otherwise.
func (c *client) judge(ctx context.Context, target string) error {
	var st statusResult
	if _, err := c.do(ctx, http.MethodGet, "/update/status", nil, &st); err != nil {
		return asUnavailable(err)
	}
	chk := st.Check
	if chk == nil || time.Since(chk.CheckedAt) > freshCheck || !offers(chk, target) {
		var res checkResult
		if _, err := c.do(ctx, http.MethodPost, "/update/check", nil, &res); err != nil {
			return asUnavailable(err)
		}
		chk = &res
	}
	switch {
	case chk.DevBuild:
		return ErrDevBuild
	case !st.Supervisor.Present:
		return ErrNotSupervised
	case !offers(chk, target):
		offered := ""
		if chk.UpdateAvailable {
			offered = chk.LatestVersion
		} else if chk.Detail != "" {
			return &UnavailableError{Detail: chk.Detail}
		}
		return &NotOfferedError{Want: target, Offered: offered}
	}
	return nil
}

func offers(c *checkResult, target string) bool {
	return c != nil && !c.DevBuild && c.UpdateAvailable && c.LatestVersion == target
}

func asUnavailable(err error) error {
	var u *UnavailableError
	if errors.As(err, &u) {
		return err
	}
	return &UnavailableError{Detail: err.Error()}
}

func (c *client) stage(ctx context.Context, target string, by *upctl.By) error {
	_, err := c.do(ctx, http.MethodPost, "/update/stage", map[string]any{"version": target, "by": by}, nil)
	return err
}

func (c *client) status(ctx context.Context) (statusResult, error) {
	var s statusResult
	_, err := c.do(ctx, http.MethodGet, "/update/status", nil, &s)
	return s, err
}

func (c *client) apply(ctx context.Context, target string, by *upctl.By) error {
	_, err := c.do(ctx, http.MethodPost, "/update/apply", map[string]any{"mode": upctl.ModeWhenIdle, "version": target, "by": by}, nil)
	return err
}

func (c *client) withdraw(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodDelete, "/update/apply", nil, nil)
	return err
}
