package contracts

import (
	"path/filepath"
	"strings"
	"time"
)

// FootprintPlan is GET /footprint/plan: what passive cleanup would do and
// ask, per piece of work ("bag"), judged from the current Footprint snapshot
// (docs/FOOTPRINT-DESIGN.md, Passive cleanup). It is read-only: nothing here
// has been done. Later increments consume it: the validation harness (P7),
// the T3 FastModel job (P8, fills Card.Answer), the overview UI (P9), and
// automation (P11, executes t1 and t2).
type FootprintPlan struct {
	// Bags lists every piece of work, one entry each, including the ones
	// that need nothing (tier "absent", with AbsentReason). Order is
	// deterministic: by repo path, then root branch, with a folder-level t1
	// entry right after its work's entry.
	Bags      []FootprintBag `json:"bags"`
	ScannedAt time.Time      `json:"scanned_at"`
	// Notes are caveats, carried from the snapshot ("2 repos couldn't be
	// read") plus the plan's own ("couldn't check running processes").
	Notes []string `json:"notes,omitempty"`
}

// Bag tiers (FootprintBag.Tier).
const (
	// TierT1: clear rebuildable directories (node_modules, build, ...) in
	// one folder idle 7+ days. Silent, nothing to undo.
	TierT1 = "t1"
	// TierT2: the work is in main; remove it (archive each tip, remove
	// folders and branches). Receipt in Cleaned up, 30-day undo.
	TierT2 = "t2"
	// TierCard: a Needs you card (FootprintBag.Card is set).
	TierCard = "card"
	// TierAbsent: nothing shown and nothing done (AbsentReason says why).
	TierAbsent = "absent"
)

// Actions (FootprintBag.Action) reuse the cleanup modes: CleanupRemove for
// t2, CleanupClearRebuildables for t1; "" for cards and absent bags (a card's
// Clean up button later acts as t2 does).

// Card kinds (FootprintCard.Kind).
const (
	// CardInMain: "Is <work> already in main?" Merging conflicts, or the
	// verdict is unknown; needs the T3 content check.
	CardInMain = "in_main"
	// CardStillGoing: "Is <work> still going?" Not in main and forgotten.
	CardStillGoing = "still_going"
	// CardNobodyClaims: "Nobody claims <work>. Is it still needed?" Not in
	// main, forgotten, and no session made it.
	CardNobodyClaims = "nobody_claims"
)

// Card answers (FootprintCard.Answer), written by the T3 job (P8). "" until
// checked.
const (
	AnswerYes    = "yes"
	AnswerMostly = "mostly"
	AnswerPartly = "partly"
	AnswerNo     = "no"
)

// Card primary buttons (FootprintCard.Primary).
const (
	PrimaryCleanUp = "clean_up"
	PrimaryKeep    = "keep"
)

// FootprintBag is one piece of work: a root branch plus every branch whose
// kept-by chain ends at it (a branch in no chain is a bag of one), or, with
// Tier t1, one folder's rebuildable directories.
//
// A work bag is keyed by its root branch. A t1 bag is keyed "t1:<folder
// path>": it has one member (the folder's branch), Bytes are the
// rebuildable bytes, and it comes in addition to that work's own bag.
type FootprintBag struct {
	// Key is the root branch name ("t1:<folder>" for a t1 bag). With Repo it
	// identifies the bag; a FootprintKeep's BagKey is this.
	Key  string `json:"key"`
	Repo string `json:"repo"` // repo main folder path
	// Name is what the work does, in a user's words ("Sign in from any
	// device"), written by the T3 job (P8) from a fresh cached check. Empty
	// until named.
	Name string `json:"name,omitempty"`
	// Members are item IDs ("<repo>#<branch>"), root first, then the rest
	// sorted by branch. Checkout items are never members: a bag whose root
	// is the branch checked out in the main folder lists only the branches
	// it keeps, and is absent.
	Members []string `json:"members"`
	// Owner is the root's, or the dominant traced member owner when the
	// root has none.
	Owner FootprintOwner `json:"owner"`
	// Bytes is the members' folders' size on disk, never counting checkout
	// folders (t1: the rebuildable bytes of its one folder).
	Bytes int64 `json:"bytes"`
	// Tips maps each member branch to its tip sha: the Keep key.
	Tips map[string]string `json:"tips"`
	// UntouchedSince is the newest of the members' MovedAt and their
	// folders' last write; zero when unknown.
	UntouchedSince time.Time `json:"untouched_since"`
	Tier           string    `json:"tier"`
	// Action is CleanupRemove (t2), CleanupClearRebuildables (t1), or "".
	Action string `json:"action,omitempty"`
	// Card is set exactly when Tier is "card".
	Card *FootprintCard `json:"card,omitempty"`
	// AbsentReason says why nothing is shown or done; set exactly when Tier
	// is "absent" (one human sentence).
	AbsentReason string `json:"absent_reason,omitempty"`
	// Warnings are for the meta line, e.g. "1 uncommitted change: Clean up
	// discards it".
	Warnings []string `json:"warnings,omitempty"`
	// Uncommitted maps each member item ID whose folder has uncommitted
	// files to the fingerprint of that state when the plan was built. Clean
	// up sends it back as FootprintCleanupRequest.UncommittedFingerprints so
	// it discards only what the card showed.
	Uncommitted map[string]string `json:"uncommitted,omitempty"`
}

// FootprintCard is one Needs you card's content (UI table in the design).
type FootprintCard struct {
	// Kind is a Card* const.
	Kind string `json:"kind"`
	// NeedsCheck is true while the T3 job hasn't answered (always for
	// in_main until P8).
	NeedsCheck bool `json:"needs_check"`
	// Answer is "" until checked, then an Answer* const.
	Answer string `json:"answer,omitempty"`
	// Evidence is the answer's one line ("Not in main, untouched 24 days.
	// Remote mads access research is asleep."); the T3 job writes in_main's.
	Evidence string `json:"evidence,omitempty"`
	// Primary is the emphasised button: Primary* const.
	Primary string       `json:"primary"`
	Ask     FootprintAsk `json:"ask"`
	// InMain marks a nobody_claims card whose work is already in main: no
	// session made it and nothing would be lost, so the card asks whether to
	// clean it up. Passive cleanup never removes untraced work by itself.
	InMain bool `json:"in_main,omitempty"`
	// AskState is the card's Ask the session progress; nil when never asked.
	// P10 fills it; the overview renders it.
	AskState *FootprintAskState `json:"ask_state,omitempty"`
}

// Ask states (FootprintAskState.Status).
const (
	// AskWaiting: the session was woken and its turn hasn't ended (at most
	// 30 minutes).
	AskWaiting = "waiting"
	// AskReplied: the session answered; ReplyAnswer says how.
	AskReplied = "replied"
	// AskUnclear: the turn ended without a clear answer ("read it in the
	// session").
	AskUnclear = "unclear"
	// AskNoReply: the wait ran out ("No reply yet"); Ask is available again.
	AskNoReply = "no_reply"
	// AskFailed: the wake failed; Reason says why and Ask is disabled.
	AskFailed = "failed"
)

// Reply answers (FootprintAskState.ReplyAnswer).
const (
	ReplyShip = "ship"
	ReplyDrop = "drop"
	ReplyKeep = "keep"
)

// FootprintAskState is where a card's Ask the session stands.
type FootprintAskState struct {
	// Status is an Ask* const.
	Status    string    `json:"status"`
	SessionID string    `json:"session_id"`
	AskedAt   time.Time `json:"asked_at"`
	// ReplyAnswer is a Reply* const; set when Status is "replied".
	ReplyAnswer string `json:"reply_answer,omitempty"`
	// ReplyText is the session's one-line reason (or FastModel's reading of
	// its plain-text reply).
	ReplyText string `json:"reply_text,omitempty"`
	// Reason says why for "failed" ("Couldn't reach it: its conversation
	// expired").
	Reason string `json:"reason,omitempty"`
}

// Receipt kinds (FootprintReceipt.Kind).
const (
	// ReceiptRemoved: a work (t2, or a card's Clean up) was removed; each
	// tip is archived and Undo-able until UndoableUntil.
	ReceiptRemoved = "removed"
	// ReceiptClearedRebuildables: a folder's rebuildable directories were
	// cleared (t1); nothing to undo.
	ReceiptClearedRebuildables = "cleared_rebuildables"
)

// FootprintReceipt is one row of the overview's Cleaned up section: what
// happened to one piece of work, from GET /footprint/receipts?since=. The
// automation (P11) writes one per bag it executed; skipped work gets none.
type FootprintReceipt struct {
	// ID is the receipt's row id (set by the Data Service); Undo names it.
	ID     int64  `json:"id"`
	Repo   string `json:"repo"`
	BagKey string `json:"bag_key"`
	// Name is the work's name (the bag's, as the card showed it); the root
	// branch when the T3 job hadn't named it.
	Name string `json:"name"`
	// SessionID is the owning session when there was one (it may since have
	// been deleted); SessionName groups the row ("From <session>"). Both
	// are empty for build caches and unowned work.
	SessionID   string `json:"session_id,omitempty"`
	SessionName string `json:"session_name"`
	// FoundInMainAt is when the work landed in main (kind removed): the
	// commit time of the first commit on the central branch that contains
	// the work's root tip. Nil when it couldn't be worked out.
	FoundInMainAt *time.Time `json:"found_in_main_at,omitempty"`
	// UntouchedDays is how long the work had been idle when cleaned.
	UntouchedDays int `json:"untouched_days,omitempty"`
	// Kind is a Receipt* const.
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
	// CleanedAt is when it happened.
	CleanedAt time.Time `json:"cleaned_at"`
	// ArchiveRefs are the archived tips Undo restores (kind removed).
	ArchiveRefs []string `json:"archive_refs"`
	// UndoableUntil is when the archive expires; zero when there is nothing
	// to undo.
	UndoableUntil time.Time `json:"undoable_until"`
	// UndoneAt is when Undo restored the work; nil while it stands.
	UndoneAt *time.Time `json:"undone_at,omitempty"`
}

// Validate checks a receipt as the Router submits it.
func (r FootprintReceipt) Validate() *ValidationError {
	var v ValidationError
	if !filepath.IsAbs(r.Repo) {
		v.Add("repo", "must be an absolute path")
	}
	if strings.TrimSpace(r.BagKey) == "" {
		v.Add("bag_key", "required")
	}
	switch r.Kind {
	case ReceiptRemoved:
		if len(r.ArchiveRefs) == 0 {
			v.Add("archive_refs", "a removed receipt needs at least one archive ref")
		}
	case ReceiptClearedRebuildables:
	default:
		v.Add("kind", "must be "+ReceiptRemoved+" or "+ReceiptClearedRebuildables)
	}
	for _, ref := range r.ArchiveRefs {
		if !strings.HasPrefix(ref, FootprintArchivePrefix) {
			v.Add("archive_refs", "must be archive refs ("+FootprintArchivePrefix+"...)")
			break
		}
	}
	if v.Empty() {
		return nil
	}
	return &v
}

// FootprintAsk is whether "Ask the session" works for a card.
type FootprintAsk struct {
	Available bool `json:"available"`
	// Reason is shown under the disabled button ("Session was deleted", "No
	// session made this", "Its conversation expired Nov 17"); empty when
	// available.
	Reason string `json:"reason,omitempty"`
}
