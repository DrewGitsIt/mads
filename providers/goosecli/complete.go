package goosecli

import (
	"context"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// completeConfig is goose's complete mode (acprpc.Engine.Complete), from
// the Fast Model research on pop-os (goose 1.64.0, 2026-12-23,
// ~/fm-research-goose/runs): with the guard text the runs made no tool
// call, 5 of 6 answered valid JSON in 2–9 s.
//
//   - Mode "approve": goose asks before every tool call, so every call
//     reaches the engine's refusing gate; nothing runs unasked.
//   - SpawnArgs plain `acp`, no --with-builtin developer: a classifier
//     needs no file or shell tools (the research ran exactly this argv).
//     Config.ExtraArgs, spawn flags for sessions, don't apply.
//   - Env GOOSE_DISABLE_SESSION_NAMING=true (naming is an extra LLM call
//     per prompt) and GOOSE_MAX_TURNS=2 (caps churn: a classifier needs one
//     turn, and a tool-tempted run otherwise looped 29 refused calls over
//     198 s — the research's tempt-1). GOOSE_MODEL / OLLAMA_HOST
//     env overrides do not work in goose 1.64, so the model rides the
//     "model" configOption.
//   - Cleanup: session/delete from a fresh goose acp, by id, no load — the
//     research's acpdelete.py; sent even where goose doesn't advertise it
//     (1.45.0 serves it unadvertised).
func (p *Provider) completeConfig() acprpc.CompleteConfig {
	return acprpc.CompleteConfig{
		Mode:       "approve",
		SpawnArgs:  []string{"acp"},
		Env:        []string{"GOOSE_DISABLE_SESSION_NAMING=true", "GOOSE_MAX_TURNS=2"},
		LedgerPath: p.ledgerPath(),
	}
}

func (p *Provider) ledgerPath() string {
	if p.cfg.StateDir != "" {
		return acprpc.LedgerPathIn(p.cfg.StateDir)
	}
	return acprpc.DefaultLedgerPath(p.Name())
}

// Complete implements provider.Completer through the engine's complete
// mode: a scratch-dir goose acp in approve mode, req.System plus the guard
// through the system-prompt extension method, every ask refused, req.Model
// through the "model" configOption, and the session deleted afterwards.
func (p *Provider) Complete(ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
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
func (p *Provider) SweepCompletions(ctx context.Context) { p.engine().SweepCompletions(ctx) }

// CompleteFootprint: the session is deleted after each call, and approve
// mode asks before every tool, so nothing runs unasked.
func (p *Provider) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{
		LeavesSession: false,
		Cleanup:       "session/delete",
	}
}
