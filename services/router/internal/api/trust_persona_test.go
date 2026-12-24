package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// reviewerProvider is the fake with a working reviewer (auto_review
// Native), registered under its own name; scoped additionally judges a
// persona's restrictions at auto_review by agy's own rule.
type reviewerProvider struct {
	*fake.Fake
	name string
}

func (p reviewerProvider) Name() string { return p.name }
func (p reviewerProvider) Matrix() provider.Matrix {
	m := p.Fake.Matrix()
	m[provider.BehaviorTrustAutoReview] = provider.Native
	return m
}

type scopedProvider struct{ reviewerProvider }

func (scopedProvider) PersonaRestrictionsHoldAtAutoReview(paths []string, ti provider.ToolIntents) bool {
	return agycli.New(agycli.Config{}).PersonaRestrictionsHoldAtAutoReview(paths, ti)
}

// TestEffectiveTrustReportsAScopedPersonasFallback: on a provider whose
// persona restrictions ride asks its reviewer skips, an auto_review session
// with a persona whose restrictions it skips is reported as running
// limited — on the single read and in the list — while one without a
// persona, one whose persona restricts nothing (or only what still asks),
// and the same persona on a provider whose restrictions hold at
// auto_review all run as asked.
func TestEffectiveTrustReportsAScopedPersonasFallback(t *testing.T) {
	ctx := context.Background()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	reg := provider.NewRegistry()
	for _, p := range []provider.Provider{
		scopedProvider{reviewerProvider{fake.New(), "scoped"}},
		reviewerProvider{fake.New(), "holds"},
	} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(t, data, sup)
	opts.Providers = reg
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)

	agent := func(a contracts.Agent) string {
		t.Helper()
		if err := data.CreateAgent(ctx, &a); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	scopedPersona := agent(contracts.Agent{Name: "scoped-writer", Prompt: "p", Permissions: contracts.AgentPermissions{AllowedPaths: []string{"src"}}})
	noShell := agent(contracts.Agent{Name: "no-shell", Prompt: "p", Denylist: []contracts.ToolIntent{contracts.IntentShell}})
	plain := agent(contracts.Agent{Name: "plain", Prompt: "p"})
	editsAllowed := agent(contracts.Agent{Name: "edits-allowed", Prompt: "p", Allowlist: []contracts.ToolIntent{contracts.IntentRead, contracts.IntentWrite, contracts.IntentEdit, contracts.IntentShell, contracts.IntentMCP}})
	editsNoMCP := agent(contracts.Agent{Name: "edits-no-mcp", Prompt: "p", Allowlist: []contracts.ToolIntent{contracts.IntentRead, contracts.IntentWrite, contracts.IntentEdit, contracts.IntentShell}})
	readOnlyList := agent(contracts.Agent{Name: "read-only-list", Prompt: "p", Allowlist: []contracts.ToolIntent{contracts.IntentRead, contracts.IntentSearch}})

	cases := []struct {
		name, provider, agent string
		trust                 contracts.SessionTrust
		want                  string
	}{
		{"path-scoped persona", "scoped", scopedPersona, contracts.TrustAutoReview, "limited"},
		{"shell-denying persona", "scoped", noShell, contracts.TrustAutoReview, "limited"},
		{"unrestricted persona", "scoped", plain, contracts.TrustAutoReview, ""},
		{"allowlist allowing edits, commands and mcp", "scoped", editsAllowed, contracts.TrustAutoReview, ""},
		{"allowlist allowing edits and commands but not mcp", "scoped", editsNoMCP, contracts.TrustAutoReview, "limited"},
		{"allowlist without edits or commands", "scoped", readOnlyList, contracts.TrustAutoReview, "limited"},
		{"no persona", "scoped", "", contracts.TrustAutoReview, ""},
		{"scoped persona at limited", "scoped", scopedPersona, contracts.TrustLimited, ""},
		{"scoped persona at full", "scoped", scopedPersona, contracts.TrustFull, ""},
		{"restrictions hold at auto_review", "holds", scopedPersona, contracts.TrustAutoReview, ""},
		{"unreadable persona counts as none", "scoped", "no-such-agent", contracts.TrustAutoReview, ""},
	}
	ids := map[string]string{}
	for _, c := range cases {
		sess := contracts.Session{Name: c.name, Provider: c.provider, Trust: c.trust, Agent: c.agent}
		if err := data.CreateSession(ctx, &sess); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		ids[c.name] = sess.ID
		r, err := http.Get(srv.URL + "/sessions/" + sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeJSON[trustView](t, r); got.EffectiveTrust != c.want {
			t.Errorf("%s: GET effective_trust = %q, want %q", c.name, got.EffectiveTrust, c.want)
		}
	}

	r, err := http.Get(srv.URL + "/sessions")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, v := range decodeJSON[[]trustView](t, r) {
		listed[v.ID] = v.EffectiveTrust
	}
	for _, c := range cases {
		if got := listed[ids[c.name]]; got != c.want {
			t.Errorf("%s: listed effective_trust = %q, want %q", c.name, got, c.want)
		}
	}
}
