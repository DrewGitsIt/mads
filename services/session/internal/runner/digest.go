package runner

import (
	"sync"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/turndigest"
	"github.com/drewkidwell/mads/providers/provider"
)

// digestAccumulator collects one turn's activity for the digest push, as
// turndigest.Entry values (the shared shape — text chunks verbatim, tool
// uses reduced to {name, path}). A digest carries no raw tool input/output;
// a leader that wants it reads the transcript through get_session_turns
// (2026-10-19), which this accumulator doesn't feed. It mirrors
// services/session/internal/synth's deltaEntry accumulation, but resets
// every turn end rather than on synth's own debounced multi-turn trigger,
// so a digest push
// (docs/LINKED-SESSIONS-DESIGN.md decision 4) carries exactly one turn's
// activity. Its own mutex (distinct from Runner.mu) guards against
// recordUser, called from the Send/Inject goroutine, racing with
// recordEvent/renderAndReset, called from the pump goroutine.
type digestAccumulator struct {
	mu  sync.Mutex
	buf []turndigest.Entry

	// sawUser/allUserDigestAttributed track whether every recordUser call
	// this turn was a digest push (the Router's digest reactor) (Attribution.DigestAttributed)
	// rather than a real user/leader message — renderAndReset reports this
	// as digestOnly so the digest reactor can skip re-triggering on a monitor's own
	// forced turn (self-amplification guard).
	sawUser                 bool
	allUserDigestAttributed bool

	// origin is the highest-precedence prompt origin recorded this turn
	// (originRank); "" when no prompt was recorded.
	origin string
}

// Who started a turn, as session.turn_ended's "origin" (the notification
// primary-session rule, docs/NOTIFICATIONS-DESIGN.md).
const (
	originUser    = "user"    // the human: composer, mesh-relayed device send, their queued message
	originLink    = "link"    // a linked session's message
	originSignal  = "signal"  // a Router signal or notice
	originInbound = "inbound" // a harness peer message or self-wake
	originDigest  = "digest"  // a monitor's digest push
)

// originRank orders origins by precedence: a turn any prompt of which came
// from the user is the user's.
func originRank(o string) int {
	switch o {
	case originUser:
		return 0
	case originLink:
		return 1
	case originSignal:
		return 2
	case originInbound:
		return 3
	case originDigest:
		return 4
	}
	return 5
}

// attributionOrigin maps an injection's Attribution to its origin: digest
// (Kind or DigestAttributed), signal/notice -> signal, anything else (a
// linked session's message) -> link.
func attributionOrigin(a contracts.Attribution) string {
	switch {
	case a.DigestAttributed || a.Kind == "digest":
		return originDigest
	case a.Kind == "signal" || a.Kind == "notice":
		return originSignal
	}
	return originLink
}

// bestOrigin is the highest-precedence of origins ("" when none).
func bestOrigin(origins ...string) string {
	best := ""
	for _, o := range origins {
		if best == "" || originRank(o) < originRank(best) {
			best = o
		}
	}
	return best
}

func (d *digestAccumulator) recordUser(text string, digestAttributed bool, origin string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.origin = bestOrigin(d.origin, origin)
	d.buf = append(d.buf, turndigest.Entry{Kind: turndigest.KindUser, Text: text})
	if !d.sawUser {
		d.allUserDigestAttributed = true
	}
	d.sawUser = true
	if !digestAttributed {
		d.allUserDigestAttributed = false
	}
}

// recordInbound records a message that reached the agent from outside mads
// (inbound.go) as a user-kind entry naming its sender — what prompted the
// turn when it woke the agent. It counts as a real message for digestOnly,
// like an ordinary user turn's.
func (d *digestAccumulator) recordInbound(from, text string) {
	d.recordUser("(message from "+from+") "+text, false, originInbound)
}

func (d *digestAccumulator) recordEvent(ev provider.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch ev.Kind {
	case provider.EventText:
		if ev.Text != "" {
			d.buf = append(d.buf, turndigest.Entry{Kind: turndigest.KindAssistant, Text: ev.Text})
		}
	case provider.EventToolUse:
		if ev.Tool != nil {
			d.buf = append(d.buf, turndigest.Entry{Kind: turndigest.KindTool, Tool: ev.Tool.Name, Path: ev.Tool.Path})
		}
	}
}

// renderAndReset drains the buffer into turndigest's canonical line format
// (the Fast Model prompt shape, same bytes as the old inline rendering) and
// resets it for the next turn. Empty when nothing accumulated (e.g. a turn
// with no assistant text or tool use) — the caller skips the push entirely.
// digestOnly reports whether every recordUser call this turn was a
// digest push, with no real user/leader message mixed in. origin is the
// turn's highest-precedence prompt origin; a turn with no recorded prompt
// (a harness self-wake) is "inbound".
func (d *digestAccumulator) renderAndReset() (out string, digestOnly bool, origin string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.buf) == 0 {
		return "", false, ""
	}
	out = turndigest.Render(d.buf)
	digestOnly = d.sawUser && d.allUserDigestAttributed
	origin = d.origin
	if origin == "" {
		origin = originInbound
	}
	d.origin = ""
	d.buf = nil
	d.sawUser = false
	d.allUserDigestAttributed = false
	return out, digestOnly, origin
}
