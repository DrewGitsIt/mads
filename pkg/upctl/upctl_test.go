package upctl

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRequestRoundTrip(t *testing.T) {
	home := t.TempDir()
	if r, err := ReadRequest(home); r != nil || err != nil {
		t.Fatalf("empty home: %+v %v", r, err)
	}
	if err := WriteRequest(home, Request{Name: "v0.2.0", Mode: "later"}); err == nil {
		t.Fatal("a bad mode was accepted")
	}
	if err := WriteRequest(home, Request{Name: "v0.2.0", Mode: ModeWhenIdle}); err != nil {
		t.Fatal(err)
	}
	r, err := ReadRequest(home)
	if err != nil || r == nil || r.Name != "v0.2.0" || r.Mode != ModeWhenIdle || r.RequestedAt.IsZero() {
		t.Fatalf("read back %+v %v", r, err)
	}
	fi, err := os.Stat(filepath.Join(home, "run", requestFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("request file mode: %v %v", fi.Mode(), err)
	}
	if err := ClearRequest(home); err != nil {
		t.Fatal(err)
	}
	if err := ClearRequest(home); err != nil {
		t.Fatalf("clearing twice: %v", err)
	}
	if r, _ := ReadRequest(home); r != nil {
		t.Fatal("request still there after ClearRequest")
	}
}

func TestStateAndAlive(t *testing.T) {
	home := t.TempDir()
	s := State{PID: os.Getpid(), Install: "/x/versions/v0.1.0", Version: "v0.1.0", RouterAddr: "localhost:1",
		Switch: &SwitchState{Phase: PhaseWaitingIdle, To: "v0.2.0", Busy: &Busy{Turns: 2}}}
	if err := WriteState(home, s); err != nil {
		t.Fatal(err)
	}
	got, err := ReadState(home)
	if err != nil || got == nil || !got.Alive() || got.Switch.Busy.Turns != 2 || got.Switch.Busy.Idle() {
		t.Fatalf("read back %+v %v", got, err)
	}
	got.PID = 1 << 30 // no such process
	if got.Alive() {
		t.Fatal("a dead pid reads as alive")
	}
	var none *State
	if none.Alive() {
		t.Fatal("nil state reads as alive")
	}
	if err := ClearState(home); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadState(home); got != nil {
		t.Fatal("state still there after ClearState")
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "run", stateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(home); err == nil {
		t.Fatal("a corrupt state file read without error")
	}
}
