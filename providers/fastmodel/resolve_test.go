package fastmodel

import (
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
)

func TestResolve(t *testing.T) {
	reg := provider.NewRegistry()
	if err := reg.Register(fake.New()); err != nil {
		t.Fatal(err)
	}
	flags := FlagFallback{BaseURL: "https://flag.example", APIKeyEnv: "FLAG_KEY", Model: "flag-model"}

	// Unset mode + flag endpoint: the pre-mode-selector install keeps its
	// flag endpoint.
	if got := Resolve(contracts.Config{}, flags, reg); got.BaseURL != flags.BaseURL || got.APIKeyEnv != "FLAG_KEY" || got.Model != "flag-model" {
		t.Errorf("unset mode with flags = %+v", got)
	}
	// Unset mode, no endpoint anywhere: provider mode on the default
	// provider (claude-code, unregistered here: dormant).
	if got := Resolve(contracts.Config{}, FlagFallback{}, reg); got.Provider != nil || got.BaseURL != "" {
		t.Errorf("unset mode, no flags = %+v", got)
	}
	// Provider mode resolves the named default provider.
	if got := Resolve(contracts.Config{FastModelMode: contracts.FastModelModeProvider, DefaultProvider: "fake", FastModel: "m"}, flags, reg); got.Provider == nil || got.Provider.Name() != "fake" || got.BaseURL != "" || got.Model != "m" {
		t.Errorf("provider mode = %+v", got)
	}
	// Config endpoint wins over the flags.
	if got := Resolve(contracts.Config{FastModelMode: contracts.FastModelModeEndpoint, FastModelBaseURL: "https://cfg.example"}, flags, reg); got.BaseURL != "https://cfg.example" {
		t.Errorf("endpoint mode = %+v", got)
	}
	// Off resolves nothing, flags or not.
	if got := Resolve(contracts.Config{FastModelMode: contracts.FastModelModeOff, DefaultProvider: "fake"}, flags, reg); got != (DynamicConfig{}) {
		t.Errorf("off = %+v", got)
	}
	// A nil registry is dormant, not a panic.
	if got := Resolve(contracts.Config{DefaultProvider: "fake"}, FlagFallback{}, nil); got.Provider != nil {
		t.Errorf("nil registry = %+v", got)
	}
}

func TestEffectiveModeAndProviderName(t *testing.T) {
	if m := EffectiveMode(contracts.Config{}, "https://flag"); m != contracts.FastModelModeEndpoint {
		t.Errorf("flag-only endpoint = %q", m)
	}
	if m := EffectiveMode(contracts.Config{}, ""); m != contracts.FastModelModeProvider {
		t.Errorf("nothing = %q", m)
	}
	if n := ProviderName(contracts.Config{}); n != "claude-code" {
		t.Errorf("default provider = %q", n)
	}
}
