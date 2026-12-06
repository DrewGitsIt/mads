package delegates

import (
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// sameRecord decides "nothing changed, don't publish": every pair below
// differs in exactly one compared field and must read as different, and the
// equal pairs (including pointers to equal values) as the same.
func TestSameRecordComparesCapabilitiesAndUsageByValue(t *testing.T) {
	caps := func(mod func(*contracts.DelegateCapabilities)) *contracts.DelegateCapabilities {
		c := &contracts.DelegateCapabilities{Steer: contracts.DelegateSteerRelay, Stop: true}
		if mod != nil {
			mod(c)
		}
		return c
	}
	usage := func(mod func(*contracts.Usage)) *contracts.Usage {
		u := &contracts.Usage{InputTokens: 10, OutputTokens: 5, Model: "m"}
		if mod != nil {
			mod(u)
		}
		return u
	}
	end := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		a, b contracts.Delegate
		same bool
	}{
		{"nothing set", contracts.Delegate{}, contracts.Delegate{}, true},
		{"equal capabilities by value", contracts.Delegate{Capabilities: caps(nil)}, contracts.Delegate{Capabilities: caps(nil)}, true},
		{"capabilities gained", contracts.Delegate{}, contracts.Delegate{Capabilities: caps(nil)}, false},
		{"capabilities differ", contracts.Delegate{Capabilities: caps(nil)},
			contracts.Delegate{Capabilities: caps(func(c *contracts.DelegateCapabilities) { c.Stop = false })}, false},
		{"equal usage by value", contracts.Delegate{Usage: usage(nil)}, contracts.Delegate{Usage: usage(nil)}, true},
		{"usage gained", contracts.Delegate{}, contracts.Delegate{Usage: usage(nil)}, false},
		{"usage differs", contracts.Delegate{Usage: usage(nil)},
			contracts.Delegate{Usage: usage(func(u *contracts.Usage) { u.OutputTokens++ })}, false},
		{"end time gained", contracts.Delegate{}, contracts.Delegate{EndedAt: &end}, false},
		{"waiting gained", contracts.Delegate{}, contracts.Delegate{WaitingOn: &contracts.DelegateWaiting{Subagents: 1}}, false},
		{"started later", contracts.Delegate{}, contracts.Delegate{StartedAt: end}, false},
		{"plain field differs", contracts.Delegate{}, contracts.Delegate{Description: "x"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Both directions: "gained" and "lost" are different branches.
			if got := sameRecord(tc.a, tc.b); got != tc.same {
				t.Errorf("sameRecord(a, b) = %v, want %v", got, tc.same)
			}
			if got := sameRecord(tc.b, tc.a); got != tc.same {
				t.Errorf("sameRecord(b, a) = %v, want %v", got, tc.same)
			}
		})
	}
}
