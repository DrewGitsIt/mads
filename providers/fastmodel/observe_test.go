package fastmodel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
)

// observed runs fn against r with an observer installed and returns the one
// record it must produce.
func observed(t *testing.T, r *Runner, fn func()) CallRecord {
	t.Helper()
	var recs []CallRecord
	r.SetObserver(func(_ context.Context, rec CallRecord) { recs = append(recs, rec) })
	fn()
	if len(recs) != 1 {
		t.Fatalf("observer got %d records, want exactly 1: %+v", len(recs), recs)
	}
	return recs[0]
}

// scriptedCompleter is a provider whose Complete answers from a script.
type scriptedCompleter struct {
	noCompleterProvider
	name    string
	replies []scriptedReply
	calls   int
}

func (p *scriptedCompleter) Name() string { return p.name }

func (p *scriptedCompleter) Complete(context.Context, provider.CompleteRequest) (provider.CompleteResult, error) {
	r := p.replies[p.calls]
	p.calls++
	return provider.CompleteResult{Text: r.text, Usage: provider.Usage{InputTokens: 7, OutputTokens: 2, Model: "m-reported"}}, r.err
}

func dynamicOver(p provider.Provider) *Runner {
	return NewDynamic(func(context.Context) (DynamicConfig, error) {
		return DynamicConfig{Provider: p, Model: "m-asked"}, nil
	})
}

func TestObserveOutcomes(t *testing.T) {
	unasked := &provider.CompleteToolUseError{Tool: "read_file", Refused: false}
	refused := &provider.CompleteToolUseError{Tool: "run_command", Refused: true}
	cases := []struct {
		name         string
		replies      []scriptedReply
		text         bool // DoText rather than Do
		wantOutcome  Outcome
		wantAttempts int
		wantToolUses []ToolUseStop
	}{
		{name: "ok", replies: []scriptedReply{{text: `{"title":"t"}`}}, wantOutcome: OutcomeOK, wantAttempts: 1},
		{
			name:        "ok after a tool-use retry",
			replies:     []scriptedReply{{err: unasked}, {text: `{"title":"t"}`}},
			wantOutcome: OutcomeOK, wantAttempts: 2,
			wantToolUses: []ToolUseStop{{Tool: "read_file"}},
		},
		{
			name:        "unusable output",
			replies:     []scriptedReply{{text: "no"}, {text: "nope"}, {text: "still no"}},
			wantOutcome: OutcomeUnusableOutput, wantAttempts: 3,
		},
		{
			name:        "unusable, last attempt fine JSON-wise but a tool stop before",
			replies:     []scriptedReply{{err: refused}, {text: "prose"}, {text: "prose"}},
			wantOutcome: OutcomeUnusableOutput, wantAttempts: 3,
			wantToolUses: []ToolUseStop{{Tool: "run_command", Refused: true}},
		},
		{
			name:        "tool use",
			replies:     []scriptedReply{{text: "prose"}, {err: unasked}, {err: refused}},
			wantOutcome: OutcomeToolUse, wantAttempts: 3,
			wantToolUses: []ToolUseStop{{Tool: "read_file"}, {Tool: "run_command", Refused: true}},
		},
		{
			name:        "tool use, plain text",
			text:        true,
			replies:     []scriptedReply{{err: refused}, {err: refused}, {err: refused}},
			wantOutcome: OutcomeToolUse, wantAttempts: 3,
			wantToolUses: []ToolUseStop{{Tool: "run_command", Refused: true}, {Tool: "run_command", Refused: true}, {Tool: "run_command", Refused: true}},
		},
		{
			name:        "transport error",
			replies:     []scriptedReply{{err: errors.New("exit status 1")}},
			wantOutcome: OutcomeTransportError, wantAttempts: 1,
		},
		{
			name:        "rate limit is a transport error",
			text:        true,
			replies:     []scriptedReply{{err: &provider.RateLimitError{}}},
			wantOutcome: OutcomeTransportError, wantAttempts: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &scriptedCompleter{name: "agy", replies: tc.replies}
			r := dynamicOver(p)
			ctx := WithScope(context.Background(), Scope{SessionID: "ses_1", JobID: "job_1"})
			rec := observed(t, r, func() {
				if tc.text {
					_, _, _ = r.DoText(ctx, Job{Prompt: "x", Kind: "digest"})
				} else {
					var out titleOut
					_, _ = r.Do(ctx, Job{Prompt: "x", Kind: "title"}, &out)
				}
			})
			if rec.Outcome != tc.wantOutcome || rec.Attempts != tc.wantAttempts {
				t.Fatalf("outcome %q after %d attempts, want %q after %d", rec.Outcome, rec.Attempts, tc.wantOutcome, tc.wantAttempts)
			}
			if fmt.Sprint(rec.ToolUses) != fmt.Sprint(tc.wantToolUses) {
				t.Errorf("tool uses = %+v, want %+v", rec.ToolUses, tc.wantToolUses)
			}
			wantKind := "title"
			if tc.text {
				wantKind = "digest"
			}
			if rec.Kind != wantKind || rec.Provider != "agy" || rec.SessionID != "ses_1" || rec.JobID != "job_1" {
				t.Errorf("record = %+v", rec)
			}
			if rec.InputTokens != 7*tc.wantAttempts || rec.OutputTokens != 2*tc.wantAttempts {
				t.Errorf("tokens = %d/%d, want every attempt's", rec.InputTokens, rec.OutputTokens)
			}
			if rec.Model != "m-reported" {
				t.Errorf("model = %q, want the backend-reported one", rec.Model)
			}
			if (rec.Error == "") != (tc.wantOutcome == OutcomeOK) {
				t.Errorf("error = %q for outcome %q", rec.Error, rec.Outcome)
			}
			if rec.Latency < 0 {
				t.Errorf("latency = %v", rec.Latency)
			}
		})
	}
}

// A provider without Completer is unconfigured, and the record still names
// the provider that couldn't serve it; an unlabeled job says so.
func TestObserveUnconfiguredNamesProvider(t *testing.T) {
	r := dynamicOver(noCompleterProvider{})
	rec := observed(t, r, func() { _, _, _ = r.DoText(context.Background(), Job{Prompt: "x"}) })
	if rec.Outcome != OutcomeUnconfigured || rec.Provider != "no-completer" || rec.Kind != UnlabeledKind || rec.Attempts != 1 {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Model != "m-asked" {
		t.Errorf("model = %q, want the requested one when nothing reported", rec.Model)
	}
}

// Off mode: nothing resolved, no provider named.
func TestObserveOffIsUnconfiguredWithNoProvider(t *testing.T) {
	r := NewDynamic(func(context.Context) (DynamicConfig, error) { return DynamicConfig{}, nil })
	var out titleOut
	rec := observed(t, r, func() { _, _ = r.Do(context.Background(), Job{Prompt: "x"}, &out) })
	if rec.Outcome != OutcomeUnconfigured || rec.Provider != "" {
		t.Fatalf("record = %+v", rec)
	}
}

// The endpoint reports as "endpoint", with the model it answered with.
func TestObserveEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"model":"gpt-x","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	r := NewDynamic(func(context.Context) (DynamicConfig, error) {
		return DynamicConfig{BaseURL: srv.URL, Provider: fake.New()}, nil
	})
	rec := observed(t, r, func() { _, _, _ = r.DoText(context.Background(), Job{Prompt: "x", Kind: "land_draft"}) })
	if rec.Outcome != OutcomeOK || rec.Provider != EndpointProvider || rec.Model != "gpt-x" || rec.InputTokens != 3 {
		t.Fatalf("record = %+v", rec)
	}
}

// A resolve failure is a transport error, not unconfigured.
func TestObserveResolveErrorIsTransport(t *testing.T) {
	r := NewDynamic(func(context.Context) (DynamicConfig, error) { return DynamicConfig{}, errors.New("data down") })
	rec := observed(t, r, func() { _, _, _ = r.DoText(context.Background(), Job{Prompt: "x"}) })
	if rec.Outcome != OutcomeTransportError || rec.Error == "" {
		t.Fatalf("record = %+v", rec)
	}
}

// New's OneShot transport names its provider too.
func TestObserveProviderBackendNamesProvider(t *testing.T) {
	r := New(fake.New(), Config{})
	rec := observed(t, r, func() { _, _, _ = r.DoText(context.Background(), Job{Prompt: "echo hi"}) })
	if rec.Provider != "fake" || rec.Outcome != OutcomeOK {
		t.Fatalf("record = %+v", rec)
	}
}

// WithScope layers: an inner scope's empty fields keep the outer's.
func TestWithScopeLayers(t *testing.T) {
	ctx := WithScope(context.Background(), Scope{SessionID: "ses_a", JobID: "job_a"})
	ctx = WithScope(ctx, Scope{SessionID: "ses_b"})
	if got := ScopeFrom(ctx); got != (Scope{SessionID: "ses_b", JobID: "job_a"}) {
		t.Fatalf("scope = %+v", got)
	}
}
