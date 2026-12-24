package hermescli

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/drewkidwell/mads/providers/provider"
)

// retentionDays is sessions.retention_days from the home's config.yaml, else
// the default.
func (p *Provider) retentionDays() int {
	b, err := os.ReadFile(filepath.Join(p.home(), "config.yaml"))
	if err != nil {
		return hermesRetentionDefaultDays
	}
	var c struct {
		Sessions struct {
			Days *int `yaml:"retention_days"`
		} `yaml:"sessions"`
	}
	if yaml.Unmarshal(b, &c) != nil || c.Sessions.Days == nil || *c.Sessions.Days < 1 {
		return hermesRetentionDefaultDays
	}
	return *c.Sessions.Days
}

// CanResume implements provider.ResumeChecker from state.db's sessions row,
// the same lookup as the resume guard (requireStoredSession). No ExpiresAt:
// hermes prunes by ended-at, which the check doesn't read.
func (p *Provider) CanResume(ctx context.Context, ref string) (provider.ResumeState, error) {
	if ref == "" {
		return provider.ResumeState{}, errors.New("can resume: empty session ref")
	}
	db, _, err := p.openStore()
	if errors.Is(err, errNoStore) {
		return provider.ResumeState{Status: provider.ResumeExpired, Detail: "hermes has no session store"}, nil
	}
	if err != nil {
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: err.Error()}, nil
	}
	defer func() { _ = db.Close() }()
	var one int
	switch err := db.QueryRowContext(ctx, "SELECT 1 FROM sessions WHERE id = ?", ref).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return provider.ResumeState{Status: provider.ResumeExpired, Detail: "hermes has no such session"}, nil
	case err != nil:
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: err.Error()}, nil
	}
	return provider.ResumeState{Status: provider.ResumeAvailable, Detail: "hermes holds the session"}, nil
}
