package codexcli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

func TestCanResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "0199aaaa-bbbb-7ccc-8ddd-eeeeffff0000"
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-01T00-00-00-"+id+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(Config{EnvPassthrough: []string{"CODEX_HOME"}})
	ctx := context.Background()
	if st, err := p.CanResume(ctx, id); err != nil || st.Status != provider.ResumeAvailable {
		t.Fatalf("present: %+v, %v", st, err)
	}
	for _, ref := range []string{"0199aaaa-0000-7000-8000-000000000000", "*", "../x"} {
		if st, err := p.CanResume(ctx, ref); err != nil || st.Status != provider.ResumeExpired {
			t.Fatalf("%q: %+v, %v; want expired", ref, st, err)
		}
	}
	if _, err := p.CanResume(ctx, ""); err == nil {
		t.Fatal("empty ref: want error")
	}
}
