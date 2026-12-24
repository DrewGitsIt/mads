package goosecli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

func completeProvider(t *testing.T) (*Provider, string) {
	t.Helper()
	root := t.TempDir()
	p := testProvider(t, "GOOSE_PATH_ROOT="+root)
	p.cfg.StateDir = t.TempDir()
	return p, root
}

func complete(t *testing.T, p *Provider, req provider.CompleteRequest) (provider.CompleteResult, error) {
	t.Helper()
	res, err := p.Complete(context.Background(), req)
	acprpc.WaitCompleteCleanups()
	return res, err
}

func sessionRows(t *testing.T, root string) int {
	t.Helper()
	db, err := openFakeStore(filepath.Join(root, "data", "sessions", "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCompleteWiresGooseKnobs(t *testing.T) {
	p, root := completeProvider(t)
	res, err := complete(t, p, provider.CompleteRequest{System: "SYS", Prompt: "sysprompt"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "sysprompt: SYS\n\n" + acprpc.CompleteGuard; res.Text != want {
		t.Fatalf("text %q, want the system prompt plus guard via the extension method", res.Text)
	}
	env, err := os.ReadFile(filepath.Join(root, "bare-acp-env"))
	if err != nil {
		t.Fatalf("completion didn't spawn bare `goose acp`: %v", err)
	}
	if string(env) != "GOOSE_DISABLE_SESSION_NAMING=true GOOSE_MAX_TURNS=2" {
		t.Fatalf("completion env %q", env)
	}
	if n := sessionRows(t, root); n != 0 {
		t.Fatalf("%d sessions left: want the completion's deleted", n)
	}
}

func TestCompleteLetsTheModelSeeOneRefusal(t *testing.T) {
	// approve asks before the shell call; the gate refuses; the default
	// policy lets the turn finish after one refusal.
	p, _ := completeProvider(t)
	res, err := complete(t, p, provider.CompleteRequest{Prompt: "attempt-shell"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Text, "denied via ") {
		t.Fatalf("text %q: want the refused call's reply", res.Text)
	}
}

func TestCompleteFootprint(t *testing.T) {
	p := New(Config{})
	if fp := p.CompleteFootprint(); fp.LeavesSession || fp.Cleanup != "session/delete" || len(fp.UnaskedTools) != 0 {
		t.Fatalf("%+v", fp)
	}
	cc := p.completeConfig()
	if cc.Mode != "approve" || !slices.Equal(cc.SpawnArgs, []string{"acp"}) || cc.Cleanup.Command != nil {
		t.Fatalf("%+v", cc)
	}
	var _ provider.Completer = p
	var _ provider.CompleteFootprinter = p
}
