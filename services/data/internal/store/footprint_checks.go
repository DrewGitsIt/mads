package store

import (
	"context"
	"fmt"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// FootprintChecks stores the T3 job's cached content checks (migration
// 0043). Plain state, not events. A row's freshness is the caller's call
// (FootprintBagCheck.NameFreshFor / AnswerFreshFor); the store never expires anything.
type FootprintChecks struct {
	log *Log
}

// NewFootprintChecks wraps the event log's database.
func NewFootprintChecks(log *Log) *FootprintChecks { return &FootprintChecks{log: log} }

// Put records a check, replacing any earlier one for the same repo and bag
// key. CheckedAt is stamped now when unset.
func (s *FootprintChecks) Put(ctx context.Context, c contracts.FootprintBagCheck) (contracts.FootprintBagCheck, error) {
	if verr := c.Validate(); verr != nil {
		return contracts.FootprintBagCheck{}, verr
	}
	if c.CheckedAt.IsZero() {
		c.CheckedAt = time.Now().UTC()
	}
	_, err := s.log.db.ExecContext(ctx, `
		INSERT INTO footprint_checks (repo, bag_key, tips_hash, central_sha, name, answer, evidence, checked_at, model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo, bag_key) DO UPDATE SET
			tips_hash = excluded.tips_hash, central_sha = excluded.central_sha, name = excluded.name,
			answer = excluded.answer, evidence = excluded.evidence, checked_at = excluded.checked_at, model = excluded.model`,
		c.Repo, c.BagKey, c.TipsHash, c.CentralSHA, c.Name, c.Answer, c.Evidence,
		c.CheckedAt.UTC().Format(time.RFC3339Nano), c.Model)
	if err != nil {
		return contracts.FootprintBagCheck{}, fmt.Errorf("footprint checks: put: %w", err)
	}
	return c, nil
}

// List returns the checks for repo, or every repo's when repo is empty,
// ordered by repo then bag key.
func (s *FootprintChecks) List(ctx context.Context, repo string) ([]contracts.FootprintBagCheck, error) {
	q := `SELECT repo, bag_key, tips_hash, central_sha, name, answer, evidence, checked_at, model FROM footprint_checks`
	var args []any
	if repo != "" {
		q += ` WHERE repo = ?`
		args = append(args, repo)
	}
	rows, err := s.log.db.QueryContext(ctx, q+` ORDER BY repo, bag_key`, args...)
	if err != nil {
		return nil, fmt.Errorf("footprint checks: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []contracts.FootprintBagCheck{}
	for rows.Next() {
		var c contracts.FootprintBagCheck
		var at string
		if err := rows.Scan(&c.Repo, &c.BagKey, &c.TipsHash, &c.CentralSHA, &c.Name, &c.Answer, &c.Evidence, &at, &c.Model); err != nil {
			return nil, err
		}
		c.CheckedAt, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, c)
	}
	return out, rows.Err()
}
