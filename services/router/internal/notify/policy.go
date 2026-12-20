package notify

import "time"

// ActiveWithin is how recent a desktop's last input must be for the person
// to count as at it (docs/NOTIFICATIONS-DESIGN.md, "The policy").
const ActiveWithin = 2 * time.Minute

// StartupGrace is how long after the Router starts that having heard no
// presence at all is expected, not news: reports reach it only every ~10 s.
const StartupGrace = 15 * time.Second

// Target is a device a notification goes to: this one (Self), or a paired
// device by fingerprint.
type Target struct {
	Self        bool
	Fingerprint string
}

// Self is the Target for this device.
var Self = Target{Self: true}

// Device is the Target for the paired device with this fingerprint.
func Device(fingerprint string) Target { return Target{Fingerprint: fingerprint} }

// Local is this device's own presence report.
type Local struct {
	LastInputAt time.Time
	// FocusSession is the session focused in a mads window here, set only
	// when it is one of this device's own (the focus's Peer is empty).
	FocusSession string
	// Off: the app reported notifications off here, or that it is going away.
	Off bool
}

// Remote is a paired device's presence report.
type Remote struct {
	Fingerprint string
	// Kind is "desktop" or "phone"; empty counts as desktop.
	Kind string
	// LastInputAt is zero when the device reported no idle time (a phone).
	LastInputAt time.Time
	Focus       string
}

// Inputs is everything Targets looks at.
type Inputs struct {
	// Local is nil when this device has no live report: no mads window.
	Local  *Local
	Remote []Remote
	// SelfEnabled is this device's notifications switch (Config).
	SelfEnabled bool
	// Startup: no presence has been heard at all yet and the Router started
	// under StartupGrace ago.
	Startup bool
}

const kindPhone = "phone"

// Targets is the policy: the devices a notification about sessionID goes
// to, in no order that matters (Self first, then remotes as given). Pure,
// so "nearest" can change without touching anything that calls it.
//
// In order:
//  0. At startup, with no presence heard yet, there is nothing to go on:
//     Self if its switch is on, and nothing remote. (After the grace, no
//     presence means no mads window anywhere, so no targets.)
//  1. A device focused on sessionID and in use (a desktop with input in the
//     last ActiveWithin; a phone, which reports only in the foreground):
//     nobody.
//  2. Desktops in use: all of them (duplicates are fine).
//  3. Phones: all of them (delivery to phones comes later; they stay targets).
//  4. Otherwise every desktop with a live report that isn't off, where it
//     waits until the person is back.
//
// Self is a desktop that counts only with a live report, not off, and its
// switch on; a remote desktop that switched notifications off reports
// nothing, so it is simply absent from Remote.
func Targets(sessionID string, now time.Time, in Inputs) []Target {
	if in.Startup && in.Local == nil && len(in.Remote) == 0 {
		if in.SelfEnabled {
			return []Target{Self}
		}
		return nil
	}
	active := func(t time.Time) bool { return !t.IsZero() && now.Sub(t) < ActiveWithin }

	// 1. Seen already.
	if l := in.Local; l != nil && !l.Off && l.FocusSession == sessionID && active(l.LastInputAt) {
		return nil
	}
	for _, r := range in.Remote {
		if r.Focus != sessionID {
			continue
		}
		if r.Kind == kindPhone || active(r.LastInputAt) {
			return nil
		}
	}

	selfCounts := in.Local != nil && !in.Local.Off && in.SelfEnabled

	// 2. Desktops in use.
	var out []Target
	if selfCounts && active(in.Local.LastInputAt) {
		out = append(out, Self)
	}
	for _, r := range in.Remote {
		if r.Kind != kindPhone && active(r.LastInputAt) {
			out = append(out, Device(r.Fingerprint))
		}
	}
	if len(out) > 0 {
		return out
	}

	// 3. Phones.
	for _, r := range in.Remote {
		if r.Kind == kindPhone {
			out = append(out, Device(r.Fingerprint))
		}
	}
	if len(out) > 0 {
		return out
	}

	// 4. Idle desktops.
	if selfCounts {
		out = append(out, Self)
	}
	for _, r := range in.Remote {
		out = append(out, Device(r.Fingerprint))
	}
	return out
}
