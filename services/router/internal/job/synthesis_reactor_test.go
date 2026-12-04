package job_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// synthesizeTurns ends a turn per delta on sessionID and reconciles the
// session's synthesis once, as the Engine does after the debounce.
func synthesizeTurns(t *testing.T, data *dataclient.Client, runner *job.Runner, sessionID string, deltas ...string) reaction.Outcome {
	t.Helper()
	endTurns(t, data, sessionID, deltas...)
	return reconcileSynthesis(t, data, runner, sessionID)
}

func reconcileSynthesis(t *testing.T, data *dataclient.Client, runner *job.Runner, sessionID string) reaction.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return reaction.ReconcileOnce(ctx, data, job.NewSynthesisReactor(runner), sessionID)
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func proposalCount(t *testing.T, data *dataclient.Client, sessionID string) int {
	t.Helper()
	ps, err := data.Proposals(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Proposals: %v", err)
	}
	return len(ps)
}

const substantiveDelta = "user: add a rate limiter\ntool: edit login.go\n"

// Only a substantive turn triggers a synthesis; an ordinary one is
// consumed by the next reconcile without a Fast Model call of its own.
func TestSynthesisKeysOnlySubstantiveTurns(t *testing.T) {
	r := job.NewSynthesisReactor(nil)
	for _, tc := range []struct {
		delta string
		want  int
	}{
		{substantiveDelta, 1},
		{"user: hi\nassistant: hello\n", 0},
		{"user: that looks good\n", 1},
	} {
		env := contracts.Envelope{Type: contracts.TurnEnded, SessionID: "ses_1", Payload: mustJSON(t, map[string]string{"delta": tc.delta})}
		keys, err := r.Keys(context.Background(), env)
		if err != nil || len(keys) != tc.want {
			t.Errorf("Keys(%q) = %v, %v; want %d key(s)", tc.delta, keys, err, tc.want)
		}
	}
}

// A synthesis happens once: a second reconcile, as after a Router restart,
// proposes nothing more; ordinary turns are consumed without a call.
func TestSynthesisOnceThenNothingOnRestart(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	sess := mustCreateSession(t, data, contracts.Session{Name: "synthesis session"})
	backend := &scriptedBackend{reply: `{"create_tasks":[{"title":"Add rate limiting"}]}`}
	runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))

	seqs := endTurns(t, data, sess.ID, "user: hi\n", substantiveDelta)
	reconcileSynthesis(t, data, runner, sess.ID)
	if backend.calls != 1 || proposalCount(t, data, sess.ID) != 1 {
		t.Fatalf("calls %d, proposals %d; want 1 and 1", backend.calls, proposalCount(t, data, sess.ID))
	}
	if got := reactorMarker(t, data, contracts.ReactorSynthesis, sess.ID); got != seqs[1] {
		t.Fatalf("marker = %d, want %d", got, seqs[1])
	}

	reconcileSynthesis(t, data, runner, sess.ID) // a restart's sweep
	last := endTurns(t, data, sess.ID, "user: hi\nassistant: hello\n")[0]
	reconcileSynthesis(t, data, runner, sess.ID)
	if backend.calls != 1 || proposalCount(t, data, sess.ID) != 1 {
		t.Fatalf("after a restart and an ordinary turn: calls %d, proposals %d; want still 1 and 1", backend.calls, proposalCount(t, data, sess.ID))
	}
	if got := reactorMarker(t, data, contracts.ReactorSynthesis, sess.ID); got != last {
		t.Fatalf("marker = %d, want %d (the ordinary turn consumed)", got, last)
	}
}

// No backend configured is permanent: the turns are consumed with nothing
// proposed, and a backend configured later doesn't synthesize them.
func TestSynthesisUnconfiguredConsumes(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	sess := mustCreateSession(t, data, contracts.Session{Name: "unconfigured"})
	seq := endTurns(t, data, sess.ID, substantiveDelta)[0]
	if out, ok := reconcileSynthesis(t, data, job.New(data, unconfiguredFastModel(), registryclient.New("")), sess.ID).(reaction.Consumed); !ok {
		t.Fatalf("outcome = %#v, want Consumed", out)
	}
	if got := reactorMarker(t, data, contracts.ReactorSynthesis, sess.ID); got != seq {
		t.Fatalf("marker = %d, want %d", got, seq)
	}
	backend := &scriptedBackend{reply: `{"create_tasks":[{"title":"x"}]}`}
	reconcileSynthesis(t, data, job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New("")), sess.ID)
	if backend.calls != 0 || proposalCount(t, data, sess.ID) != 0 {
		t.Fatalf("a later backend synthesized consumed turns: calls %d, proposals %d", backend.calls, proposalCount(t, data, sess.ID))
	}
}

// A 429 keeps the turns owed and retries after its RetryAfter; the retry,
// with the backend back, synthesizes them once.
func TestSynthesisRateLimitRetries(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	sess := mustCreateSession(t, data, contracts.Session{Name: "rate limited"})
	backend := &scriptedBackend{err: &provider.RateLimitError{RetryAfter: 7 * time.Second, Message: "slow down"}}
	runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))
	before := reactorMarker(t, data, contracts.ReactorSynthesis, sess.ID)

	retry, ok := synthesizeTurns(t, data, runner, sess.ID, substantiveDelta).(reaction.Retry)
	if !ok || retry.After != 7*time.Second {
		t.Fatalf("outcome = %#v, want Retry after 7s", retry)
	}
	if got := reactorMarker(t, data, contracts.ReactorSynthesis, sess.ID); got != before {
		t.Fatalf("marker moved to %d on a 429", got)
	}

	backend.mu.Lock()
	backend.err, backend.reply = nil, `{"create_tasks":[{"title":"Add rate limiting"}]}`
	backend.mu.Unlock()
	reconcileSynthesis(t, data, runner, sess.ID)
	reconcileSynthesis(t, data, runner, sess.ID)
	if n := proposalCount(t, data, sess.ID); n != 1 {
		t.Fatalf("proposals after recovery = %d, want 1", n)
	}
}
