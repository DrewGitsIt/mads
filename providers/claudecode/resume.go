package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// cleanupDays is cleanupPeriodDays from the settings.json beside the
// transcripts, else the default (unset, unreadable, or not a positive
// number).
func (p *Provider) cleanupDays() int {
	if p.cfg.TranscriptDir == "" {
		return claudeCleanupDefaultDays
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(p.cfg.TranscriptDir), "settings.json"))
	if err != nil {
		return claudeCleanupDefaultDays
	}
	var s struct {
		Days *float64 `json:"cleanupPeriodDays"`
	}
	if json.Unmarshal(b, &s) != nil || s.Days == nil || *s.Days < 1 {
		return claudeCleanupDefaultDays
	}
	return int(*s.Days)
}

// CanResume implements provider.ResumeChecker from the transcript file alone:
// present means claude can resume it, unless its mtime is already older than
// cleanupPeriodDays, when claude deletes it at its next startup.
func (p *Provider) CanResume(_ context.Context, ref string) (provider.ResumeState, error) {
	if ref == "" {
		return provider.ResumeState{}, errors.New("can resume: empty session ref")
	}
	path, err := p.transcriptPath(ref)
	if errors.Is(err, provider.ErrTranscriptMissing) {
		return provider.ResumeState{Status: provider.ResumeExpired, Detail: "claude no longer has this conversation"}, nil
	}
	if err != nil {
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: err.Error()}, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return provider.ResumeState{Status: provider.ResumeExpired, Detail: "claude no longer has this conversation"}, nil
		}
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: err.Error()}, nil
	}
	days := p.cleanupDays()
	exp := fi.ModTime().Add(time.Duration(days) * 24 * time.Hour)
	if !exp.After(time.Now()) {
		return provider.ResumeState{Status: provider.ResumeExpiring, ExpiresAt: &exp,
			Detail: fmt.Sprintf("untouched more than %d days: claude deletes it at its next launch", days)}, nil
	}
	return provider.ResumeState{Status: provider.ResumeAvailable, ExpiresAt: &exp,
		Detail: fmt.Sprintf("claude keeps it until %s (cleanupPeriodDays %d)", exp.Format("Jan 2"), days)}, nil
}
