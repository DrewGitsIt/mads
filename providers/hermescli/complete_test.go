package hermescli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

func completeProvider(t *testing.T) *Provider {
	t.Helper()
	p := testProvider(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p.cfg.CLIBin = exe // the stand-in serves `hermes sessions delete` too
	p.cfg.StateDir = t.TempDir()
	return p
}

func complete(t *testing.T, p *Provider, req provider.CompleteRequest) (provider.CompleteResult, error) {
	t.Helper()
	res, err := p.Complete(context.Background(), req)
	acprpc.WaitCompleteCleanups()
	return res, err
}

func sessionCount(t *testing.T, p *Provider) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(p.cfg.Home, "state.db")+"?mode=ro")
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

func TestCompleteWiresHermesKnobs(t *testing.T) {
	p := completeProvider(t)
	res, err := complete(t, p, provider.CompleteRequest{System: "SYS", Prompt: "whoami", Model: "copilot:gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	// "model … mode … first <the whole first send>"
	if !strings.HasPrefix(res.Text, "model copilot:gpt-4o mode default first ") {
		t.Fatalf("text %q: want the model selected and mode default", res.Text)
	}
	if !strings.Contains(res.Text, "<mads-system-prompt") || !strings.Contains(res.Text, "one-shot classifier") || !strings.Contains(res.Text, "SYS") {
		t.Fatalf("text %q: want the wrapped system prompt plus guard on the first send", res.Text)
	}
	if n := sessionCount(t, p); n != 0 {
		t.Fatalf("%d sessions left in state.db: want the completion's deleted", n)
	}
	if _, err := os.Stat(acprpc.LedgerPathIn(p.cfg.StateDir)); err == nil {
		t.Fatal("ledger left behind")
	}
}

func TestCompleteStopsOnUnaskedCommand(t *testing.T) {
	// hermes runs the commands its reviewer doesn't flag unasked.
	p := completeProvider(t)
	_, err := complete(t, p, provider.CompleteRequest{Prompt: "tool"})
	tu, ok := err.(*provider.CompleteToolUseError)
	if !ok || tu.Refused || tu.Tool != "terminal: ls" {
		t.Fatalf("err %v: want an unasked terminal call", err)
	}
}

func TestCompleteFootprint(t *testing.T) {
	p := New(Config{})
	fp := p.CompleteFootprint()
	if fp.LeavesSession || fp.Cleanup != "hermes sessions delete" || !slices.Equal(fp.UnaskedTools, []string{"read", "search", "execute"}) || fp.Note == "" {
		t.Fatalf("%+v", fp)
	}
	cc := New(Config{CLIBin: "/opt/hermes"}).completeConfig()
	if cc.Mode != "default" || !cc.Cleanup.UnpromptedLeavesNothing {
		t.Fatalf("%+v", cc)
	}
	if argv := cc.Cleanup.Command("a395a570-ef5d-44ac-9dfa-1e2bb4c42553"); !slices.Equal(argv, []string{"/opt/hermes", "sessions", "delete", "--yes", "a395a570-ef5d-44ac-9dfa-1e2bb4c42553"}) {
		t.Fatalf("cleanup argv %v", argv)
	}
	var _ provider.Completer = p
	var _ provider.CompleteFootprinter = p
}
