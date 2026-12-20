package notify

import (
	"slices"
	"testing"
	"time"
)

func TestTargets(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-30 * time.Second)
	stale := now.Add(-ActiveWithin - time.Second)
	const sid = "ses_1"

	desk := func(fp string, input time.Time, focus string) Remote {
		return Remote{Fingerprint: fp, Kind: "desktop", LastInputAt: input, Focus: focus}
	}
	phone := func(fp, focus string) Remote { return Remote{Fingerprint: fp, Kind: "phone", Focus: focus} }
	local := func(input time.Time, focus string, off bool) *Local {
		return &Local{LastInputAt: input, FocusSession: focus, Off: off}
	}

	for _, tc := range []struct {
		name string
		in   Inputs
		want []Target
	}{
		// Rule 1: seen already.
		{"focused here and active: nobody", Inputs{Local: local(recent, sid, false), SelfEnabled: true, Remote: []Remote{desk("m", recent, "")}}, nil},
		{"focused here but idle: not seen", Inputs{Local: local(stale, sid, false), SelfEnabled: true}, []Target{Self}},
		{"focused on another session here", Inputs{Local: local(recent, "ses_2", false), SelfEnabled: true}, []Target{Self}},
		{"focused on a remote desktop, active: nobody", Inputs{Local: local(recent, "", false), SelfEnabled: true, Remote: []Remote{desk("m", recent, sid)}}, nil},
		{"focused on a remote desktop, idle: not seen", Inputs{Remote: []Remote{desk("m", stale, sid)}}, []Target{Device("m")}},
		{"focused on a phone: nobody", Inputs{Local: local(recent, "", false), SelfEnabled: true, Remote: []Remote{phone("p", sid)}}, nil},
		{"focus while off doesn't suppress", Inputs{Local: local(recent, sid, true), SelfEnabled: true, Remote: []Remote{desk("m", recent, "")}}, []Target{Device("m")}},

		// Rule 2: desktops in use.
		{"active local only", Inputs{Local: local(recent, "", false), SelfEnabled: true}, []Target{Self}},
		{"active local and active remote: both", Inputs{Local: local(recent, "", false), SelfEnabled: true, Remote: []Remote{desk("m", recent, ""), desk("i", stale, "")}}, []Target{Self, Device("m")}},
		{"active remote beats an idle local and a phone", Inputs{Local: local(stale, "", false), SelfEnabled: true, Remote: []Remote{desk("m", recent, ""), phone("p", "")}}, []Target{Device("m")}},
		{"active desktop beats a phone", Inputs{Local: local(recent, "", false), SelfEnabled: true, Remote: []Remote{phone("p", "")}}, []Target{Self}},
		{"empty kind counts as desktop", Inputs{Remote: []Remote{{Fingerprint: "m", LastInputAt: recent}}}, []Target{Device("m")}},

		// Rule 3: phones.
		{"idle desktops, a phone: the phone", Inputs{Local: local(stale, "", false), SelfEnabled: true, Remote: []Remote{desk("m", stale, ""), phone("p", "")}}, []Target{Device("p")}},
		{"phone only", Inputs{Remote: []Remote{phone("p", "")}}, []Target{Device("p")}},
		{"phone focused elsewhere is still a target", Inputs{Remote: []Remote{phone("p", "ses_2")}}, []Target{Device("p")}},

		// Rule 4: idle desktops.
		{"idle local", Inputs{Local: local(stale, "", false), SelfEnabled: true}, []Target{Self}},
		{"idle local and idle remote: both wait", Inputs{Local: local(stale, "", false), SelfEnabled: true, Remote: []Remote{desk("m", stale, "")}}, []Target{Self, Device("m")}},
		{"remote reported no idle time: live, so it waits", Inputs{Remote: []Remote{desk("m", time.Time{}, "")}}, []Target{Device("m")}},

		// Off and disabled.
		{"local off: never a target", Inputs{Local: local(recent, "", true), SelfEnabled: true, Remote: []Remote{desk("m", stale, "")}}, []Target{Device("m")}},
		{"local off, nobody else", Inputs{Local: local(recent, "", true), SelfEnabled: true}, nil},
		{"switch off: never a target", Inputs{Local: local(recent, "", false), SelfEnabled: false, Remote: []Remote{desk("m", stale, "")}}, []Target{Device("m")}},
		{"switch off, nobody else", Inputs{Local: local(recent, "", false)}, nil},
		{"switch off still sees focus", Inputs{Local: local(recent, sid, false), Remote: []Remote{desk("m", stale, "")}}, nil},

		// Nothing heard.
		{"no presence after startup: nobody", Inputs{SelfEnabled: true}, nil},
		{"startup, nothing heard: self", Inputs{SelfEnabled: true, Startup: true}, []Target{Self}},
		{"startup, nothing heard, switch off", Inputs{Startup: true}, nil},
		{"startup flag with presence heard is ignored", Inputs{Startup: true, SelfEnabled: true, Remote: []Remote{desk("m", recent, "")}}, []Target{Device("m")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Targets(sid, now, tc.in)
			if !slices.Equal(got, tc.want) {
				t.Errorf("Targets = %+v, want %+v", got, tc.want)
			}
		})
	}
}
