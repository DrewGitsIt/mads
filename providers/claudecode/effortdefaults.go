package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

var _ provider.EffortDefaulter = (*Provider)(nil)

// effortProbeConcurrency caps the get_settings processes alive at once.
// Measured on 2.1.332 with 16 models: 4 → 5.6s wall, 6 → 2.9s, 8 → 2.5s;
// past 6 the extra node boots buy little.
const effortProbeConcurrency = 6

// effortProbeTimeout bounds one get_settings process. A probe answers in
// 0.5–1.4s; one that has not answered by now never will.
const effortProbeTimeout = 15 * time.Second

const effortRequestID = "mads-effort"

// settingsResponse is the part of get_settings' payload read here. Applied
// is what the process will actually run with: the model's own default as
// served by Anthropic, overridden by the user's settings and environment
// (effortLevel, CLAUDE_CODE_EFFORT_LEVEL). Effort is null for a model that
// takes none (Haiku 4.5).
type settingsResponse struct {
	Applied struct {
		Model  string  `json:"model"`
		Effort *string `json:"effort"`
	} `json:"applied"`
}

// EffortDefaults asks claude which effort level each model runs at when
// mads passes no --effort. The answer is not a property of the binary:
// Anthropic serves per-model defaults and changes them without a release
// (2.1.332: the aliases and the 5.6 family medium, most concrete 4.x/5.x
// ids high, claude-opus-4-7 xhigh), and the user's own effortLevel setting
// overrides them — so it is asked, per model, rather than pinned.
//
// One short-lived process per model, launched with --model <id>, asked
// get_settings: no prompt, no tokens, no transcript. Reusing one process
// with set_model is not reliable (a set_model answered before the switch
// lands reports the old model's default) and is slower serially.
// Processes run at most effortProbeConcurrency at a time. Models with no
// effort levels are skipped; a model whose probe fails is left out of the
// answer. An error is returned only when every probe failed.
func (p *Provider) EffortDefaults(ctx context.Context, models []provider.Model) (map[string]string, error) {
	if len(p.cfg.Models) > 0 {
		// A pinned list carries its own defaults; it must not spawn.
		return map[string]string{}, nil
	}
	var ids []string
	for _, m := range models {
		if len(m.Efforts) > 0 {
			ids = append(ids, m.ID)
		}
	}
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		failures int
		firstErr error
	)
	sem := make(chan struct{}, effortProbeConcurrency)
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				failures++
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			level, err := p.effortDefault(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				failures++
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", id, err)
				}
			case level != "":
				out[id] = level
			}
		}(id)
	}
	wg.Wait()
	if failures == len(ids) {
		if !errors.Is(firstErr, provider.ErrDiscoveryUnavailable) {
			firstErr = fmt.Errorf("%w: %w", firstErr, provider.ErrDiscoveryUnavailable)
		}
		return nil, fmt.Errorf("claude effort defaults: all %d probes failed: %w", len(ids), firstErr)
	}
	return out, nil
}

// effortDefault is one model's probe; "" means the model has no default
// effort (applied.effort null).
func (p *Provider) effortDefault(ctx context.Context, model string) (string, error) {
	raw, err := p.controlProbe(ctx, effortProbeTimeout, []string{"--model", model}, effortRequestID, "get_settings")
	if err != nil {
		return "", err
	}
	var resp settingsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("get_settings: %w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	if resp.Applied.Effort == nil {
		return "", nil
	}
	return *resp.Applied.Effort, nil
}
