package contracts

import (
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// AskReplyMax is the longest reply_text kept, in characters.
const AskReplyMax = 280

// FootprintAskRecord is one stored "Ask the session" for a piece of work
// (docs/FOOTPRINT-DESIGN.md, "Asking the session"), keyed by repo and bag
// key: a new ask replaces the old one. Its embedded state is what the plan
// puts on the card.
type FootprintAskRecord struct {
	Repo   string `json:"repo"`
	BagKey string `json:"bag_key"`
	// Work is what the question named: the bag's name, else its root
	// branch. The reply tool's `work` argument is matched against it.
	Work string `json:"work"`
	// TurnSeq is the event log's head when the ask was sent: the woken
	// session's first session.turn_ended after it is the reply turn.
	TurnSeq int64 `json:"turn_seq"`
	FootprintAskState
}

// Validate checks a record as a caller submits it.
func (r FootprintAskRecord) Validate() *ValidationError {
	var v ValidationError
	if !filepath.IsAbs(r.Repo) {
		v.Add("repo", "must be an absolute path")
	}
	if strings.TrimSpace(r.BagKey) == "" {
		v.Add("bag_key", "required")
	}
	if strings.TrimSpace(r.SessionID) == "" {
		v.Add("session_id", "required")
	}
	switch r.Status {
	case AskWaiting, AskNoReply, AskUnclear:
	case AskReplied:
		if !ValidReplyAnswer(r.ReplyAnswer) {
			v.Add("reply_answer", "must be ship, drop or keep")
		}
	case AskFailed:
		if strings.TrimSpace(r.Reason) == "" {
			v.Add("reason", "required when failed")
		}
	default:
		v.Add("status", "must be waiting, replied, unclear, no_reply or failed")
	}
	if r.AskedAt.IsZero() {
		v.Add("asked_at", "required")
	}
	if utf8.RuneCountInString(r.ReplyText) > AskReplyMax {
		v.Add("reply_text", "at most 280 characters")
	}
	if v.Empty() {
		return nil
	}
	return &v
}

// ValidReplyAnswer reports whether a is one of the Reply* answers.
func ValidReplyAnswer(a string) bool {
	return a == ReplyShip || a == ReplyDrop || a == ReplyKeep
}

// FootprintAskResolve is the body of POST /footprint/asks/resolve: move the
// ask that was sent at AskedAt out of "waiting". Exactly one resolver wins
// (the reply tool, the turn-end fallback, the timeout): the rest get a 409.
type FootprintAskResolve struct {
	Repo   string `json:"repo"`
	BagKey string `json:"bag_key"`
	// AskedAt names the ask: a newer ask for the same work is not resolved
	// by an older one's late reply.
	AskedAt     time.Time `json:"asked_at"`
	Status      string    `json:"status"`
	ReplyAnswer string    `json:"reply_answer,omitempty"`
	ReplyText   string    `json:"reply_text,omitempty"`
	Reason      string    `json:"reason,omitempty"`
}

// FootprintAskReply is the body of POST /sessions/{id}/footprint/reply, what
// the footprint_reply tool sends.
type FootprintAskReply struct {
	Work   string `json:"work"`
	Answer string `json:"answer"`
	Reason string `json:"reason"`
}

// AskWaitMax is how long an ask may stay waiting: past it the card says
// "No reply yet" (design: at most 30 minutes).
const AskWaitMax = 30 * time.Minute

// Expired reports whether a waiting ask has waited past AskWaitMax at now.
func (s FootprintAskState) Expired(now time.Time) bool {
	return s.Status == AskWaiting && now.Sub(s.AskedAt) >= AskWaitMax
}
