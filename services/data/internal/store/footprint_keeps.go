package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// FootprintKeeps stores the user's Keep decisions on Footprint passive
// cleanup (migration 0042). Keeps are plain state, not events: nothing
// follows them.
type FootprintKeeps struct {
	log *Log
}

// NewFootprintKeeps wraps the event log's database.
func NewFootprintKeeps(log *Log) *FootprintKeeps { return &FootprintKeeps{log: log} }

// Put records a Keep, replacing any earlier one for the same repo and bag
// key. DecidedAt is stamped now when unset.
func (s *FootprintKeeps) Put(ctx context.Context, k contracts.FootprintKeep) (contracts.FootprintKeep, error) {
	if verr := k.Validate(); verr != nil {
		return contracts.FootprintKeep{}, verr
	}
	if k.DecidedAt.IsZero() {
		k.DecidedAt = time.Now().UTC()
	}
	tips, err := json.Marshal(k.Tips)
	if err != nil {
		return contracts.FootprintKeep{}, err
	}
	_, err = s.log.db.ExecContext(ctx, `
		INSERT INTO footprint_keeps (repo, bag_key, tips, decided_at, decided_by)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (repo, bag_key) DO UPDATE SET
			tips = excluded.tips, decided_at = excluded.decided_at, decided_by = excluded.decided_by`,
		k.Repo, k.BagKey, string(tips), k.DecidedAt.UTC().Format(time.RFC3339Nano), k.DecidedBy)
	if err != nil {
		return contracts.FootprintKeep{}, fmt.Errorf("footprint keeps: put: %w", err)
	}
	return k, nil
}

// List returns the Keeps for repo, or every repo's when repo is empty,
// ordered by repo then bag key.
func (s *FootprintKeeps) List(ctx context.Context, repo string) ([]contracts.FootprintKeep, error) {
	q := `SELECT repo, bag_key, tips, decided_at, decided_by FROM footprint_keeps`
	var args []any
	if repo != "" {
		q += ` WHERE repo = ?`
		args = append(args, repo)
	}
	rows, err := s.log.db.QueryContext(ctx, q+` ORDER BY repo, bag_key`, args...)
	if err != nil {
		return nil, fmt.Errorf("footprint keeps: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []contracts.FootprintKeep{}
	for rows.Next() {
		var k contracts.FootprintKeep
		var tips, at string
		if err := rows.Scan(&k.Repo, &k.BagKey, &tips, &at, &k.DecidedBy); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tips), &k.Tips); err != nil {
			return nil, fmt.Errorf("footprint keeps: %s/%s: bad tips: %w", k.Repo, k.BagKey, err)
		}
		k.DecidedAt, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, k)
	}
	return out, rows.Err()
}

// Delete removes a Keep; ErrNotFound when there is none.
func (s *FootprintKeeps) Delete(ctx context.Context, repo, bagKey string) error {
	res, err := s.log.db.ExecContext(ctx, `DELETE FROM footprint_keeps WHERE repo = ? AND bag_key = ?`, repo, bagKey)
	if err != nil {
		return fmt.Errorf("footprint keeps: delete: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
