package codexcli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/drewkidwell/mads/providers/provider"
)

// codexHome is $CODEX_HOME (else ~/.codex) as a codex spawned by this
// provider sees it.
func (p *Provider) codexHome() string {
	return strings.TrimPrefix(accountKey(p.env(nil)), accountPrefix)
}

// CanResume implements provider.ResumeChecker from the rollout file codex
// resumes from: $CODEX_HOME/sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl.
// codex has no known retention setting, so there is no ExpiresAt.
func (p *Provider) CanResume(_ context.Context, ref string) (provider.ResumeState, error) {
	if ref == "" {
		return provider.ResumeState{}, errors.New("can resume: empty thread id")
	}
	home := p.codexHome()
	if home == "" {
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: "codex home unknown"}, nil
	}
	if strings.ContainsAny(ref, `*?[\/`) {
		return provider.ResumeState{Status: provider.ResumeExpired, Detail: "not a codex thread id"}, nil
	}
	matches, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+ref+".jsonl"))
	if err != nil {
		return provider.ResumeState{Status: provider.ResumeUnknown, Detail: err.Error()}, nil
	}
	if len(matches) == 0 {
		return provider.ResumeState{Status: provider.ResumeExpired, Detail: "codex has no rollout for this thread"}, nil
	}
	return provider.ResumeState{Status: provider.ResumeAvailable, Detail: "codex holds the rollout"}, nil
}
