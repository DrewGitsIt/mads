package fastmodelevent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
)

type recorder struct {
	envs   []*contracts.Envelope
	ctxErr error
}

func (r *recorder) Append(ctx context.Context, env *contracts.Envelope) error {
	r.ctxErr = ctx.Err()
	r.envs = append(r.envs, env)
	return nil
}

func payloadOf(t *testing.T, env *contracts.Envelope) contracts.FastModelCallPayload {
	t.Helper()
	var p contracts.FastModelCallPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnvelopeCarriesEveryField(t *testing.T) {
	rec := fastmodel.CallRecord{
		Kind: "title", Provider: "agy", Model: "gemini-x", SessionID: "ses_1", JobID: "job_1",
		Outcome: fastmodel.OutcomeToolUse, Attempts: 3,
		ToolUses: []fastmodel.ToolUseStop{{Tool: "read_file"}, {Tool: "run_command", Refused: true}},
		Latency:  1500 * time.Millisecond, InputTokens: 30, OutputTokens: 4,
		Error: "fastmodel: no usable structured output after 3 attempts",
	}
	env := Envelope(rec, "router", "")
	if env.Type != contracts.FastModelCall || env.SessionID != "ses_1" || !env.Type.Valid() {
		t.Fatalf("envelope = %+v", env)
	}
	got := payloadOf(t, env)
	want := contracts.FastModelCallPayload{
		Service: "router", Provider: "agy", Model: "gemini-x", Kind: "title", JobID: "job_1",
		Outcome: contracts.FastModelOutcomeToolUse, Attempts: 3,
		ToolUses:  []contracts.FastModelToolUse{{Tool: "read_file"}, {Tool: "run_command", Refused: true}},
		LatencyMS: 1500, InputTokens: 30, OutputTokens: 4,
		Error: "fastmodel: no usable structured output after 3 attempts",
	}
	gj, _ := json.Marshal(got)
	wj, _ := json.Marshal(want)
	if string(gj) != string(wj) {
		t.Fatalf("payload\n got %s\nwant %s", gj, wj)
	}
}

// The fastmodel package's outcome strings are the contract's.
func TestOutcomesMatchContract(t *testing.T) {
	pairs := map[fastmodel.Outcome]string{
		fastmodel.OutcomeOK:             contracts.FastModelOutcomeOK,
		fastmodel.OutcomeUnusableOutput: contracts.FastModelOutcomeUnusableOutput,
		fastmodel.OutcomeToolUse:        contracts.FastModelOutcomeToolUse,
		fastmodel.OutcomeTransportError: contracts.FastModelOutcomeTransportError,
		fastmodel.OutcomeUnconfigured:   contracts.FastModelOutcomeUnconfigured,
	}
	for o, c := range pairs {
		if string(o) != c {
			t.Errorf("%q != %q", o, c)
		}
	}
}

func TestEnvelopeDefaultSessionAndTruncation(t *testing.T) {
	env := Envelope(fastmodel.CallRecord{Kind: "synthesis", Outcome: fastmodel.OutcomeTransportError, Error: strings.Repeat("é", 500)}, "session", "ses_own")
	if env.SessionID != "ses_own" {
		t.Errorf("session = %q, want the default", env.SessionID)
	}
	p := payloadOf(t, env)
	if len(p.Error) > 610 || !strings.HasSuffix(p.Error, " …") || !json.Valid(env.Payload) {
		t.Errorf("error not truncated cleanly: %d bytes", len(p.Error))
	}
	if p.ToolUses != nil {
		t.Errorf("tool uses = %+v, want omitted", p.ToolUses)
	}
}

// The observer appends one event per call, and a call whose context is
// already cancelled (a timed-out job) still leaves its record.
func TestObserverAppendsPastCancellation(t *testing.T) {
	data := &recorder{}
	p := &failing{err: errors.New("boom")}
	r := fastmodel.NewDynamic(func(context.Context) (fastmodel.DynamicConfig, error) {
		return fastmodel.DynamicConfig{Provider: p}, nil
	})
	r.SetObserver(Observer(data, "session", "ses_own"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _ = r.DoText(ctx, fastmodel.Job{Prompt: "x", Kind: "synthesis"})
	if len(data.envs) != 1 {
		t.Fatalf("appended %d events, want 1", len(data.envs))
	}
	if data.ctxErr != nil {
		t.Errorf("append ctx = %v, want live", data.ctxErr)
	}
	got := payloadOf(t, data.envs[0])
	if got.Service != "session" || got.Provider != "failing" || got.Kind != "synthesis" || got.Outcome != contracts.FastModelOutcomeTransportError {
		t.Errorf("payload = %+v", got)
	}
	if data.envs[0].SessionID != "ses_own" {
		t.Errorf("session = %q", data.envs[0].SessionID)
	}
}

type failing struct {
	provider.Provider
	err error
}

func (f *failing) Name() string { return "failing" }
func (f *failing) Complete(context.Context, provider.CompleteRequest) (provider.CompleteResult, error) {
	return provider.CompleteResult{}, f.err
}
