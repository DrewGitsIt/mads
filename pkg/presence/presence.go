// Package presence is the presence report a device attaches to its
// reachability check (docs/NOTIFICATIONS-DESIGN.md, "Presence rides the
// check"): the raw facts a session's host needs to decide which of your
// devices to notify. It is one request header on GET /mesh/hello,
//
//	X-Mads-Presence: v1;kind=desktop;idle=42;focus=ses_0123abcd
//
// and the check must never notice it: Parse does no allocation beyond what
// the caller already holds (Focus is a substring of the header), never
// fails loudly (a header it can't read is simply not presence), and is
// bounded by MaxLen. Facts, not decisions: idle is an age in seconds, not a
// clock time (no clock agreement needed) and not "active" (the threshold is
// the host's policy, so it can change without touching devices).
package presence

import (
	"strconv"
	"strings"
)

// Header is the request header presence travels in.
const Header = "X-Mads-Presence"

// MaxLen bounds a header: anything longer isn't presence.
const MaxLen = 256

// MaxIdle caps a reported age; longer is just "a long time".
const MaxIdle = 7 * 24 * 60 * 60

// maxFocus bounds a focused session id.
const maxFocus = 64

// Kind is what sort of device reports.
type Kind string

const (
	Desktop Kind = "desktop"
	Phone   Kind = "phone"
)

// Presence is one device's report.
type Presence struct {
	Kind Kind
	// Idle is seconds since the device's last input (OS-wide on a desktop).
	// A phone doesn't report it (it's the fallback, not a contender).
	Idle int
	// HasIdle says Idle was reported.
	HasIdle bool
	// Focus is the session focused in a mads window on the device, sent only
	// to the host that owns that session. Empty: none here.
	Focus string
	// Gone says the device is going away (sleep, app to background): drop
	// it now rather than when it expires.
	Gone bool
}

// Format renders p as a header value: "v1" then the fields that are set, in
// a fixed order. An invalid Focus is left out rather than sent.
func Format(p Presence) string {
	var b strings.Builder
	b.Grow(48 + len(p.Focus))
	b.WriteString("v1")
	if p.Gone {
		b.WriteString(";gone")
		return b.String()
	}
	if p.Kind == Desktop || p.Kind == Phone {
		b.WriteString(";kind=")
		b.WriteString(string(p.Kind))
	}
	if p.HasIdle {
		idle := min(max(p.Idle, 0), MaxIdle)
		b.WriteString(";idle=")
		b.WriteString(strconv.Itoa(idle))
	}
	if p.Focus != "" && validFocus(p.Focus) {
		b.WriteString(";focus=")
		b.WriteString(p.Focus)
	}
	return b.String()
}

// Parse reads a header value. ok is false for anything that isn't a v1
// report: empty, too long, another version, or a malformed field. Unknown
// fields are skipped (a later version may add some); a known field with a
// bad value makes the whole report unreadable, so a half-read report never
// counts. It doesn't allocate.
func Parse(s string) (p Presence, ok bool) {
	if s == "" || len(s) > MaxLen {
		return Presence{}, false
	}
	ver, rest, _ := strings.Cut(s, ";")
	if ver != "v1" {
		return Presence{}, false
	}
	for rest != "" {
		var field string
		field, rest, _ = strings.Cut(rest, ";")
		key, val, hasVal := strings.Cut(field, "=")
		switch key {
		case "gone":
			if hasVal {
				return Presence{}, false
			}
			p.Gone = true
		case "kind":
			switch Kind(val) {
			case Desktop:
				p.Kind = Desktop
			case Phone:
				p.Kind = Phone
			default:
				return Presence{}, false
			}
		case "idle":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return Presence{}, false
			}
			p.Idle, p.HasIdle = min(n, MaxIdle), true
		case "focus":
			if !validFocus(val) {
				return Presence{}, false
			}
			p.Focus = val
		}
	}
	return p, true
}

// validFocus is a session id's shape: 1–64 of [A-Za-z0-9_-].
func validFocus(s string) bool {
	if s == "" || len(s) > maxFocus {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
