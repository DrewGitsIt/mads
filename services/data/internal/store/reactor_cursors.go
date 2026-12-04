package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// ErrCursorMoved is a compare-and-set on a reactor marker finding it
// somewhere other than where the caller expected: another reconcile moved
// it first, so the caller's effect is not written.
var ErrCursorMoved = errors.New("reactor cursor moved")

// CursorMovedError is ErrCursorMoved with where the marker really is.
type CursorMovedError struct {
	Reactor contracts.Reactor
	Key     string
	Expect  int64
	Current int64
}

func (e *CursorMovedError) Error() string {
	return fmt.Sprintf("%s marker for %s is at %d, not %d: %v", e.Reactor, e.Key, e.Current, e.Expect, ErrCursorMoved)
}

func (e *CursorMovedError) Unwrap() error { return ErrCursorMoved }

// ReactorCursors is the reactor marker store (docs/REACTIONS-DESIGN.md,
// "Markers"): one "handled through" event seq per reader and key. Marker
// writes emit no event — like the mailbox, they are plumbing between the
// Router's reconciles, and an event would move the head they are read
// against.
type ReactorCursors struct {
	log *Log
}

// NewReactorCursors wraps the event log's database.
func NewReactorCursors(log *Log) *ReactorCursors {
	return &ReactorCursors{log: log}
}

// Get returns reactor's marker for key. The key must name an existing link
// (digest, signal) or session (folder_notice, synthesis), else ErrNotFound.
// A missing marker shouldn't happen (migration 0039 and creation seed
// them); if it does, it is created at the head and logged, never read as 0.
func (c *ReactorCursors) Get(ctx context.Context, reactor contracts.Reactor, key string) (*contracts.ReactorCursor, error) {
	if verr := validateReactor(reactor); verr != nil {
		return nil, verr
	}
	var out *contracts.ReactorCursor
	err := c.log.WithTx(ctx, func(tx *Tx) error {
		var err error
		out, err = cursorInTx(tx, reactor, key)
		return err
	})
	return out, err
}

// Advance moves reactor's marker for key from expect to to, compare-and-
// set: a *CursorMovedError if it isn't at expect. to must not be behind
// expect. This is the marker-only move, for owed events consumed with no
// row to write; a digest row and its marker move go through AppendDigest.
func (c *ReactorCursors) Advance(ctx context.Context, reactor contracts.Reactor, key string, expect, to int64) (*contracts.ReactorCursor, error) {
	if verr := validateReactor(reactor); verr != nil {
		return nil, verr
	}
	if verr := validateAdvance("expect", "to", expect, to); verr != nil {
		return nil, verr
	}
	var out *contracts.ReactorCursor
	err := c.log.WithTx(ctx, func(tx *Tx) error {
		var err error
		out, err = advanceCursorInTx(tx, reactor, key, expect, to)
		return err
	})
	return out, err
}

func validateReactor(reactor contracts.Reactor) *contracts.ValidationError {
	if reactor.Valid() {
		return nil
	}
	var v contracts.ValidationError
	v.Add("reactor", fmt.Sprintf("unknown reactor %q", reactor))
	return &v
}

// validateAdvance checks a marker move's shape, naming the fields as the
// caller's body does (expect/to, or expect_through/through on a digest
// append).
func validateAdvance(expectField, toField string, expect, to int64) *contracts.ValidationError {
	var v contracts.ValidationError
	if expect < 0 {
		v.Add(expectField, "must not be negative")
	}
	if to < expect {
		v.Add(toField, fmt.Sprintf("must not be behind the expected marker (%d < %d)", to, expect))
	}
	if v.Empty() {
		return nil
	}
	return &v
}

// cursorInTx reads a marker, creating a missing one at the head (logged).
// The key's link or session must exist.
//
// Created at the head, the marker is already past the event that triggered
// this read, so that event is dropped rather than reacted to. A marker can
// only be missing for a link or session created while the Data Service was
// rolled back to a version before migration 0039, which doesn't seed
// markers on create; the drop is the price of never replaying the log.
func cursorInTx(tx *Tx, reactor contracts.Reactor, key string) (*contracts.ReactorCursor, error) {
	if err := cursorKeyExistsInTx(tx, reactor, key); err != nil {
		return nil, err
	}
	cur := &contracts.ReactorCursor{Reactor: reactor, Key: key}
	var updatedAt string
	err := tx.QueryRow(`SELECT through_seq, updated_at FROM reactor_cursors WHERE reactor = ? AND key = ?`,
		string(reactor), key).Scan(&cur.ThroughSeq, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		if err := seedCursorsInTx(tx, key, reactor); err != nil {
			return nil, err
		}
		log.Printf("reactor cursors: %s marker for %s was missing; created at the head", reactor, key)
		return cursorInTx(tx, reactor, key)
	}
	if err != nil {
		return nil, err
	}
	cur.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return cur, nil
}

func cursorKeyExistsInTx(tx *Tx, reactor contracts.Reactor, key string) error {
	q, what := `SELECT 1 FROM sessions WHERE id = ?`, "session"
	if reactor.KeyedByLink() {
		q, what = `SELECT 1 FROM links WHERE id = ?`, "link"
	}
	var one int
	err := tx.QueryRow(q, key).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reactor cursors: %s %s: %w", what, key, ErrNotFound)
	}
	return err
}

// advanceCursorInTx is the compare-and-set inside a caller's transaction.
func advanceCursorInTx(tx *Tx, reactor contracts.Reactor, key string, expect, to int64) (*contracts.ReactorCursor, error) {
	cur, err := cursorInTx(tx, reactor, key)
	if err != nil {
		return nil, err
	}
	if cur.ThroughSeq != expect {
		return nil, &CursorMovedError{Reactor: reactor, Key: key, Expect: expect, Current: cur.ThroughSeq}
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(`UPDATE reactor_cursors SET through_seq = ?, updated_at = ? WHERE reactor = ? AND key = ? AND through_seq = ?`,
		to, now.Format(time.RFC3339Nano), string(reactor), key, expect); err != nil {
		return nil, err
	}
	cur.ThroughSeq, cur.UpdatedAt = to, now
	return cur, nil
}

// seedCursorsInTx creates key's markers for reactors at the head, as seen
// inside tx (so a creation event appended earlier in it is covered). An
// existing marker is left where it is.
func seedCursorsInTx(tx *Tx, key string, reactors ...contracts.Reactor) error {
	var head int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&head); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, r := range reactors {
		if _, err := tx.Exec(`INSERT INTO reactor_cursors (reactor, key, through_seq, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (reactor, key) DO NOTHING`, string(r), key, head, now); err != nil {
			return err
		}
	}
	return nil
}

// deleteCursorsInTx removes key's markers for reactors.
func deleteCursorsInTx(tx *Tx, key string, reactors ...contracts.Reactor) error {
	for _, r := range reactors {
		if _, err := tx.Exec(`DELETE FROM reactor_cursors WHERE reactor = ? AND key = ?`, string(r), key); err != nil {
			return err
		}
	}
	return nil
}

// The reactors keyed by each kind of row, seeded with it and removed with it.
var (
	linkReactors    = []contracts.Reactor{contracts.ReactorDigest, contracts.ReactorSignal}
	sessionReactors = []contracts.Reactor{contracts.ReactorFolderNotice, contracts.ReactorSynthesis}
)

// List returns every marker reactor keeps, ordered by key: the keys a
// reconcile sweep visits (every link for digest and signal, every session
// otherwise, since creation seeds them).
func (c *ReactorCursors) List(ctx context.Context, reactor contracts.Reactor) ([]contracts.ReactorCursor, error) {
	if verr := validateReactor(reactor); verr != nil {
		return nil, verr
	}
	rows, err := c.log.db.QueryContext(ctx,
		`SELECT key, through_seq, updated_at FROM reactor_cursors WHERE reactor = ? ORDER BY key`, string(reactor))
	if err != nil {
		return nil, err
	}
	out := []contracts.ReactorCursor{}
	for rows.Next() {
		cur := contracts.ReactorCursor{Reactor: reactor}
		var updatedAt string
		if err := rows.Scan(&cur.Key, &cur.ThroughSeq, &updatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cur.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
		out = append(out, cur)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}
