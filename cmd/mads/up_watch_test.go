package main

import (
	"context"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/upctl"
)

func TestWatchRequestsFiresOnWriteAndClear(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := watchRequests(ctx, home, t.Logf)
	if ch == nil {
		t.Skip("no file watch on this host")
	}
	expect := func(what string, want bool) {
		t.Helper()
		select {
		case <-ch:
			if !want {
				t.Fatalf("%s: unexpected nudge", what)
			}
		case <-time.After(time.Second):
			if want {
				t.Fatalf("%s: no nudge within 1s", what)
			}
		}
	}
	if err := upctl.WriteRequest(home, upctl.Request{Name: "v1", Mode: upctl.ModeWhenIdle}); err != nil {
		t.Fatal(err)
	}
	expect("request written", true)
	if err := upctl.ClearRequest(home); err != nil {
		t.Fatal(err)
	}
	expect("request cleared", true)
	// Other files in run/ are not requests.
	if err := upctl.WriteState(home, upctl.State{PID: 1}); err != nil {
		t.Fatal(err)
	}
	expect("state written", false)
}
