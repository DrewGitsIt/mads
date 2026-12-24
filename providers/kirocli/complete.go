package kirocli

import (
	"context"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// completeConfig is kiro-cli's complete mode (acprpc.Engine.Complete).
// UNVERIFIED: there is no kiro-cli on the research machines, so nothing
// here is capture-backed beyond the documented ACP surface the engine
// already rides (kiro.dev/docs/cli/acp; README.md).
//
//   - No Mode: kiro documents no trust mode vocabulary; its default
//     per-request policy (reads don't ask, the rest does) is the
//     most-asking it gets, and the engine refuses every ask.
//   - SpawnArgs plain `acp`: Config.ExtraArgs are session spawn flags.
//   - No cleanup command: kiro documents no session delete. The engine
//     still tries session/delete after the call (an agent can serve it
//     unadvertised); -32601 settles the ledger entry, and the session
//     stays — declared in the footprint.
//   - The system prompt rides the first send (the engine's default
//     strategy), as for Start. A req.Model fails wrapping
//     provider.ErrUnsupported unless kiro offers ACP's models selector.
func (p *Provider) completeConfig() acprpc.CompleteConfig {
	return acprpc.CompleteConfig{
		SpawnArgs:  []string{"acp"},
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
// mode over `kiro-cli acp`: a scratch dir, no MCP servers, req.System plus
// the guard on the first send, every ask refused.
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

// SweepCompletions retries ledgered completion cleanups (Complete runs it
// on every call too).
func (p *Provider) SweepCompletions(ctx context.Context) { p.engine().SweepCompletions(ctx) }

// CompleteFootprint: kiro-cli keeps each completion's session (no delete
// it documents), and its default policy runs reads without asking.
func (p *Provider) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{
		LeavesSession: true,
		Cleanup:       "",
		UnaskedTools:  []string{"read"},
		Note:          "Unverified: kiro-cli wasn't available to test, and it keeps a session for every completion.",
	}
}
