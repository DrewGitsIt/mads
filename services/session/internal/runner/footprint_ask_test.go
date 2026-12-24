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

// startAsked boots a runner for a session that holds no link and has
// Footprint's question recorded at askedAt (zero: no question).
func startAsked(t *testing.T, askedAt time.Time) []provider.MCPServerRef {
	t.Helper()
	putMadsOnPath(t)
	ctx := context.Background()
	base := datatest.Start(t)
	sess := newSession(t, base)
	data := dataclient.New(base, sess.ID)
	if !askedAt.IsZero() {
		if _, err := data.PutFootprintAsk(ctx, contracts.FootprintAskRecord{Repo: "/tmp/repo", BagKey: "feat", Work: "Sign in",
			FootprintAskState: contracts.FootprintAskState{Status: contracts.AskWaiting, SessionID: sess.ID, AskedAt: askedAt}}); err != nil {
			t.Fatal(err)
		}
	}
	reg := provider.NewRegistry()
	fp := fake.New()
	if err := reg.Register(fp); err != nil {
		t.Fatal(err)
	}
	r := New(sess.ID, data, reg)
	r.MCPRegistry = testMCPRegistry(t)
	r.RouterURL = "http://localhost:0"
	if err := r.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown(ctx) })
	t.Cleanup(func() { _ = r.MCPRegistry.Stop(context.Background(), orchestrateCapabilityName(sess.ID)) })
	ch, unsubscribe := r.Subscribe()
	if err := r.Send(ctx, "echo hi"); err != nil {
		t.Fatal(err)
	}
	drainText(t, ch)
	unsubscribe()
	return providerMCPServers(t, data, fp, sess.ID)
}

// While Footprint's question waits, even a session with no link mounts the
// tools server with footprint_reply alone; without one (or once it ran out)
// nothing is mounted.
func TestFootprintQuestionMountsReplyTool(t *testing.T) {
	refs := startAsked(t, time.Now())
	if len(refs) != 1 || refs[0].Name != linkToolsServerName {
		t.Fatalf("MCPServers = %+v, want the tools server", refs)
	}
	if env := refs[0].Env; !slices.Contains(env, "MADS_FOOTPRINT_REPLY=1") || !slices.Contains(env, "MADS_ORCHESTRATE_NOLINKS=1") {
		t.Errorf("Env = %v, want footprint reply on and link tools off", env)
	}
	if refs := startAsked(t, time.Time{}); len(refs) != 0 {
		t.Errorf("no question: MCPServers = %+v, want none", refs)
	}
	if refs := startAsked(t, time.Now().Add(-2*contracts.AskWaitMax)); len(refs) != 0 {
		t.Errorf("an ask past 30 minutes: MCPServers = %+v, want none", refs)
	}
}
