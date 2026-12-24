package agycli

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// completeConfig is agy's complete mode (acprpc.Engine.Complete), from the
// Fast Model research (2026-12-23, /tmp/fm-research-agy-hermes/): with the
// engine's guard text every guarded run answered valid JSON with no tool
// call in ~4–6 s.
//
//   - Mode "default": agy's most-asking mode — it asks before every edit
//     and command (mac-trust-default-allow.jsonl), and the engine refuses
//     each ask.
//   - UnaskedClasses read, search: default never asks before workspace
//     reads or search_web (mac-default-search-web.jsonl: the call arrives
//     already in_progress), so one stops the completion at announcement.
//   - Cleanup: `agy conversations clean --yes <id>`, run after the agent
//     exits (a clean while agy acp still holds the conversation doesn't
//     take — the research's open_clean.py), with only the id this call's
//     session/new returned; an id already gone exits 1 "not found", which
//     counts as cleaned. agy advertises no sessionCapabilities.delete.
//     This is the only agy subcommand mads runs besides `agy acp` and
//     `agy login`, and it touches nothing but that one conversation —
//     never ~/.gemini/antigravity-cli/ directly (package doc,
//     Compliance).
func (p *Provider) completeConfig() acprpc.CompleteConfig {
	bin := p.bin()
	return acprpc.CompleteConfig{
		Mode:           "default",
		SpawnArgs:      []string{"acp"},
		UnaskedClasses: []string{"read", "search"},
		Cleanup: acprpc.CompleteCleanup{
			Command: func(id string) []string { return []string{bin, "conversations", "clean", "--yes", id} },
			Gone:    func(out string) bool { return strings.Contains(strings.ToLower(out), "not found") },
		},
		LedgerPath: p.ledgerPath(),
	}
}

func (p *Provider) ledgerPath() string {
	if p.cfg.StateDir != "" {
		return acprpc.LedgerPathIn(p.cfg.StateDir)
	}
	return acprpc.DefaultLedgerPath(Name)
}

// Complete implements provider.Completer through the engine's complete
// mode: a scratch-dir agy acp in default mode, req.System plus the guard
// via _meta.antigravity.systemPrompt.append, every ask refused, req.Model
// through session/set_model (the models selector's ids,
// "gemini-4-hydrogen-low"), and the conversation cleaned afterwards.
func (p *Provider) Complete(ctx context.Context, req provider.CompleteRequest) (provider.CompleteResult, error) {
	res, err := p.engine().Complete(ctx, req)
	if err != nil {
		return provider.CompleteResult{}, typed(err, accountKey(p.spawnEnv(nil)))
	}
	if rle := quotaReached(res.Text); rle != nil {
		return provider.CompleteResult{}, rle
	}
	return res, nil
}

// quotaPattern is agy's reply when the account's model quota is spent: it
// arrives as an ordinary agent message with zero usage, not an error — "⚠
// Individual quota reached. Please upgrade your subscription to increase
// your limits. Resets in 159h4m8s." (agy 1.6.3, 2026-12-23, Fast Model eval
// /tmp/fmeval/raw.jsonl). The duration is Go's own format.
var (
	quotaPattern   = regexp.MustCompile(`(?i)\bquota reached\b`)
	resetPattern   = regexp.MustCompile(`(?i)\bresets in ([0-9]+[0-9hms.]*)`)
	upgradePattern = regexp.MustCompile(`(?i)\bupgrade your subscription\b`)
)

// quotaReached returns the rate-limit error for a reply that is agy's
// quota notice, so the fastmodel layer stops and waits instead of retrying
// it as unusable output — or worse, a text job (a commit draft) taking the
// notice as its answer. Nil for any other reply.
func quotaReached(text string) *provider.RateLimitError {
	t := strings.TrimSpace(text)
	if t == "" || len(t) > 400 {
		return nil
	}
	// agy's notice shape, not any mention: "quota reached" plus its reset
	// time or its upgrade line, so a commit message about quotas passes.
	if !quotaPattern.MatchString(t) || !(resetPattern.MatchString(t) || upgradePattern.MatchString(t)) {
		return nil
	}
	rle := &provider.RateLimitError{Message: t}
	if m := resetPattern.FindStringSubmatch(t); m != nil {
		if d, err := time.ParseDuration(strings.TrimSuffix(m[1], ".")); err == nil {
			rle.RetryAfter = d
		}
	}
	return rle
}

// SweepCompletions retries the cleanup of completion conversations an
// earlier call or a crashed process left (the ledger), for a caller to
// run when the provider starts; Complete runs it on every call too.
func (p *Provider) SweepCompletions(ctx context.Context) { p.engine().SweepCompletions(ctx) }

// CompleteFootprint: the conversation is removed after each call; agy's
// default mode runs reads and web search without asking, which stop the
// call when they start.
func (p *Provider) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{
		LeavesSession: false,
		Cleanup:       "agy conversations clean",
		UnaskedTools:  []string{"read", "search"},
	}
}
