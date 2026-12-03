package harnessaction

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
)

// slowCodex is a device whose codex update takes long enough to be cut short.
func slowCodex(t *testing.T) *harnessinv.Service {
	t.Helper()
	t.Cleanup(harnesscatalog.SetForTesting(harnesscatalog.Hermetic(harnesscatalog.All())))
	home, madsHome, pathDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MADS_HOME", madsHome)
	t.Setenv("PATH", pathDir)
	t.Setenv(binlocate.EnvAgentBinDir, "")
	t.Setenv("CODEX_HOME", "")
	script := "#!/bin/sh\n[ \"$1\" = update ] && exec /bin/sleep 30\necho 'codex-cli 0.173.0'\n"
	if err := os.WriteFile(filepath.Join(pathDir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return harnessinv.NewService(madsHome, harnessinv.Options{})
}

type sink struct{ ch chan hostaction.Milestone }

func (s sink) record(_ context.Context, m hostaction.Milestone) { s.ch <- m }

func next(t *testing.T, s sink) hostaction.Milestone {
	t.Helper()
	select {
	case m := <-s.ch:
		return m
	case <-time.After(10 * time.Second):
		t.Fatal("no milestone")
	}
	return hostaction.Milestone{}
}

// A device that loses admin here has its running update stopped, and the
// end is recorded as failed, with why.
func TestGrantDropCancelsARemoteUpdate(t *testing.T) {
	s := sink{make(chan hostaction.Milestone, 8)}
	a := New(slowCodex(t), s.record)
	phone := hostaction.Starter{Device: "PHONEFP", Name: "phone"}
	v, err := a.StartUpdate(context.Background(), "codex", phone)
	if err != nil {
		t.Fatal(err)
	}
	if m := next(t, s); m.Type != contracts.HarnessUpdateRequested {
		t.Fatalf("first milestone = %+v", m)
	}

	// Another device can't take the harness while it runs.
	if _, err := a.StartUpdate(context.Background(), "codex", hostaction.Starter{Device: "LAPTOPFP", Name: "laptop"}); err == nil {
		t.Error("a second device started an update over the first")
	} else if holder, busy := IsBusy(err); !busy || holder.Device != "PHONEFP" {
		t.Errorf("err = %v; want busy, held by the phone", err)
	}

	for _, r := range a.Runners() {
		r.GrantChanged("PHONEFP", contracts.GrantControl, false)
	}
	m := next(t, s)
	p := m.Payload.(contracts.HarnessActionPayload)
	if m.Type != contracts.HarnessUpdateFailed || !m.Ended || p.Error != "cancelled: This device's access here changed" {
		t.Fatalf("end milestone = %+v", m)
	}
	v, err = a.WaitUpdate(context.Background(), v.ID, phone, 0)
	if err != nil || !v.Ended || v.Job.State != harnessinv.UpdateFailed {
		t.Errorf("after the drop: %+v, %v", v, err)
	}
}

func TestStarterCancelsItsOwnUpdate(t *testing.T) {
	a := New(slowCodex(t), nil)
	me := hostaction.Starter{}
	v, err := a.StartUpdate(context.Background(), "codex", me)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.CancelUpdate(v.ID, hostaction.Starter{Device: "OTHER"}); err == nil {
		t.Error("another starter cancelled it")
	}
	if err := a.CancelUpdate(v.ID, me); err != nil {
		t.Fatal(err)
	}
	for !v.Ended {
		if v, err = a.WaitUpdate(context.Background(), v.ID, me, v.Version); err != nil {
			t.Fatal(err)
		}
	}
	if v.Job.State != harnessinv.UpdateFailed || v.Reason == "" {
		t.Errorf("cancelled = %+v", v)
	}
}
