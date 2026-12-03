package hostaction_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
)

// thing is a second kind, nothing like sign-in: a host-level action with no
// session, admin only, whose work is a flag the test flips.
type thing struct {
	step      string
	cancelled string
}

type thingKind struct{ level contracts.GrantLevel }

func (thingKind) Name() string                  { return "thing" }
func (k thingKind) Level() contracts.GrantLevel { return k.level }
func (thingKind) Cancel(a *hostaction.Action, reason string) {
	t := a.Data.(*thing)
	t.step, t.cancelled = "cancelled", reason
	a.Finish()
}

func (thingKind) Milestone(a *hostaction.Action) (hostaction.Milestone, bool) {
	t := a.Data.(*thing)
	if t.step == "secret-step" {
		return hostaction.Milestone{}, false // a kind may skip one
	}
	return hostaction.Milestone{
		Type: contracts.SessionDeviceSignIn, Payload: map[string]string{"step": t.step}, Detail: t.step,
	}, true
}

var (
	local = hostaction.Starter{}
	phone = hostaction.Starter{Device: "fp-phone", Name: "phone"}
	mac   = hostaction.Starter{Device: "fp-mac", Name: "mac"}
)

func newRunner(k contracts.GrantLevel, mod func(*hostaction.Options)) *hostaction.Runner {
	o := hostaction.Options{LongPoll: 300 * time.Millisecond}
	if mod != nil {
		mod(&o)
	}
	return hostaction.New(thingKind{k}, o)
}

func start(t *testing.T, r *hostaction.Runner, key string, st hostaction.Starter) *hostaction.Action {
	return startCtx(context.Background(), t, r, key, st)
}

func startCtx(ctx context.Context, t *testing.T, r *hostaction.Runner, key string, st hostaction.Starter) *hostaction.Action {
	t.Helper()
	a, err := r.Start(hostaction.StartRequest{Scope: "scope", Key: key, Starter: st, Data: &thing{step: "started"}, Context: ctx, ReplaceReason: "replaced"},
		func(*hostaction.Action) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func with(r *hostaction.Runner, a *hostaction.Action, st hostaction.Starter) error {
	return r.With(a.ID, a.Scope, st, func(*hostaction.Action) error { return nil })
}

func TestBoundToItsStarter(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, nil)
	a := start(t, r, "k", phone)
	if len(a.ID) != 32 {
		t.Fatalf("id %q is not 128 random bits", a.ID)
	}
	if err := with(r, a, phone); err != nil {
		t.Fatalf("its starter: %v", err)
	}
	// Anyone else, this device's own user included, and a wrong scope: one
	// answer.
	for name, err := range map[string]error{
		"another device": with(r, a, mac),
		"the local user": with(r, a, local),
		"wrong scope":    r.With(a.ID, "other", phone, func(*hostaction.Action) error { return nil }),
		"no such id":     r.With("nope", "scope", phone, func(*hostaction.Action) error { return nil }),
	} {
		if !errors.Is(err, hostaction.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}
	// And a local action is the local user's alone.
	l := start(t, r, "k2", local)
	if err := with(r, l, local); err != nil {
		t.Fatal(err)
	}
	if err := with(r, l, phone); !errors.Is(err, hostaction.ErrNotFound) {
		t.Fatalf("a device reading a local action: %v", err)
	}
	if err := r.Wait(context.Background(), l.ID, "scope", phone, 0, func(*hostaction.Action) { t.Error("read") }); !errors.Is(err, hostaction.ErrNotFound) {
		t.Fatalf("Wait by another: %v", err)
	}
}

func TestLongPoll(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, nil)
	a := start(t, r, "k", phone)
	read := func(after int64) (v int64, took time.Duration) {
		t0 := time.Now()
		if err := r.Wait(context.Background(), a.ID, "scope", phone, after, func(a *hostaction.Action) { v = a.Version() }); err != nil {
			t.Fatal(err)
		}
		return v, time.Since(t0)
	}
	// Past the version already: at once.
	if v, took := read(0); v != 1 || took > 100*time.Millisecond {
		t.Fatalf("v=%d took %v", v, took)
	}
	// Nothing new: held for the long-poll, then as it is.
	if v, took := read(1); v != 1 || took < 250*time.Millisecond {
		t.Fatalf("timeout: v=%d took %v", v, took)
	}
	// A change wakes it.
	go func() {
		time.Sleep(50 * time.Millisecond)
		r.Lock()
		a.Data.(*thing).step = "next"
		a.Bump()
		r.Unlock()
	}()
	if v, took := read(1); v != 2 || took > 250*time.Millisecond {
		t.Fatalf("wake: v=%d took %v", v, took)
	}
	// So does the caller going away.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	t0 := time.Now()
	if err := r.Wait(ctx, a.ID, "scope", phone, 2, func(*hostaction.Action) {}); err != nil || time.Since(t0) > 250*time.Millisecond {
		t.Fatalf("ctx: %v after %v", err, time.Since(t0))
	}
}

func TestOneAtATimePerKey(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, nil)
	first := start(t, r, "host", phone)

	_, err := r.Start(hostaction.StartRequest{Key: "host", Starter: mac, Data: &thing{}}, func(*hostaction.Action) error { return nil })
	var busy *hostaction.BusyError
	if !errors.As(err, &busy) || busy.Holder != phone {
		t.Fatalf("another device's start: %v", err)
	}
	// This device's own user is another holder too.
	if _, err := r.Start(hostaction.StartRequest{Key: "host", Starter: local, Data: &thing{}}, func(*hostaction.Action) error { return nil }); !errors.As(err, &busy) {
		t.Fatalf("local start: %v", err)
	}
	// Another key is free.
	start(t, r, "other-host", mac)
	// The same starter replaces its own.
	second := start(t, r, "host", phone)
	if first.Data.(*thing).cancelled != "replaced" {
		t.Errorf("old = %+v", first.Data)
	}
	// A failed begin registers nothing and leaves the key as it was.
	if _, err := r.Start(hostaction.StartRequest{Key: "host", Starter: phone, Data: &thing{}}, func(*hostaction.Action) error { return errors.New("no") }); err == nil {
		t.Fatal("begin error swallowed")
	}
	// Ending frees the key.
	r.Lock()
	r.Cancel(second, "done")
	r.Unlock()
	start(t, r, "host", mac)
	// Ended, still readable by its starter until swept.
	if err := with(r, second, phone); err != nil {
		t.Fatalf("ended: %v", err)
	}
}

func TestEndedIsSwept(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, func(o *hostaction.Options) { o.KeepEnded = 50 * time.Millisecond })
	a := start(t, r, "k", phone)
	r.Lock()
	r.Cancel(a, "x")
	r.Unlock()
	time.Sleep(100 * time.Millisecond)
	if err := with(r, a, phone); !errors.Is(err, hostaction.ErrNotFound) {
		t.Fatalf("after keep: %v", err)
	}
}

type recorded struct {
	ctx context.Context
	m   hostaction.Milestone
}

func TestMilestonesUnderTheStartersContext(t *testing.T) {
	type ctxKey struct{}
	got := make(chan recorded, 8)
	r := newRunner(contracts.GrantAdmin, func(o *hostaction.Options) {
		o.Record = func(ctx context.Context, m hostaction.Milestone) { got <- recorded{ctx, m} }
	})
	// The request's cancellation doesn't reach the record; its values do.
	reqCtx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "device-ctx"))
	a := startCtx(reqCtx, t, r, "k", phone)
	cancel()

	r.Lock()
	a.Data.(*thing).step = "secret-step"
	r.Record(a) // the kind declines this one
	a.Data.(*thing).step = "staged"
	r.Record(a)
	r.Cancel(a, "done")
	r.Unlock()

	var steps []string
	for i := 0; i < 3; i++ {
		select {
		case rec := <-got:
			if rec.ctx.Value(ctxKey{}) != "device-ctx" || rec.ctx.Err() != nil {
				t.Fatalf("record ctx: value=%v err=%v", rec.ctx.Value(ctxKey{}), rec.ctx.Err())
			}
			if rec.m.SessionID != "" {
				t.Errorf("a host-level action's milestone names a session: %q", rec.m.SessionID)
			}
			steps = append(steps, rec.m.Detail.(string))
			if rec.m.Ended != (i == 2) {
				t.Errorf("milestone %d Ended = %v", i, rec.m.Ended)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("only %v recorded", steps)
		}
	}
	if want := []string{"started", "staged", "cancelled"}; steps[0] != want[0] || steps[1] != want[1] || steps[2] != want[2] {
		t.Fatalf("milestones %v, want %v in order", steps, want)
	}
	select {
	case rec := <-got:
		t.Fatalf("a fourth: %+v", rec.m)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestLocalActionsRecordNothing(t *testing.T) {
	var mu sync.Mutex
	n := 0
	r := newRunner(contracts.GrantAdmin, func(o *hostaction.Options) {
		o.Record = func(context.Context, hostaction.Milestone) { mu.Lock(); n++; mu.Unlock() }
	})
	a := start(t, r, "k", local)
	r.Lock()
	r.Cancel(a, "x")
	r.Unlock()
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if n != 0 {
		t.Fatalf("%d records for this device's own user", n)
	}
}

func TestGrantChangedRevokesBelowTheKindsLevel(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, nil)
	live := func(a *hostaction.Action) bool {
		r.Lock()
		defer r.Unlock()
		return !a.Ended()
	}
	a, b, l := start(t, r, "a", phone), start(t, r, "b", mac), start(t, r, "c", local)

	r.GrantChanged("fp-phone", contracts.GrantAdmin, false) // still enough
	if !live(a) {
		t.Fatal("cancelled at admin")
	}
	r.GrantChanged("fp-phone", contracts.GrantControl, false) // admin kind: not enough
	if live(a) || a.Data.(*thing).cancelled == "" {
		t.Fatal("not cancelled on downgrade")
	}
	if !live(b) || !live(l) {
		t.Fatal("another device's or the local action was cancelled")
	}
	r.GrantChanged("fp-mac", "", false) // none
	if live(b) {
		t.Fatal("not cancelled at none")
	}
	if !live(l) {
		t.Fatal("local action cancelled")
	}

	// The same news is no matter to a kind that needs less; unpairing is.
	r2 := newRunner(contracts.GrantChat, nil)
	c := start(t, r2, "c", phone)
	r2.GrantChanged("fp-phone", contracts.GrantChat, false)
	r2.GrantChanged("fp-phone", contracts.GrantAdmin, false)
	r2.Lock()
	ended := c.Ended()
	r2.Unlock()
	if ended {
		t.Fatal("chat kind cancelled at chat")
	}
	r2.GrantChanged("fp-phone", contracts.GrantAdmin, true)
	r2.Lock()
	ended = c.Ended()
	r2.Unlock()
	if !ended {
		t.Fatal("not cancelled on unpair")
	}
	r2.GrantChanged("", "", true) // no fingerprint: nothing, and no local action hit
}

// FollowGrants over the real log: the Data Service writes device.grant_changed
// and device.unpaired with the change.
func TestFollowGrantsFromTheLog(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fp := string(devicekey.FingerprintOf(ed25519.PublicKey(bytes.Repeat([]byte{7}, ed25519.PublicKeySize))))
	no := false
	if err := data.CreatePeer(ctx, &contracts.Peer{Name: "phone", Viewed: &no, Fingerprint: fp, Grant: &contracts.PeerGrant{Level: contracts.GrantControl}}); err != nil {
		t.Fatal(err)
	}
	strict := newRunner(contracts.GrantControl, nil)
	chat := newRunner(contracts.GrantChat, nil)
	dev := hostaction.Starter{Device: fp, Name: "phone"}
	a, c := start(t, strict, "k", dev), start(t, chat, "k", dev)
	go hostaction.FollowGrants(ctx, data, strict, chat)
	time.Sleep(300 * time.Millisecond) // it follows from the head

	ended := func(r *hostaction.Runner, a *hostaction.Action) func() bool {
		return func() bool { r.Lock(); defer r.Unlock(); return a.Ended() }
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 100; i++ {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s didn't happen", what)
	}
	p, err := data.Peer(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	p.Grant = &contracts.PeerGrant{Level: contracts.GrantChat}
	if err := data.UpdatePeer(ctx, &p); err != nil {
		t.Fatal(err)
	}
	eventually("the control kind's cancel at chat", ended(strict, a))
	if ended(chat, c)() {
		t.Fatal("the chat kind's action ended at chat")
	}
	if err := data.DeletePeer(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	eventually("the chat kind's cancel on unpair", ended(chat, c))
}

func TestCloseCancelsAndWaits(t *testing.T) {
	r := newRunner(contracts.GrantAdmin, nil)
	a := start(t, r, "k", phone)
	released := make(chan struct{})
	r.Track(func() { <-released })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	r.Close(ctx, "stopped") // tracked work outlives ctx: Close gives up at it
	if time.Since(t0) < 90*time.Millisecond {
		t.Fatal("Close didn't wait for tracked work")
	}
	close(released)
	if a.Data.(*thing).cancelled != "stopped" {
		t.Fatalf("cancelled = %q", a.Data.(*thing).cancelled)
	}
	_, err := r.Start(hostaction.StartRequest{Key: "n", Starter: phone, Data: &thing{}}, func(*hostaction.Action) error { return nil })
	if !errors.Is(err, hostaction.ErrClosed) {
		t.Fatalf("start after close: %v", err)
	}
}

// relayed is a request as the Router's mesh layer leaves it.
func relayed(t *testing.T, node, fp, level string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	ctx := dataclient.WithMeshRelay(req.Context(), node)
	if fp != "" {
		ctx = dataclient.WithMeshDevice(ctx, fp)
	}
	if level != "" {
		req.Header.Set(contracts.MeshLevelHeader, level)
	}
	return req.WithContext(ctx)
}

func TestIdentify(t *testing.T) {
	if st, ok := hostaction.Identify(httptest.NewRequest(http.MethodGet, "/x", nil)); !ok || st != local || !st.Local() {
		t.Fatalf("local: %+v %v", st, ok)
	}
	if st, ok := hostaction.Identify(relayed(t, "phone", "fp-phone", "")); !ok || st != phone {
		t.Fatalf("relayed: %+v %v", st, ok)
	}
	if _, ok := hostaction.Identify(relayed(t, "phone", "", "")); ok {
		t.Fatal("a relayed request naming no device was identified")
	}
}

func TestLevels(t *testing.T) {
	cases := []struct {
		req  *http.Request
		need contracts.GrantLevel
		want bool
	}{
		{httptest.NewRequest(http.MethodGet, "/x", nil), contracts.GrantAdmin, true}, // this device's user
		{relayed(t, "p", "fp", "admin"), contracts.GrantAdmin, true},
		{relayed(t, "p", "fp", "control"), contracts.GrantAdmin, false},
		{relayed(t, "p", "fp", "chat"), contracts.GrantChat, true},
		{relayed(t, "p", "fp", "view"), contracts.GrantChat, false},
		{relayed(t, "p", "fp", ""), contracts.GrantView, false},
		{relayed(t, "p", "fp", "root"), contracts.GrantView, false}, // not a level
	}
	for i, c := range cases {
		if got := hostaction.HasLevel(c.req, c.need); got != c.want {
			t.Errorf("case %d: HasLevel(%q) = %v", i, c.need, got)
		}
	}
	if l, rel := hostaction.RelayedLevel(relayed(t, "p", "fp", "control")); !rel || l != contracts.GrantControl {
		t.Errorf("RelayedLevel = %q %v", l, rel)
	}
	if _, rel := hostaction.RelayedLevel(httptest.NewRequest(http.MethodGet, "/x", nil)); rel {
		t.Error("an unrelayed request has a level")
	}
}
