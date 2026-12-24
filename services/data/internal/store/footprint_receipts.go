package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// FootprintReceipts stores what Footprint's automation cleaned (migration
// 0045). Plain state, not events.
type FootprintReceipts struct {
	log *Log
}

// NewFootprintReceipts wraps the event log's database.
func NewFootprintReceipts(log *Log) *FootprintReceipts { return &FootprintReceipts{log: log} }

const receiptCols = `id, repo, bag_key, name, session_id, session_name, found_in_main_at, untouched_days, kind, bytes, cleaned_at, archive_refs, undoable_until, undone_at`

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Add records a receipt and returns it with its ID. CleanedAt is stamped now
// when unset.
func (s *FootprintReceipts) Add(ctx context.Context, r contracts.FootprintReceipt) (contracts.FootprintReceipt, error) {
	if verr := r.Validate(); verr != nil {
		return contracts.FootprintReceipt{}, verr
	}
	if r.CleanedAt.IsZero() {
		r.CleanedAt = time.Now().UTC()
	}
	if r.ArchiveRefs == nil {
		r.ArchiveRefs = []string{}
	}
	refs, err := json.Marshal(r.ArchiveRefs)
	if err != nil {
		return contracts.FootprintReceipt{}, err
	}
	var found any
	if r.FoundInMainAt != nil {
		found = fmtTime(*r.FoundInMainAt)
	}
	res, err := s.log.db.ExecContext(ctx, `
		INSERT INTO footprint_receipts (repo, bag_key, name, session_id, session_name, found_in_main_at, untouched_days, kind, bytes, cleaned_at, archive_refs, undoable_until)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Repo, r.BagKey, r.Name, r.SessionID, r.SessionName, found, r.UntouchedDays, r.Kind, r.Bytes,
		fmtTime(r.CleanedAt), string(refs), fmtTime(r.UndoableUntil))
	if err != nil {
		return contracts.FootprintReceipt{}, fmt.Errorf("footprint receipts: add: %w", err)
	}
	r.ID, _ = res.LastInsertId()
	r.UndoneAt = nil
	return r, nil
}

func scanReceipt(row rowScanner) (contracts.FootprintReceipt, error) {
	var r contracts.FootprintReceipt
	var found, undone sql.NullString
	var refs, cleaned, until string
	if err := row.Scan(&r.ID, &r.Repo, &r.BagKey, &r.Name, &r.SessionID, &r.SessionName, &found, &r.UntouchedDays, &r.Kind, &r.Bytes, &cleaned, &refs, &until, &undone); err != nil {
		return contracts.FootprintReceipt{}, err
	}
	if err := json.Unmarshal([]byte(refs), &r.ArchiveRefs); err != nil {
		return contracts.FootprintReceipt{}, fmt.Errorf("receipt %d: bad archive refs: %w", r.ID, err)
	}
	if r.ArchiveRefs == nil {
		r.ArchiveRefs = []string{}
	}
	r.CleanedAt = parseTime(cleaned)
	r.UndoableUntil = parseTime(until)
	if found.Valid && found.String != "" {
		t := parseTime(found.String)
		r.FoundInMainAt = &t
	}
	if undone.Valid && undone.String != "" {
		t := parseTime(undone.String)
		r.UndoneAt = &t
	}
	return r, nil
}

// List returns the receipts cleaned at or after since (every one when since
// is zero), newest first. Never nil.
func (s *FootprintReceipts) List(ctx context.Context, since time.Time) ([]contracts.FootprintReceipt, error) {
	rows, err := s.log.db.QueryContext(ctx, `SELECT `+receiptCols+` FROM footprint_receipts ORDER BY cleaned_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("footprint receipts: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []contracts.FootprintReceipt{}
	for rows.Next() {
		r, err := scanReceipt(rows)
		if err != nil {
			return nil, err
		}
		// Filtered here, on parsed times: the stored strings have varying
		// fractional digits, so they don't compare as text.
		if !since.IsZero() && r.CleanedAt.Before(since) {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Get returns one receipt; ErrNotFound when there is none.
func (s *FootprintReceipts) Get(ctx context.Context, id int64) (contracts.FootprintReceipt, error) {
	r, err := scanReceipt(s.log.db.QueryRowContext(ctx, `SELECT `+receiptCols+` FROM footprint_receipts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return contracts.FootprintReceipt{}, ErrNotFound
	}
	return r, err
}

// MarkUndone stamps undone_at. ErrNotFound when there is no such receipt,
// ErrStale when it was already undone (the first Undo's time stands).
func (s *FootprintReceipts) MarkUndone(ctx context.Context, id int64, at time.Time) (contracts.FootprintReceipt, error) {
	res, err := s.log.db.ExecContext(ctx, `UPDATE footprint_receipts SET undone_at = ? WHERE id = ? AND undone_at IS NULL`, fmtTime(at), id)
	if err != nil {
		return contracts.FootprintReceipt{}, fmt.Errorf("footprint receipts: undo: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.Get(ctx, id); err != nil {
			return contracts.FootprintReceipt{}, err
		}
		return contracts.FootprintReceipt{}, ErrStale
	}
	return s.Get(ctx, id)
}
