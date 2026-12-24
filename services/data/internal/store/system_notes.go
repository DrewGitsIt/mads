package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// System notes (docs/FOOTPRINT-DESIGN.md, "Notes from cleanup"): held updates
// from a system sender such as mads-system-footprint. They live in
// link_digests with link_id NULL, recipient_session_id set and source = the
// sender, always deferred, so counts, the held list, discard/restore and the
// 30-day purge treat them like any held update. They are delivered with the
// recipient's next message (see the Router), never as a turn of their own.

const (
	// systemNoteCap bounds one recipient's waiting system notes: appending
	// past it drops the oldest first, like linkDigestCap.
	systemNoteCap = 32
	// MaxSystemNoteText bounds one note's text, in bytes.
	MaxSystemNoteText = 16 * 1024
	// systemNoteKind is the wrapper kind a system note is delivered as: a
	// notice, from the sender's name.
	systemNoteKind = "notice"
)

// systemSourceRe is the shape of a system sender's name.
var systemSourceRe = regexp.MustCompile(`^mads-system-[a-z0-9-]+$`)

func validateSystemNote(n *contracts.SystemNote) *contracts.ValidationError {
	var v contracts.ValidationError
	if len(n.Source) > 64 || !systemSourceRe.MatchString(n.Source) {
		v.Add("source", "must match mads-system-[a-z0-9-]+ (at most 64 characters)")
	}
	if n.Text == "" {
		v.Add("text", "is required")
	}
	if len(n.Text) > MaxSystemNoteText {
		v.Add("text", "is too long")
	}
	if len(v.Errors) == 0 {
		return nil
	}
	return &v
}

// QueueSystemNote holds n for sessionID until its next message. ErrNotFound
// if the session doesn't exist. Per-recipient cap: the oldest waiting notes
// go first (discarded ones are outside the cap, as for link updates). Emits
// the waiting-count session.updated. No turn, no wake: this only writes.
func (l *Links) QueueSystemNote(ctx context.Context, sessionID string, n *contracts.SystemNote) error {
	if verr := validateSystemNote(n); verr != nil {
		return verr
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now().UTC()
	}
	attribution, err := json.Marshal(contracts.Attribution{SourceName: n.Source, Kind: systemNoteKind})
	if err != nil {
		return err
	}
	return l.log.WithTx(ctx, func(tx *Tx) error {
		if _, err := l.sessions.getInTx(tx, sessionID); err != nil {
			return err
		}
		res, err := tx.Exec(
			`INSERT INTO link_digests (link_id, text, created_at, deferred, attribution, recipient_session_id, source)
			 VALUES (NULL, ?, ?, 1, ?, ?, ?)`,
			n.Text, n.CreatedAt.Format(time.RFC3339Nano), string(attribution), sessionID, n.Source)
		if err != nil {
			return err
		}
		if n.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`DELETE FROM link_digests WHERE link_id IS NULL AND recipient_session_id = ? AND discarded_at = '' AND id NOT IN
			 (SELECT id FROM link_digests WHERE link_id IS NULL AND recipient_session_id = ? AND discarded_at = '' ORDER BY id DESC LIMIT ?)`,
			sessionID, sessionID, systemNoteCap); err != nil {
			return err
		}
		return appendWaitingChanged(tx, sessionID)
	})
}

// DrainSystemNotes atomically returns and clears sessionID's waiting system
// notes, oldest first, each as a LinkDigest with its Attribution (kind
// notice, from the source). Discarded ones are never returned and are
// deleted by the drain, as a deferred link drain does.
func (l *Links) DrainSystemNotes(ctx context.Context, sessionID string) ([]contracts.LinkDigest, error) {
	var out []contracts.LinkDigest
	err := l.log.WithTx(ctx, func(tx *Tx) error {
		rows, err := tx.Query(
			`SELECT id, source, text, created_at FROM link_digests
			 WHERE link_id IS NULL AND recipient_session_id = ? AND deferred = 1 AND discarded_at = '' ORDER BY id`, sessionID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				d         contracts.LinkDigest
				source    string
				createdAt string
			)
			if err := rows.Scan(&d.ID, &source, &d.Text, &createdAt); err != nil {
				_ = rows.Close()
				return err
			}
			d.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
			d.Deferred = true
			d.Attribution = &contracts.Attribution{SourceName: source, Kind: systemNoteKind}
			out = append(out, d)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		res, err := tx.Exec(
			`DELETE FROM link_digests WHERE link_id IS NULL AND recipient_session_id = ? AND deferred = 1`, sessionID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return appendWaitingChanged(tx, sessionID)
		}
		return nil
	})
	return out, err
}
