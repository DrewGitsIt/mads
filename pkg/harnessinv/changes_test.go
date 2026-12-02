package harnessinv

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/harnesspin"
)

// recorder collects OnChange batches.
type recorder struct {
	got []contracts.HarnessChangedPayload
}

func (r *recorder) on(_ context.Context, c []contracts.HarnessChangedPayload) {
	r.got = append(r.got, c...)
}

func (r *recorder) take() []contracts.HarnessChangedPayload {
	g := r.got
	r.got = nil
	return g
}

func newTrackedService(t *testing.T, d *device, p *fakeProbe) (*Service, *recorder) {
	t.Helper()
	svc := NewService(d.madsHome, Options{Probe: p.probe})
	rec := &recorder{}
	svc.OnChange = rec.on
	return svc, rec
}

func TestChangesAcrossInstallUpdateSwitchRemove(t *testing.T) {
	d := newDevice(t)
	ctx := context.Background()
	codex := filepath.Join(d.path1, "codex")
	p := newProbe(map[string]string{codex: "codex-cli 0.172.0"})
	svc, rec := newTrackedService(t, d, p)

	// The first scan ever is a baseline, even with nothing installed.
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("baseline scan reported %+v", got)
	}

	d.install(codex)
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 1 || got[0].Change != contracts.HarnessInstalled || got[0].Version != "0.172.0" || got[0].Harness != "codex" {
		t.Fatalf("install: %+v", got)
	}

	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("no change, yet reported %+v", got)
	}

	// A self-update rewrites the binary in place.
	p.outputs[codex] = "codex-cli 0.173.0"
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(codex, later, later); err != nil {
		t.Fatal(err)
	}
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 1 || got[0].Change != contracts.HarnessUpdated || got[0].PrevVersion != "0.172.0" || got[0].Version != "0.173.0" {
		t.Fatalf("update: %+v", got)
	}

	// A pin to another copy is a switch.
	other := d.install(".local/bin/codex")
	p.outputs[other] = "codex-cli 0.170.0"
	if err := harnesspin.Set(d.madsHome, "codex", other); err != nil {
		t.Fatal(err)
	}
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 1 || got[0].Change != contracts.HarnessSwitched || got[0].PrevPath != codex || got[0].Path != other {
		t.Fatalf("switch: %+v", got)
	}

	if err := harnesspin.Set(d.madsHome, "codex", ""); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{codex, other} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 1 || got[0].Change != contracts.HarnessRemoved || got[0].PrevVersion == "" || got[0].Path != "" {
		t.Fatalf("remove: %+v", got)
	}
}

// A change made while mads wasn't running is reported at the next scan.
func TestChangeWhileStoppedIsReportedAfterRestart(t *testing.T) {
	d := newDevice(t)
	ctx := context.Background()
	goose := d.install(filepath.Join(d.path1, "goose"))
	p := newProbe(map[string]string{goose: " 1.45.0"})
	first, _ := newTrackedService(t, d, p)
	first.Inventory(ctx)

	p.outputs[goose] = " 1.57.1"
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(goose, later, later); err != nil {
		t.Fatal(err)
	}
	restarted, rec := newTrackedService(t, d, p)
	restarted.Inventory(ctx)
	if got := rec.take(); len(got) != 1 || got[0].Change != contracts.HarnessUpdated || got[0].Version != "1.57.1" {
		t.Errorf("after restart: %+v", got)
	}
}

func TestDetectOnlyHarnessesAreNotTracked(t *testing.T) {
	d := newDevice(t)
	ctx := context.Background()
	svc, rec := newTrackedService(t, d, newProbe(nil))
	svc.Inventory(ctx)
	d.install(filepath.Join(d.path1, "gemini"))
	svc.Inventory(ctx)
	if got := rec.take(); len(got) != 0 {
		t.Errorf("a detect-only harness raised %+v", got)
	}
}
