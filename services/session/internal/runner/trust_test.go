package runner

import (
	"context"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/agycli"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
)

// TestAutoReviewStartsAtEffectiveTrust: the fake declares no reviewer
// (BehaviorTrustAutoReview unsupported), so an auto_review session's
// provider starts at limited — provider.EffectiveTrust, applied by the
// Runner itself rather than trusted to every adapter's trust switch —
// while the record keeps the level the user asked for.
func TestAutoReviewStartsAtEffectiveTrust(t *testing.T) {
	cases := []struct {
		trust contracts.SessionTrust
		want  provider.Trust
	}{
		{contracts.TrustAutoReview, provider.TrustLimited},
		{contracts.TrustLimited, provider.TrustLimited},
		{contracts.TrustFull, provider.TrustFull},
		{contracts.TrustReadOnly, provider.TrustReadOnly},
	}
	for _, c := range cases {
		t.Run(string(c.trust), func(t *testing.T) {
			ctx := context.Background()
			base := datatest.Start(t)
			bootstrap := dataclient.New(base, "test-bootstrap")
			sess := contracts.Session{Name: "test", Provider: "fake", Trust: c.trust}
			if err := bootstrap.CreateSession(ctx, &sess); err != nil {
				t.Fatalf("create session: %v", err)
			}
			data := dataclient.New(base, sess.ID)
			reg := provider.NewRegistry()
			fp := fake.New()
			if err := reg.Register(fp); err != nil {
				t.Fatalf("register fake: %v", err)
			}
			r := New(sess.ID, data, reg)
			if err := r.Start(ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
			calls := fp.StartCalls()
			if len(calls) != 1 || calls[0].Trust != c.want {
				t.Fatalf("start calls = %+v, want one at trust %q", calls, c.want)
			}
			got, err := data.Session(ctx, sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Trust != c.trust {
				t.Errorf("recorded trust = %q, want the requested %q kept", got.Trust, c.trust)
			}
		})
	}
}

// scopedFake is the fake with a working reviewer that judges a persona's
// restrictions at auto_review by agy's own rule.
type scopedFake struct{ *fake.Fake }

func (scopedFake) Name() string { return "scoped" }
func (f scopedFake) Matrix() provider.Matrix {
	m := f.Fake.Matrix()
	m[provider.BehaviorTrustAutoReview] = provider.Native
	return m
}
func (scopedFake) PersonaRestrictionsHoldAtAutoReview(paths []string, ti provider.ToolIntents) bool {
	return agycli.New(agycli.Config{}).PersonaRestrictionsHoldAtAutoReview(paths, ti)
}

// TestRestrictedPersonaAtAutoReviewStartsLimited: on such a provider an
// auto_review session whose persona restricts what auto mode approves
// unasked (a path scope, a shell deny, an mcp deny) starts at limited, with
// the scope passed along; a persona whose restriction no level enforces
// against agy's unasked web search (fetch), one restricting nothing, and no
// persona run auto_review as asked — provider.EffectiveTrustFor, the same
// call the Router reports through.
func TestRestrictedPersonaAtAutoReviewStartsLimited(t *testing.T) {
	cases := []struct {
		name    string
		persona *contracts.Agent
		want    provider.Trust
	}{
		{"path-scoped persona", &contracts.Agent{Name: "scoped-writer", Prompt: "p", Permissions: contracts.AgentPermissions{AllowedPaths: []string{"src"}}}, provider.TrustLimited},
		{"shell-denying persona", &contracts.Agent{Name: "no-shell", Prompt: "p", Denylist: []contracts.ToolIntent{contracts.IntentShell}}, provider.TrustLimited},
		{"mcp-denying persona", &contracts.Agent{Name: "no-mcp", Prompt: "p", Denylist: []contracts.ToolIntent{contracts.IntentMCP}}, provider.TrustLimited},
		{"fetch-denying persona", &contracts.Agent{Name: "no-fetch", Prompt: "p", Denylist: []contracts.ToolIntent{contracts.IntentFetch}}, provider.TrustAutoReview},
		{"unrestricted persona", &contracts.Agent{Name: "plain", Prompt: "p"}, provider.TrustAutoReview},
		{"no persona", nil, provider.TrustAutoReview},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			base := datatest.Start(t)
			bootstrap := dataclient.New(base, "test-bootstrap")
			sess := contracts.Session{Name: "test", Provider: "scoped", Trust: contracts.TrustAutoReview}
			if c.persona != nil {
				if err := bootstrap.CreateAgent(ctx, c.persona); err != nil {
					t.Fatal(err)
				}
				sess.Agent = c.persona.ID
			}
			if err := bootstrap.CreateSession(ctx, &sess); err != nil {
				t.Fatalf("create session: %v", err)
			}
			data := dataclient.New(base, sess.ID)
			reg := provider.NewRegistry()
			fp := scopedFake{fake.New()}
			if err := reg.Register(fp); err != nil {
				t.Fatal(err)
			}
			r := New(sess.ID, data, reg)
			if err := r.Start(ctx); err != nil {
				t.Fatalf("start: %v", err)
			}
			t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
			calls := fp.StartCalls()
			if len(calls) != 1 || calls[0].Trust != c.want {
				t.Fatalf("start calls = %+v, want one at trust %q", calls, c.want)
			}
			if c.persona != nil && len(c.persona.Permissions.AllowedPaths) > 0 && len(calls[0].PersonaAllowedPaths) == 0 {
				t.Fatal("the path scope never reached the provider")
			}
		})
	}
}
