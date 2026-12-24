package runner

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
)

// startEffortRunner is startModelRunner for a session bound to a model and
// an effort level, on a fake built with opts (WithEffortSetter for the
// live-apply path).
func startEffortRunner(t *testing.T, model, effort string, opts ...fake.Option) (*Runner, *fake.Fake, <-chan provider.Event) {
	t.Helper()
	ctx := context.Background()
	base := datatest.Start(t)
	bootstrap := dataclient.New(base, "test-bootstrap")
	sess := contracts.Session{Name: "test", Provider: "fake", Model: model, Effort: effort}
	if err := bootstrap.CreateSession(ctx, &sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	data := dataclient.New(base, sess.ID)

	reg := provider.NewRegistry()
	fp := fake.New(opts...)
	if err := reg.Register(fp); err != nil {
		t.Fatalf("register fake: %v", err)
	}
	r := New(sess.ID, data, reg)
	if err := r.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })

	ch, unsubscribe := r.Subscribe()
	t.Cleanup(unsubscribe)
	if err := r.Send(ctx, "echo hi"); err != nil {
		t.Fatalf("send: %v", err)
	}
	drainText(t, ch)
	return r, fp, ch
}

// TestStartPassesRecordEffort: the cold start reads Effort off the session
// record, the same path Model takes — what a woken or restarted session
// runs at.
func TestStartPassesRecordEffort(t *testing.T) {
	_, fp, _ := startEffortRunner(t, "fake-smart", "high")
	if got := fp.StartCalls()[0]; got.Effort != "high" || got.Model != "fake-smart" {
		t.Fatalf("initial start Model/Effort = %q/%q, want fake-smart/high", got.Model, got.Effort)
	}
}

// TestSetEffortCyclesProviderWhenIdle: a session without a live setter gets
// the new level by a cycle resumed by ref, carrying the model unchanged.
func TestSetEffortCyclesProviderWhenIdle(t *testing.T) {
	ctx := context.Background()
	r, fp, _ := startEffortRunner(t, "fake-smart", "low")
	before := len(fp.StartCalls())

	queued, err := r.SetEffort(ctx, "max")
	if err != nil || queued {
		t.Fatalf("SetEffort: queued = %v, err = %v; want false, nil", queued, err)
	}
	calls := fp.StartCalls()
	if len(calls) != before+1 {
		t.Fatalf("provider starts = %d, want %d (one cycle onto the new level)", len(calls), before+1)
	}
	last := calls[len(calls)-1]
	if last.Effort != "max" || last.Model != "fake-smart" {
		t.Fatalf("cycled start Model/Effort = %q/%q, want fake-smart/max", last.Model, last.Effort)
	}
	if last.Resume == "" {
		t.Fatal("cycled start Resume is empty — the switch dropped the conversation")
	}

	// Clearing is a change too: back to the harness default.
	if _, err := r.SetEffort(ctx, ""); err != nil {
		t.Fatalf("SetEffort clear: %v", err)
	}
	calls = fp.StartCalls()
	if len(calls) != before+2 || calls[len(calls)-1].Effort != "" {
		t.Fatalf("after clear: starts = %d, last Effort = %q; want %d, \"\"", len(calls), calls[len(calls)-1].Effort, before+2)
	}
}

// TestSetEffortToLiveLevelIsNoop: re-selecting the live level costs nothing.
func TestSetEffortToLiveLevelIsNoop(t *testing.T) {
	r, fp, _ := startEffortRunner(t, "fake-smart", "high")
	before := len(fp.StartCalls())
	if queued, err := r.SetEffort(context.Background(), "high"); err != nil || queued {
		t.Fatalf("SetEffort: queued = %v, err = %v; want false, nil", queued, err)
	}
	if got := len(fp.StartCalls()); got != before {
		t.Fatalf("provider starts = %d, want %d — the live level must not cycle", got, before)
	}
}

// TestSetEffortLiveSetterSkipsRestart: a session implementing
// provider.EffortSetter takes the level in place — no Start at all — and a
// later cycle (a model switch) relaunches at that level.
func TestSetEffortLiveSetterSkipsRestart(t *testing.T) {
	ctx := context.Background()
	r, fp, _ := startEffortRunner(t, "fake-smart", "low", fake.WithEffortSetter())
	before := len(fp.StartCalls())

	if queued, err := r.SetEffort(ctx, "high"); err != nil || queued {
		t.Fatalf("SetEffort: queued = %v, err = %v; want false, nil", queued, err)
	}
	if got := len(fp.StartCalls()); got != before {
		t.Fatalf("provider starts = %d, want %d — a live setter must not cycle", got, before)
	}
	if got := fp.EffortSetCalls(); !slices.Equal(got, []string{"high"}) {
		t.Fatalf("live SetEffort calls = %v, want [high]", got)
	}

	if _, err := r.SetModel(ctx, "fake-fast"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	calls := fp.StartCalls()
	if last := calls[len(calls)-1]; last.Model != "fake-fast" || last.Effort != "high" {
		t.Fatalf("model-switch start Model/Effort = %q/%q, want fake-fast/high (the live level carried)", last.Model, last.Effort)
	}
}

// TestSetEffortQueuesBehindInFlightTurn: like a model change, a level change
// never interrupts the agent; it lands when the turn ends.
func TestSetEffortQueuesBehindInFlightTurn(t *testing.T) {
	ctx := context.Background()
	r, fp, ch := startEffortRunner(t, "fake-smart", "low")
	before := len(fp.StartCalls())

	if err := r.Send(ctx, "slow"); err != nil {
		t.Fatalf("send slow: %v", err)
	}
	if queued, err := r.SetEffort(ctx, "max"); err != nil || !queued {
		t.Fatalf("SetEffort mid-turn: queued = %v, err = %v; want true, nil", queued, err)
	}
	if got := len(fp.StartCalls()); got != before {
		t.Fatalf("provider starts = %d, want %d — no cycle mid-turn", got, before)
	}
	endTurn(t, r, ch)
	calls := waitForStarts(t, fp, before+1)
	if last := calls[len(calls)-1]; last.Effort != "max" || last.Resume == "" {
		t.Fatalf("deferred start Effort = %q, Resume = %q; want max, non-empty", last.Effort, last.Resume)
	}
}

// TestQueuedModelAndEffortApplyInOneCycle: a model switch and an effort
// change queued behind the same turn cost one process cycle, not two.
func TestQueuedModelAndEffortApplyInOneCycle(t *testing.T) {
	ctx := context.Background()
	r, fp, ch := startEffortRunner(t, "fake-smart", "low")
	before := len(fp.StartCalls())

	if err := r.Send(ctx, "slow"); err != nil {
		t.Fatalf("send slow: %v", err)
	}
	if queued, err := r.SetModel(ctx, "fake-fast"); err != nil || !queued {
		t.Fatalf("SetModel mid-turn: queued = %v, err = %v", queued, err)
	}
	if queued, err := r.SetEffort(ctx, "high"); err != nil || !queued {
		t.Fatalf("SetEffort mid-turn: queued = %v, err = %v", queued, err)
	}
	endTurn(t, r, ch)
	waitForStarts(t, fp, before+1)
	time.Sleep(250 * time.Millisecond) // room for a second, wrong, cycle
	calls := fp.StartCalls()
	if len(calls) != before+1 {
		t.Fatalf("provider starts = %d, want %d — model and effort should share one cycle", len(calls), before+1)
	}
	if last := calls[len(calls)-1]; last.Model != "fake-fast" || last.Effort != "high" {
		t.Fatalf("deferred start Model/Effort = %q/%q, want fake-fast/high", last.Model, last.Effort)
	}
}

// TestSetEffortBackToLiveCancelsQueued: away and back mid-turn is a no-op.
func TestSetEffortBackToLiveCancelsQueued(t *testing.T) {
	ctx := context.Background()
	r, fp, ch := startEffortRunner(t, "fake-smart", "low")
	before := len(fp.StartCalls())

	if err := r.Send(ctx, "slow"); err != nil {
		t.Fatalf("send slow: %v", err)
	}
	if queued, err := r.SetEffort(ctx, "max"); err != nil || !queued {
		t.Fatalf("SetEffort to max: queued = %v, err = %v", queued, err)
	}
	if queued, err := r.SetEffort(ctx, "low"); err != nil || queued {
		t.Fatalf("SetEffort back to live: queued = %v, err = %v; want false, nil", queued, err)
	}
	endTurn(t, r, ch)
	time.Sleep(250 * time.Millisecond)
	if got := len(fp.StartCalls()); got != before {
		t.Fatalf("provider starts = %d, want %d — the cancelled change cycled anyway", got, before)
	}
}

// TestSetModelAndEffortOneCycle: the Router's "model switch that clears the
// effort" lands as a single cycle carrying both.
func TestSetModelAndEffortOneCycle(t *testing.T) {
	r, fp, _ := startEffortRunner(t, "fake-smart", "max")
	before := len(fp.StartCalls())
	if queued, err := r.SetModelAndEffort(context.Background(), "fake-fast", ""); err != nil || queued {
		t.Fatalf("SetModelAndEffort: queued = %v, err = %v", queued, err)
	}
	calls := fp.StartCalls()
	if len(calls) != before+1 {
		t.Fatalf("provider starts = %d, want %d", len(calls), before+1)
	}
	if last := calls[len(calls)-1]; last.Model != "fake-fast" || last.Effort != "" {
		t.Fatalf("start Model/Effort = %q/%q, want fake-fast/\"\"", last.Model, last.Effort)
	}
}

// TestSetEffortLiveClearFallsBackToRestart: a live setter answering
// provider.ErrUnsupported (the ACP engine for a clear: ACP has no "unset")
// is not a failure — the runner cycles by ref at the new level instead.
func TestSetEffortLiveClearFallsBackToRestart(t *testing.T) {
	r, fp, _ := startEffortRunner(t, "fake-smart", "high", fake.WithEffortSetter())
	before := len(fp.StartCalls())
	if queued, err := r.SetEffort(context.Background(), ""); err != nil || queued {
		t.Fatalf("SetEffort clear: queued = %v, err = %v; want false, nil", queued, err)
	}
	calls := fp.StartCalls()
	if len(calls) != before+1 {
		t.Fatalf("provider starts = %d, want %d — the refused live clear should restart", len(calls), before+1)
	}
	if last := calls[len(calls)-1]; last.Effort != "" || last.Resume == "" {
		t.Fatalf("restart Effort = %q, Resume = %q; want \"\", non-empty", last.Effort, last.Resume)
	}
	if got := fp.EffortSetCalls(); len(got) != 0 {
		t.Fatalf("live SetEffort recorded %v, want none", got)
	}
}

// noEffortProvider is the fake declaring BehaviorEffort unsupported while its
// sessions still satisfy provider.EffortSetter (goose's ACP session shape).
type noEffortProvider struct{ *fake.Fake }

func (p noEffortProvider) Matrix() provider.Matrix {
	m := p.Fake.Matrix()
	m[provider.BehaviorEffort] = provider.Unsupported
	return m
}

// TestSetEffortIgnoredWithoutBehavior: the matrix, not the session type,
// decides whether effort is real — no live call and no restart for a
// harness that declares no effort setting.
func TestSetEffortIgnoredWithoutBehavior(t *testing.T) {
	ctx := context.Background()
	base := datatest.Start(t)
	bootstrap := dataclient.New(base, "test-bootstrap")
	sess := contracts.Session{Name: "test", Provider: "fake", Model: "fake-smart"}
	if err := bootstrap.CreateSession(ctx, &sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	fp := fake.New(fake.WithEffortSetter())
	reg := provider.NewRegistry()
	if err := reg.Register(noEffortProvider{fp}); err != nil {
		t.Fatalf("register: %v", err)
	}
	r := New(sess.ID, dataclient.New(base, sess.ID), reg)
	if err := r.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })

	if queued, err := r.SetEffort(ctx, "high"); err != nil || queued {
		t.Fatalf("SetEffort: queued = %v, err = %v; want false, nil", queued, err)
	}
	if got := fp.EffortSetCalls(); len(got) != 0 {
		t.Fatalf("live SetEffort calls = %v, want none on a harness without the behavior", got)
	}
	if n := len(fp.StartCalls()); n != 1 {
		t.Fatalf("provider starts = %d, want 1 — no restart for an ignored setting", n)
	}
}
