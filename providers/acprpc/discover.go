package acprpc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/drewkidwell/mads/providers/provider"
)

// DiscoverModels probes the agent for its selectable models — the engine
// helper any binding's ModelDiscoverer delegates to: spawn, initialize,
// session/new in a throwaway temp dir, read the ModelConfigOptionID
// configOption's options and currentValue (→ Default) off the session
// result, then Close (which already makes the best-effort, capability-gated
// session/close call). No LLM call is involved.
func (e *Engine) DiscoverModels(ctx context.Context) ([]provider.Model, error) {
	tmp, err := os.MkdirTemp("", "mads-acprpc-discover-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// ANY Start failure — missing binary, exec failure, initialize failure —
	// is the "expected runtime condition" class provider.ErrDiscoveryUnavailable
	// marks (the kirocli Models precedent), never masked by a static fallback.
	//
	// The probe always owns its process tree, whatever the binding says: it
	// runs unasked, at boot and on a timer, so nothing it starts may outlive
	// it. A real session may leave the agent's background work running; a
	// probe that times out against the wrong binary must not (a goose
	// desktop launcher answering `goose acp` left its GUI and `goose serve`
	// children as ppid-1 orphans every retry).
	probe := *e
	probe.cfg.OwnProcessTree = true
	// A session/new that fails or times out after the agent persisted the
	// session leaves it with no id to delete (goose wrote the row ~20 ms
	// in, then hung on an unreachable ollama past the router's 20 s
	// discovery deadline). The scratch dir is this probe's alone, so the
	// sessions the agent lists in it are exactly what it left.
	initialized := false
	probe.onInit = func(*streamSession) { initialized = true }
	sess, err := probe.Start(ctx, provider.StartOptions{Mode: provider.ModeACP, Cwd: tmp, Trust: provider.TrustFull})
	if err != nil {
		if initialized && !probe.cfg.Complete.Cleanup.UnpromptedLeavesNothing {
			if cerr := probe.cleanupByCwd(tmp); cerr != nil && !errors.Is(cerr, errCleanupUnavailable) {
				log.Printf("acprpc: %s: model discovery's session in %s not cleaned up: %v", e.cfg.Bin, tmp, cerr)
			}
		}
		return nil, fmt.Errorf("%s acp model discovery: %w: %w", e.cfg.Bin, err, provider.ErrDiscoveryUnavailable)
	}
	ss, ok := sess.(*streamSession)
	if !ok {
		_ = sess.Close()
		return nil, fmt.Errorf("%s acp model discovery: unexpected session type %T", e.cfg.Bin, sess)
	}
	// Delete before close: the probe's session is an artifact of asking a
	// question, not something the user started, and session/close alone
	// leaves it persisted. A binding whose agent deletes only through a
	// CLI after it exits (Complete.Cleanup.Command: agy, hermes) gets that
	// after the close instead, as does a delete that failed in-process.
	defer func() {
		ref := ss.Ref()
		var derr error
		if probe.cfg.Complete.Cleanup.Command == nil {
			derr = ss.discard()
		}
		_ = ss.Close()
		cleanup := probe.cfg.Complete.Cleanup
		if (cleanup.Command != nil && !cleanup.UnpromptedLeavesNothing) || (derr != nil && !errors.Is(derr, errCleanupUnavailable)) {
			derr = probe.cleanup(ref)
		}
		if derr != nil && !errors.Is(derr, errCleanupUnavailable) {
			log.Printf("acprpc: %s: model discovery's session %s not cleaned up: %v", e.cfg.Bin, ref, derr)
		}
	}()
	ss.mu.Lock()
	options := ss.configOptions
	selector := ss.models
	ss.mu.Unlock()

	// ACP's own selector wins where an agent ships both. It is the
	// standards-track surface, it is the finer-grained of the two (codex:
	// 15 entries against the configOption's 3), and it is the only one that
	// can name the live selection — so Default is honest here and
	// approximate at best from a configOption whose currentValue has been
	// flattened. modelSetter resolves the setter in the same order, which
	// is what keeps a discovered id selectable.
	if selector != nil && len(selector.AvailableModels) > 0 {
		models := make([]provider.Model, 0, len(selector.AvailableModels))
		for _, m := range selector.AvailableModels {
			name := m.Name
			if name == "" {
				name = m.ModelID
			}
			models = append(models, provider.Model{
				ID:      m.ModelID,
				Name:    name,
				Default: m.ModelID == selector.CurrentModelID,
			})
		}
		attachEfforts(models, options)
		return models, nil
	}

	if e.cfg.ModelConfigOptionID != "" {
		for _, opt := range options {
			if opt.ID != e.cfg.ModelConfigOptionID {
				continue
			}
			models := make([]provider.Model, 0, len(opt.Options))
			for _, c := range opt.Options {
				models = append(models, provider.Model{ID: c.Value, Name: c.Name, Default: c.Value == opt.CurrentValue})
			}
			attachEfforts(models, options)
			return models, nil
		}
	}

	// Neither surface is present. That is a different fact from "offered an
	// empty list", and the caller must be able to tell them apart: an empty
	// list renders as a legitimately model-less agent, whereas this is the
	// engine being unable to ask. Returning nil, nil here is what made
	// hermes — 70 models, no configOptions — look model-less.
	if selector == nil && !hasOption(options, e.cfg.ModelConfigOptionID) {
		return nil, fmt.Errorf("%s exposes no model surface (neither session/new models nor a %q configOption): %w",
			e.cfg.Bin, e.cfg.ModelConfigOptionID, provider.ErrUnsupported)
	}
	// A surface exists and is genuinely empty: the agent conformed and
	// offered nothing.
	return nil, nil
}

func hasOption(options []configOption, id string) bool {
	if id == "" {
		return false
	}
	for _, o := range options {
		if o.ID == id {
			return true
		}
	}
	return false
}

// attachEfforts puts the session's thought_level values on the Default
// model only. ACP reports one effort select, for the model the probe
// session is running; the values are per model (claude-agent-acp
// "Available effort levels for this model", goose's "off"-only list for an
// ollama model against its harness-advertised list for others), so copying
// them onto every model would invent levels for models that may not take
// them. Fewer than two values is no choice at all — goose's "off" alone is
// its "no effort knob for this model" (response_builder.rs:353-358) — and
// lists nothing. Values keep the agent's names and wire order;
// currentValue on a fresh session is the harness default.
func attachEfforts(models []provider.Model, options []configOption) {
	opt := thoughtLevelOption(options)
	if opt == nil || len(opt.Options) < 2 {
		return
	}
	for i := range models {
		if !models[i].Default {
			continue
		}
		efforts := make([]provider.Effort, 0, len(opt.Options))
		for _, c := range opt.Options {
			efforts = append(efforts, provider.Effort{ID: c.Value, Description: c.Description})
		}
		models[i].Efforts = efforts
		models[i].DefaultEffort = opt.CurrentValue
	}
}
