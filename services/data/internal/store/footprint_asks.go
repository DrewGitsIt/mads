package store

import (
	"context"
	"fmt"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// FootprintAsks stores "Ask the session" state (migration 0044). Plain
// state, not events. The store never expires a waiting ask by itself: the
// Router reads asked_at (contracts.FootprintAskState.Expired) and resolves.
type FootprintAsks struct {
	log *Log
}

// NewFootprintAsks wraps the event log's database.
func NewFootprintAsks(log *Log) *FootprintAsks { return &FootprintAsks{log: log} }

const askCols = `repo, bag_key, session_id, work, asked_at, status, reply_answer, reply_text, reason, turn_seq`

// Put records an ask, replacing any earlier one for the same repo and bag
// key. AskedAt is stamped now when unset.
func (s *FootprintAsks) Put(ctx context.Context, a contracts.FootprintAskRecord) (contracts.FootprintAskRecord, error) {
	if a.AskedAt.IsZero() {
		a.AskedAt = time.Now().UTC()
	}
	a.AskedAt = a.AskedAt.UTC()
	if verr := a.Validate(); verr != nil {
		return contracts.FootprintAskRecord{}, verr
	}
	_, err := s.log.db.ExecContext(ctx, `
		INSERT INTO footprint_asks (`+askCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo, bag_key) DO UPDATE SET
			session_id = excluded.session_id, work = excluded.work, asked_at = excluded.asked_at,
			status = excluded.status, reply_answer = excluded.reply_answer, reply_text = excluded.reply_text,
			reason = excluded.reason, turn_seq = excluded.turn_seq`,
		a.Repo, a.BagKey, a.SessionID, a.Work, a.AskedAt.Format(time.RFC3339Nano), a.Status,
		a.ReplyAnswer, a.ReplyText, a.Reason, a.TurnSeq)
	if err != nil {
		return contracts.FootprintAskRecord{}, fmt.Errorf("footprint asks: put: %w", err)
	}
	return a, nil
}

// AskFilter narrows List; empty fields match everything.
type AskFilter struct{ Repo, SessionID, Status string }

// List returns the asks matching f, ordered by repo then bag key.
func (s *FootprintAsks) List(ctx context.Context, f AskFilter) ([]contracts.FootprintAskRecord, error) {
	q := `SELECT ` + askCols + ` FROM footprint_asks WHERE 1 = 1`
	var args []any
	for _, c := range []struct{ col, val string }{{"repo", f.Repo}, {"session_id", f.SessionID}, {"status", f.Status}} {
		if c.val != "" {
			q += ` AND ` + c.col + ` = ?`
			args = append(args, c.val)
		}
	}
	rows, err := s.log.db.QueryContext(ctx, q+` ORDER BY repo, bag_key`, args...)
	if err != nil {
		return nil, fmt.Errorf("footprint asks: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []contracts.FootprintAskRecord{}
	for rows.Next() {
		var a contracts.FootprintAskRecord
		var at string
		if err := rows.Scan(&a.Repo, &a.BagKey, &a.SessionID, &a.Work, &at, &a.Status, &a.ReplyAnswer, &a.ReplyText, &a.Reason, &a.TurnSeq); err != nil {
			return nil, err
		}
		a.AskedAt, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// Resolve moves the ask sent at r.AskedAt from waiting to r.Status, once:
// ErrStale when there is no such waiting ask (already resolved, replaced by
// a newer ask, or cleared), so racing resolvers can't both win.
func (s *FootprintAsks) Resolve(ctx context.Context, r contracts.FootprintAskResolve) (contracts.FootprintAskRecord, error) {
	cur := contracts.FootprintAskRecord{Repo: r.Repo, BagKey: r.BagKey, FootprintAskState: contracts.FootprintAskState{
		Status: r.Status, SessionID: "x", AskedAt: r.AskedAt, ReplyAnswer: r.ReplyAnswer, ReplyText: r.ReplyText, Reason: r.Reason,
	}}
	if r.Status == contracts.AskWaiting {
		var v contracts.ValidationError
		v.Add("status", "can't resolve to waiting")
		return contracts.FootprintAskRecord{}, &v
	}
	if verr := cur.Validate(); verr != nil {
		return contracts.FootprintAskRecord{}, verr
	}
	res, err := s.log.db.ExecContext(ctx, `
		UPDATE footprint_asks SET status = ?, reply_answer = ?, reply_text = ?, reason = ?
		WHERE repo = ? AND bag_key = ? AND asked_at = ? AND status = ?`,
		r.Status, r.ReplyAnswer, r.ReplyText, r.Reason,
		r.Repo, r.BagKey, r.AskedAt.UTC().Format(time.RFC3339Nano), contracts.AskWaiting)
	if err != nil {
		return contracts.FootprintAskRecord{}, fmt.Errorf("footprint asks: resolve: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return contracts.FootprintAskRecord{}, ErrStale
	}
	list, err := s.List(ctx, AskFilter{Repo: r.Repo})
	if err != nil {
		return contracts.FootprintAskRecord{}, err
	}
	for _, a := range list {
		if a.BagKey == r.BagKey {
			return a, nil
		}
	}
	return contracts.FootprintAskRecord{}, ErrNotFound
}

// Delete removes an ask; ErrNotFound when there is none.
func (s *FootprintAsks) Delete(ctx context.Context, repo, bagKey string) error {
	res, err := s.log.db.ExecContext(ctx, `DELETE FROM footprint_asks WHERE repo = ? AND bag_key = ?`, repo, bagKey)
	if err != nil {
		return fmt.Errorf("footprint asks: delete: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
