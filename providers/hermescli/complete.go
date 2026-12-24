package hermescli

import (
	"context"
	"strings"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// completeConfig is hermes's complete mode (acprpc.Engine.Complete), from
// the Fast Model research (2026-12-23, /tmp/fm-research-agy-hermes/):
// with the engine's guard text 6/6 runs made no tool call and answered in
// 1.3–2.4 s (the JSON fenced, which fastmodel's extractJSON accepts);
// without it, one run read, searched and ran `find` over $HOME for 141 s.
//
//   - Mode "default": hermes's most-asking mode ("ask before every edit");
//     its asks carry synthetic edit-approval ids, which the engine's
//     referee attributes to the announced call.
//   - UnaskedClasses read, search, execute: hermes runs reads, searches
//     and the commands its reviewer doesn't flag without asking (the
//     unguarded research run: read_file, search_files, terminal, none
//     asked), so one stops the completion at announcement.
//   - WrapSystem: the persona envelope Start uses (wrapSystemPrompt), as
//     the research's probe sent it.
//   - Cleanup: `hermes sessions delete --yes <id>` with only the id this
//     call's session/new returned, after hermes-acp exits; "No session"
//     (already gone) counts as cleaned. HERMES_HOME is whatever the
//     binding already runs against — never a scratch home (a fresh one
//     bootstraps a 600 MB install) — and no config is changed.
//     UnpromptedLeavesNothing: hermes writes no state.db row for a session
//     that never prompts (probe-emptynew), so model discovery and a call
//     that failed before its prompt run no ~5 s CLI.
//
// hermes also makes one auxiliary title-generation model call per new
// session; that is its config's to turn off, and mads leaves it.
func (p *Provider) completeConfig() acprpc.CompleteConfig {
	cli := p.cleanupCLI()
	return acprpc.CompleteConfig{
		Mode:           "default",
		SpawnArgs:      []string{},
		UnaskedClasses: []string{"read", "search", "execute"},
		WrapSystem:     wrapSystemPrompt,
		Cleanup: acprpc.CompleteCleanup{
			Command: func(id string) []string {
				if cli == "" {
					return nil // no hermes CLI: a failed cleanup, retried later
				}
				return []string{cli, "sessions", "delete", "--yes", id}
			},
			Gone:                    func(out string) bool { return strings.Contains(out, "No session '") },
			UnpromptedLeavesNothing: true,
		},
		LedgerPath: p.ledgerPath(),
	}
}

// cleanupCLI is Config.CLIBin, else the `hermes` beside hermes-acp
// (cliBin, auth.go) — the same install as the sessions it cleans.
func (p *Provider) cleanupCLI() string {
	if p.cfg.CLIBin != "" {
		return p.cfg.CLIBin
	}
	return p.cliBin()
}

func (p *Provider) ledgerPath() string {
	if p.cfg.StateDir != "" {
		return acprpc.LedgerPathIn(p.cfg.StateDir)
	}
	return acprpc.DefaultLedgerPath(p.Name())
}

// Complete implements provider.Completer through the engine's complete
// mode: a scratch-dir hermes-acp in default mode, req.System plus the
// guard as the wrapped first-send prefix, every ask refused, req.Model
// through session/set_model ("provider:model" ids), and the session
// deleted afterwards. Refused before any spawn when hermes would
// bootstrap its install (ready).
func (p *Provider) Complete(ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
	if err := p.ready(); err != nil {
		return provider.CompleteResult{}, err
	}
	res, err := p.engine().Complete(ctx, req)
	if err != nil {
		if rle := rateLimit(err.Error()); rle != nil {
			return provider.CompleteResult{}, rle
		}
		return provider.CompleteResult{}, err
	}
	return res, nil
}

// SweepCompletions retries the cleanup of completion sessions an earlier
// call or a crashed process left (the ledger), for a caller to run when
// the provider starts; Complete runs it on every call too.
func (p *Provider) SweepCompletions(ctx context.Context) {
	if p.ready() != nil {
		return
	}
	p.engine().SweepCompletions(ctx)
}

// CompleteFootprint: the session is deleted after each call; hermes runs
// reads, searches and unflagged commands without asking (each stops the
// call when it starts), and titles every new session with an extra model
// call.
func (p *Provider) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{
		LeavesSession: false,
		Cleanup:       "hermes sessions delete",
		UnaskedTools:  []string{"read", "search", "execute"},
		Note:          "Hermes makes one extra model call per completion to title its session.",
	}
}
