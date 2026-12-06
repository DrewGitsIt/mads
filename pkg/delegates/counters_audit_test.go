package delegates_test

import (
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/delegates"
	"github.com/drewkidwell/mads/providers/provider"
)

// A stored record's own capabilities survive a Seed; one with none gets the
// defaults corrected by its evidence.
func TestSeedKeepsStoredCapabilities(t *testing.T) {
	tr := delegates.New("ses_1", 0)
	tr.SetDefaults(delegates.CapabilityDefaults{Caps: contracts.DelegateCapabilities{Steer: contracts.DelegateSteerRelay}})
	stored := contracts.DelegateCapabilities{Steer: contracts.DelegateSteerDirect, Stop: true}
	got := byID(t, tr.Seed([]contracts.Delegate{
		{HarnessID: "kept", State: contracts.DelegateRunning, Runs: 1, Capabilities: &stored},
		{HarnessID: "bare", State: contracts.DelegateRunning, Runs: 1},
	}, at(5)))
	if c := got["kept"].Capabilities; c == nil || *c != stored {
		t.Errorf("stored capabilities = %+v, want %+v", c, stored)
	}
	if c := got["bare"].Capabilities; c == nil || c.Steer != contracts.DelegateSteerRelay || c.Stop {
		t.Errorf("resolved capabilities = %+v, want the defaults", c)
	}
}

// Relay re-entries share a spawn call: usage goes to the one that is
// running, or failing that to the one there is; never to another delegate's.
func TestUsagePicksTheRunningEntryAmongSharedSpawnCalls(t *testing.T) {
	finish := func(tr *delegates.Tracker, id string, sec int) {
		one(t, tr.Task(completedTask(id), at(sec)))
	}
	tests := []struct {
		name  string
		setup func(tr *delegates.Tracker)
		want  string
	}{
		{"running one started later", func(tr *delegates.Tracker) {
			one(t, tr.Task(started("a", "toolu_x", false), at(0)))
			one(t, tr.Task(started("b", "toolu_x", false), at(1)))
			finish(tr, "a", 2)
		}, "b"},
		{"running one started first", func(tr *delegates.Tracker) {
			one(t, tr.Task(started("a", "toolu_x", false), at(0)))
			one(t, tr.Task(started("b", "toolu_x", false), at(1)))
			finish(tr, "b", 2)
		}, "a"},
		{"only a finished one", func(tr *delegates.Tracker) {
			one(t, tr.Task(started("a", "toolu_x", false), at(0)))
			finish(tr, "a", 1)
		}, "a"},
		{"another delegate's spawn call", func(tr *delegates.Tracker) {
			one(t, tr.Task(started("a", "toolu_x", false), at(0)))
			finish(tr, "a", 1)
			one(t, tr.Task(started("c", "toolu_other", false), at(2)))
		}, "a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := delegates.New("ses_1", 0)
			tc.setup(tr)
			got, held := tr.Usage("toolu_x", &provider.Usage{InputTokens: 7, Model: "m"}, at(10))
			if held {
				t.Fatal("first usage report was held")
			}
			if d := one(t, got); d.HarnessID != tc.want {
				t.Errorf("usage went to %q, want %q", d.HarnessID, tc.want)
			}
		})
	}
}

// A notification's counters are folded whichever of them it carries, and a
// notification carrying none leaves what an earlier one recorded.
func TestNotificationFoldsWhicheverCountersItCarries(t *testing.T) {
	tests := []struct {
		name                      string
		tokens, tools, ms         int
		wantTokens, wantTools, wm int
	}{
		{"only tokens", 40, 0, 0, 40, 0, 0},
		{"only tool uses", 0, 4, 0, 0, 4, 0},
		{"only duration", 0, 0, 700, 0, 0, 700},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := delegates.New("ses_1", 0)
			one(t, tr.Task(started("a", "toolu_a", true), at(0)))
			d := one(t, tr.Task(ended("a", tc.tokens, tc.tools, tc.ms), at(1)))
			if d.TotalTokens != tc.wantTokens || d.ToolUses != tc.wantTools || d.DurationMS != tc.wm {
				t.Errorf("tokens %d tools %d ms %d, want %d %d %d", d.TotalTokens, d.ToolUses, d.DurationMS, tc.wantTokens, tc.wantTools, tc.wm)
			}
		})
	}

	t.Run("a report with none keeps the last", func(t *testing.T) {
		tr := delegates.New("ses_1", 0)
		one(t, tr.Task(started("a", "toolu_a", true), at(0)))
		one(t, tr.Task(ended("a", 99, 1, 1900), at(1)))
		none(t, tr.Task(ended("a", 0, 0, 0), at(2)))
	})
}

// A progress line carrying only one counter still sets the run's counters;
// one carrying neither leaves them. Read back from the ending it never
// reported.
func TestProgressCountersFeedTheRunTotals(t *testing.T) {
	tests := []struct {
		name         string
		steps        [][2]int // tools, ms per progress line
		wantT, wantM int
	}{
		{"only tool uses", [][2]int{{2, 0}}, 2, 0},
		{"only duration", [][2]int{{0, 300}}, 0, 300},
		{"a later line with neither keeps the last", [][2]int{{3, 100}, {0, 0}}, 3, 100},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := delegates.New("ses_1", 0)
			one(t, tr.Task(started("a", "toolu_a", true), at(0)))
			for i, s := range tc.steps {
				tr.Task(progress("a", s[0], s[1]), at(1+i))
			}
			d := one(t, tr.Task(contracts.SubagentTask{Phase: "updated", TaskID: "a", Status: "completed"}, at(9)))
			counters(t, d, tc.wantT, tc.wantM, 0, 0)
		})
	}
}

// Each status word settles with the word kept as the reason; a missing one
// reads as completed.
func TestSettledReasonKeepsTheStatusWord(t *testing.T) {
	for status, want := range map[string]string{
		"":         "completed",
		"done":     "done",
		"success":  "success",
		" Killed ": "killed",
		"exploded": "exploded",
	} {
		tr := delegates.New("ses_1", 0)
		one(t, tr.Task(started("a", "toolu_a", true), at(0)))
		d := one(t, tr.Task(contracts.SubagentTask{Phase: "notification", TaskID: "a", Status: status}, at(1)))
		if d.Reason != want {
			t.Errorf("status %q → reason %q, want %q", status, d.Reason, want)
		}
	}
}

// Delegates started in the same instant come back in id order, however they
// arrived.
func TestSameInstantStartsOrderByID(t *testing.T) {
	for _, order := range [][]string{{"a", "b", "c"}, {"c", "b", "a"}, {"b", "c", "a"}} {
		tr := delegates.New("ses_1", 0)
		for _, id := range order {
			one(t, tr.Task(started(id, "toolu_"+id, false), at(0)))
		}
		got := tr.ProcessExit(at(1))
		if len(got) != 3 || got[0].HarnessID != "a" || got[1].HarnessID != "b" || got[2].HarnessID != "c" {
			t.Errorf("started %v: got order %+v", order, got)
		}
	}
}

// Two delegates that each name the other as their spawner (bad data) must
// not hang the turn-end walk up the spawn chain; both are foreground and
// running, so both end with the turn.
func TestTurnEndSurvivesAParentCycle(t *testing.T) {
	tr := delegates.New("ses_1", 0)
	one(t, tr.Task(started("a", "toolu_a", false), at(0)))
	one(t, tr.Task(nested("b", "toolu_b", "toolu_a", false), at(1)))
	one(t, tr.AdoptParent("a", "b"))

	done := make(chan []contracts.Delegate, 1)
	go func() { done <- tr.TurnEnd(at(2)) }()
	select {
	case got := <-done:
		if len(got) != 2 || got[0].State != contracts.DelegateStopped || got[1].State != contracts.DelegateStopped {
			t.Errorf("TurnEnd = %+v, want both stopped", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TurnEnd did not return on a parent cycle")
	}
}
