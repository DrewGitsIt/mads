package harnessinv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/harnesspin"
)

func TestServicePinOnlyAFoundCopy(t *testing.T) {
	d := newDevice(t)
	onPath := d.install(filepath.Join(d.path1, "goose"))
	installer := d.install(".local/bin/goose")
	p := newProbe(map[string]string{onPath: "1.45.0", installer: "1.57.1"})
	svc := NewService(d.madsHome, Options{Probe: p.probe})
	ctx := context.Background()

	if _, err := svc.SetPin(ctx, "goose", "/usr/bin/anything-else"); !errors.Is(err, ErrNotPinnable) {
		t.Errorf("pin to an unfound path: err = %v; want ErrNotPinnable", err)
	}
	if _, err := svc.SetPin(ctx, "no-such-harness", installer); !errors.Is(err, ErrUnknownHarness) {
		t.Errorf("pin for an unknown harness: err = %v", err)
	}

	inv, err := svc.SetPin(ctx, "goose", installer)
	if err != nil {
		t.Fatal(err)
	}
	if g := find(t, inv, "goose"); g.Chosen != installer || g.ChosenBy != "pin" {
		t.Errorf("after pinning: chosen = %q by %q", g.Chosen, g.ChosenBy)
	}
	if harnesspin.Lookup(d.madsHome, "goose") != installer {
		t.Error("pin not persisted")
	}

	inv, err = svc.SetPin(ctx, "goose", "")
	if err != nil {
		t.Fatal(err)
	}
	if g := find(t, inv, "goose"); g.Chosen != onPath || g.Pin != "" {
		t.Errorf("after clearing: chosen = %q, pin %q", g.Chosen, g.Pin)
	}
}

// A read always reflects the device now (a harness installed while mads
// runs appears without a rescan); only Rescan re-reads the shell.
func TestServiceReadsAreLiveAndOnlyRescanRefreshesShell(t *testing.T) {
	d := newDevice(t)
	p := newProbe(nil)
	svc := NewService(d.madsHome, Options{Probe: p.probe})
	refreshed := 0
	svc.BeforeRescan = func(context.Context) { refreshed++ }
	ctx := context.Background()

	if g := find(t, svc.Inventory(ctx), "codex"); len(g.Copies) != 0 {
		t.Fatalf("codex = %+v", g)
	}
	d.install(filepath.Join(d.path1, "codex"))
	if g := find(t, svc.Inventory(ctx), "codex"); len(g.Copies) != 1 || refreshed != 0 {
		t.Errorf("after an install: codex = %+v, shell refreshed %d times; want it found, no refresh", g, refreshed)
	}
	svc.Inventory(ctx)
	if p.total() != 1 {
		t.Errorf("%d probes for one unchanged binary over two reads; want 1", p.total())
	}
	svc.Rescan(ctx)
	if refreshed != 1 {
		t.Errorf("Rescan refreshed the shell %d times; want 1", refreshed)
	}
}

func TestDesktopAppIsNotPinnable(t *testing.T) {
	d := newDevice(t)
	app := t.TempDir()
	gui := d.install(filepath.Join(app, "Goose"))
	d.install(filepath.Join(app, "chrome-sandbox"))
	d.install(filepath.Join(d.path1, "goose"))
	// The app on PATH as "goose", behind the CLI, so the scan finds it.
	guiDir := t.TempDir()
	link := filepath.Join(guiDir, "goose")
	if err := os.Symlink(gui, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d.path1+string(filepath.ListSeparator)+guiDir)
	svc := NewService(d.madsHome, Options{Probe: newProbe(nil).probe})
	if _, err := svc.SetPin(context.Background(), "goose", link); !errors.Is(err, ErrNotPinnable) {
		t.Errorf("pin to the desktop app: err = %v; want ErrNotPinnable", err)
	}
}
