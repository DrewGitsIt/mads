package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
)

// fakeData serves a Config and records appended events.
type fakeData struct {
	mu   sync.Mutex
	cfg  contracts.Config
	envs []*contracts.Envelope
}

func (d *fakeData) Config(context.Context) (contracts.Config, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg, nil
}

func (d *fakeData) Append(_ context.Context, env *contracts.Envelope) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.envs = append(d.envs, env)
	return nil
}

// spyProvider records which transport the Fast Model used: the hermetic
// Complete, or the session-shaped OneShot it must never use.
type spyProvider struct {
	provider.Provider
	name      string
	completes int
	oneShots  int
}

func (p *spyProvider) Name() string { return p.name }
func (p *spyProvider) OneShot(context.Context, provider.OneShotRequest) (*provider.OneShotResult, error) {
	p.oneShots++
	return &provider.OneShotResult{Text: `{"tasks":[]}`}, nil
}

type spyCompleter struct{ spyProvider }

func (p *spyCompleter) Complete(context.Context, provider.CompleteRequest) (provider.CompleteResult, error) {
	p.completes++
	return provider.CompleteResult{Text: "drafted", Usage: provider.Usage{InputTokens: 5, OutputTokens: 1}}, nil
}

func registryOf(t *testing.T, ps ...provider.Provider) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	for _, p := range ps {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// The session's Fast Model resolves like the Router's: "use my provider"
// runs the default provider's hermetic Completer (claude-code when none is
// named), never its OneShot, and each call is a fastmodel.call event on
// this session from the "session" service.
func TestSessionFastModelUsesCompleter(t *testing.T) {
	claude := &spyCompleter{spyProvider{Provider: fake.New(), name: "claude-code"}}
	data := &fakeData{}
	fm := newFastModel(data, fastmodel.FlagFallback{}, registryOf(t, claude), "ses_own")

	text, _, err := fm.DoText(context.Background(), fastmodel.Job{Prompt: "x", Kind: "synthesis"})
	if err != nil || text != "drafted" {
		t.Fatalf("DoText = %q, %v", text, err)
	}
	if claude.completes != 1 || claude.oneShots != 0 {
		t.Fatalf("completes=%d oneShots=%d, want the Completer only", claude.completes, claude.oneShots)
	}
	d := data.envsSnapshot()
	if len(d) != 1 || d[0].SessionID != "ses_own" || d[0].Type != contracts.FastModelCall {
		t.Fatalf("events = %+v", d)
	}
	var p contracts.FastModelCallPayload
	_ = json.Unmarshal(d[0].Payload, &p)
	if p.Service != "session" || p.Provider != "claude-code" || p.Kind != "synthesis" || p.Outcome != "ok" || p.InputTokens != 5 {
		t.Fatalf("payload = %+v", p)
	}
}

// A default provider without Completer, or mode off, is unconfigured —
// skippable, so synthesis skips — and still recorded.
func TestSessionFastModelUnconfiguredIsSkippable(t *testing.T) {
	kiro := &spyProvider{Provider: fake.New(), name: "kiro-cli"}
	for _, cfg := range []contracts.Config{
		{DefaultProvider: "kiro-cli"},
		{DefaultProvider: "claude-code", FastModelMode: contracts.FastModelModeOff},
		{DefaultProvider: "unregistered"},
	} {
		data := &fakeData{cfg: cfg}
		fm := newFastModel(data, fastmodel.FlagFallback{}, registryOf(t, kiro, &spyCompleter{spyProvider{Provider: fake.New(), name: "claude-code"}}), "ses_own")
		var out struct{}
		_, err := fm.Do(context.Background(), fastmodel.Job{Prompt: "x", Kind: "synthesis"}, &out)
		if !errors.Is(err, fastmodel.ErrBackendUnconfigured) || !fastmodel.IsSkippable(err) {
			t.Fatalf("%+v: err = %v, want unconfigured", cfg, err)
		}
		if kiro.oneShots != 0 {
			t.Fatalf("%+v: fell back to OneShot", cfg)
		}
		d := data.envsSnapshot()
		var p contracts.FastModelCallPayload
		_ = json.Unmarshal(d[0].Payload, &p)
		if len(d) != 1 || p.Outcome != contracts.FastModelOutcomeUnconfigured {
			t.Fatalf("%+v: events = %+v", cfg, p)
		}
	}
}

// The Router's -fastmodel-* flags, passed on, select the endpoint for an
// install that never set a mode — exactly as on the Router — and Config is
// read per call, so a Settings change applies without a restart.
func TestSessionFastModelFlagFallbackAndLiveConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"model":"flag-m","choices":[{"message":{"content":"from endpoint"}}]}`)
	}))
	defer srv.Close()
	claude := &spyCompleter{spyProvider{Provider: fake.New(), name: "claude-code"}}
	data := &fakeData{}
	fm := newFastModel(data, fastmodel.FlagFallback{BaseURL: srv.URL, Model: "flag-m"}, registryOf(t, claude), "ses_own")

	if text, _, err := fm.DoText(context.Background(), fastmodel.Job{Prompt: "x"}); err != nil || text != "from endpoint" {
		t.Fatalf("DoText = %q, %v", text, err)
	}
	data.mu.Lock()
	data.cfg = contracts.Config{FastModelMode: contracts.FastModelModeProvider}
	data.mu.Unlock()
	if text, _, err := fm.DoText(context.Background(), fastmodel.Job{Prompt: "x"}); err != nil || text != "drafted" {
		t.Fatalf("after switching to provider mode: %q, %v", text, err)
	}
	d := data.envsSnapshot()
	var first, second contracts.FastModelCallPayload
	_ = json.Unmarshal(d[0].Payload, &first)
	_ = json.Unmarshal(d[1].Payload, &second)
	if first.Provider != "endpoint" || second.Provider != "claude-code" {
		t.Fatalf("providers = %q, %q", first.Provider, second.Provider)
	}
}

func (d *fakeData) envsSnapshot() []*contracts.Envelope {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*contracts.Envelope(nil), d.envs...)
}
