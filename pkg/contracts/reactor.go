package contracts

import "time"

// Reactor names one reader of the event log that turns events into effects
// (docs/REACTIONS-DESIGN.md). Each keeps a marker per key: the event seq it
// has handled through.
type Reactor string

const (
	// ReactorDigest: turn digests for a link (key: link id).
	ReactorDigest Reactor = "digest"
	// ReactorSignal: signal notices for a link (key: link id).
	ReactorSignal Reactor = "signal"
	// ReactorFolderNotice: folder-change notices for a session (key:
	// session id).
	ReactorFolderNotice Reactor = "folder_notice"
	// ReactorSynthesis: task synthesis for a session (key: session id).
	ReactorSynthesis Reactor = "synthesis"
)

// Reactors lists every known reactor.
var Reactors = []Reactor{ReactorDigest, ReactorSignal, ReactorFolderNotice, ReactorSynthesis}

func (r Reactor) Valid() bool {
	for _, v := range Reactors {
		if r == v {
			return true
		}
	}
	return false
}

// KeyedByLink says the reactor's keys are link ids (else session ids).
func (r Reactor) KeyedByLink() bool {
	return r == ReactorDigest || r == ReactorSignal
}

// ReactorCursor is one reader's marker (GET /reactor-cursors/{reactor}/{key}):
// every event with seq <= ThroughSeq has been handled for Key. It moves when
// an effect is created, never on delivery or discard, and only by
// compare-and-set.
type ReactorCursor struct {
	Reactor    Reactor   `json:"reactor"`
	Key        string    `json:"key"`
	ThroughSeq int64     `json:"through_seq"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ReactorCursorAdvance is POST /reactor-cursors/{reactor}/{key}/advance's
// body: move the marker from Expect to To (To >= Expect). The Data Service
// answers 409 code "cursor_moved" if the marker isn't at Expect.
type ReactorCursorAdvance struct {
	Expect int64 `json:"expect"`
	To     int64 `json:"to"`
}
