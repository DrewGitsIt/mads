package kirocli

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

func TestCompleteOverACP(t *testing.T) {
	p := testProvider(t)
	p.cfg.StateDir = t.TempDir()
	res, err := p.Complete(context.Background(), provider.CompleteRequest{System: "SYS", Prompt: "title this"})
	acprpc.WaitCompleteCleanups()
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "ok" {
		t.Fatalf("text %q", res.Text)
	}
	// No delete: the ledger entry settles rather than retrying forever.
	if _, err := os.Stat(acprpc.LedgerPathIn(p.cfg.StateDir)); err == nil {
		t.Fatal("ledger left behind")
	}
}

func TestCompleteFootprint(t *testing.T) {
	p := New(Config{})
	fp := p.CompleteFootprint()
	if !fp.LeavesSession || fp.Cleanup != "" || !slices.Equal(fp.UnaskedTools, []string{"read"}) || fp.Note == "" {
		t.Fatalf("%+v", fp)
	}
	cc := p.completeConfig()
	if cc.Mode != "" || !slices.Equal(cc.SpawnArgs, []string{"acp"}) || cc.Cleanup.Command != nil {
		t.Fatalf("%+v", cc)
	}
	var _ provider.Completer = p
	var _ provider.CompleteFootprinter = p
}
