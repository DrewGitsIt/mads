package conformance_test

import (
	"testing"

	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/codexcli"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/goosecli"
	"github.com/drewkidwell/mads/providers/hermescli"
	"github.com/drewkidwell/mads/providers/kirocli"
	"github.com/drewkidwell/mads/providers/provider"
)

// The persona-aware trust fallback (provider.EffectiveTrustFor) changes
// nothing for any provider that doesn't declare PersonaScopeAtAutoReview:
// every level, persona or not, is EffectiveTrust exactly — what the runner
// and the Router computed before. Only agy declares it (its persona gate
// rides asks auto mode skips), and only its auto_review moves, for a
// persona restricting edits, commands or paths.
func TestPersonaTrustFallbackLeavesOtherProvidersAlone(t *testing.T) {
	unchanged := []provider.Provider{
		claudecode.New(claudecode.Config{}),
		codexcli.New(codexcli.Config{}),
		fake.New(),
		goosecli.New(goosecli.Config{}),
		hermescli.New(hermescli.Config{}),
		kirocli.New(kirocli.Config{}),
	}
	levels := []provider.Trust{"", provider.TrustFull, provider.TrustAutoReview, provider.TrustLimited, provider.TrustReadOnly}
	personas := []struct {
		paths []string
		ti    provider.ToolIntents
	}{
		{nil, provider.ToolIntents{}},
		{[]string{"src"}, provider.ToolIntents{}},
		{nil, provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentShell}}},
		{nil, provider.ToolIntents{Allowed: []provider.ToolIntent{provider.ToolIntentRead}}},
	}
	for _, p := range unchanged {
		if _, ok := p.(provider.PersonaScopeAtAutoReview); ok {
			t.Errorf("%s declares PersonaScopeAtAutoReview; this test pins that only agy does", p.Name())
		}
		for _, tr := range levels {
			for _, ps := range personas {
				if got, want := provider.EffectiveTrustFor(tr, p, ps.paths, ps.ti), provider.EffectiveTrust(tr, p.Matrix()); got != want {
					t.Errorf("%s %q persona %v %+v: %q, want %q", p.Name(), tr, ps.paths, ps.ti, got, want)
				}
			}
		}
	}

	agy := agycli.New(agycli.Config{})
	if _, ok := any(agy).(provider.PersonaScopeAtAutoReview); !ok {
		t.Fatal("agy no longer declares PersonaScopeAtAutoReview")
	}
	if got := provider.EffectiveTrustFor(provider.TrustAutoReview, agy, []string{"src"}, provider.ToolIntents{}); got != provider.TrustLimited {
		t.Errorf("agy path-scoped auto_review: %q, want limited", got)
	}
	if got := provider.EffectiveTrustFor(provider.TrustAutoReview, agy, nil, provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentMCP}}); got != provider.TrustLimited {
		t.Errorf("agy mcp-denying auto_review: %q, want limited", got)
	}
	if got := provider.EffectiveTrustFor(provider.TrustAutoReview, agy, nil, provider.ToolIntents{Denied: []provider.ToolIntent{provider.ToolIntentFetch}}); got != provider.TrustAutoReview {
		t.Errorf("agy fetch-denying auto_review: %q, want auto_review", got)
	}
	if got := provider.EffectiveTrustFor(provider.TrustAutoReview, agy, nil, provider.ToolIntents{}); got != provider.TrustAutoReview {
		t.Errorf("agy unrestricted auto_review: %q", got)
	}
}
