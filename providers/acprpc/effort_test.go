package acprpc

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// The fake's "effort" profile carries the thought_level option under the id
// "fx_effort" — no real agent's — so every test here also proves the engine
// finds the option by category, never by an observed id.

func TestStartAppliesEffortViaThoughtLevelOption(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{Effort: "high"})
	if got := turnText(sendTurn(t, sess, "effort")); got != "effort: high" {
		t.Fatalf("reply = %q, want the level Start set", got)
	}
}

func TestStartWithoutEffortLeavesHarnessDefault(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{})
	if got := turnText(sendTurn(t, sess, "effort")); got != "effort: medium" {
		t.Fatalf("reply = %q, want the agent's own default untouched", got)
	}
}

// A level the agent rejects fails Start loudly, like a bad model — never a
// session silently running at some other level.
func TestStartRejectedEffortFails(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	_, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Effort: "ultra"})
	if err == nil {
		t.Fatal("a level the agent rejects must fail Start")
	}
	if errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v: a rejection is not ErrUnsupported (the agent has the option)", err)
	}
}

// An agent with no thought_level option (goose's fake shape here, hermes-acp
// for real) ignores StartOptions.Effort, per its contract for providers
// without the behavior.
func TestStartIgnoresEffortWithoutThoughtLevelOption(t *testing.T) {
	e := testEngine(t, gooseConfig(), "goose", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{Effort: "high"})
	if got := turnText(sendTurn(t, sess, "echo hi")); got != "you said hi" {
		t.Fatalf("reply = %q", got)
	}
}

// The model is selected before the effort: the values are per model, and
// "off" is only valid on fake-alt. Set in the other order the fake would
// reject it against fake-default's list.
func TestStartSetsModelBeforeEffort(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{Model: "fake-alt", Effort: "off"})
	if got := turnText(sendTurn(t, sess, "effort")); got != "effort: off" {
		t.Fatalf("reply = %q", got)
	}
}

// session/load then the set: a resumed process starts at the agent default
// (the fake keeps no effort across processes), so the level seen proves the
// set rode the load path too.
func TestResumeAppliesEffort(t *testing.T) {
	dir := t.TempDir()
	e := testEngine(t, gooseConfig(), "effort", dir)
	sess := startSession(t, e, provider.StartOptions{})
	sendTurn(t, sess, "echo alpha")
	ref := sess.Ref()
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	resumed := startSession(t, e, provider.StartOptions{Resume: ref, Effort: "low"})
	if got := turnText(sendTurn(t, resumed, "effort")); got != "effort: low" {
		t.Fatalf("reply = %q", got)
	}
}

func TestSetEffortLive(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{})
	setter, ok := sess.(provider.EffortSetter)
	if !ok {
		t.Fatalf("%T does not implement provider.EffortSetter", sess)
	}
	ctx := context.Background()
	if err := setter.SetEffort(ctx, "low"); err != nil {
		t.Fatalf("SetEffort: %v", err)
	}
	if got := turnText(sendTurn(t, sess, "effort")); got != "effort: low" {
		t.Fatalf("reply = %q, want the live change", got)
	}
	if err := setter.SetEffort(ctx, "ultra"); err == nil || errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("SetEffort(rejected) = %v, want the agent's rejection", err)
	}
	// "Back to the default" has no ACP spelling: the runner's restart path
	// (which omits the set) is what restores it.
	if err := setter.SetEffort(ctx, ""); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("SetEffort(\"\") = %v, want ErrUnsupported", err)
	}
	if got := turnText(sendTurn(t, sess, "effort")); got != "effort: low" {
		t.Fatalf("reply = %q, failed sets must leave the level alone", got)
	}
}

// After a model change the agent's set_config_option answer carries the
// new model's effort list; the engine adopts it, so the option is still
// found (and the agent, not the engine, judges the value).
func TestSetEffortAfterModelChangeUsesUpdatedOptions(t *testing.T) {
	e := testEngine(t, gooseConfig(), "effort", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{Model: "fake-alt"})
	ss := sess.(*streamSession)
	ss.mu.Lock()
	opt := thoughtLevelOption(ss.configOptions)
	ss.mu.Unlock()
	if opt == nil || len(opt.Options) != 1 || opt.Options[0].Value != "off" {
		t.Fatalf("retained thought_level option = %+v, want fake-alt's off-only list", opt)
	}
	if err := ss.SetEffort(context.Background(), "high"); err == nil {
		t.Fatal("fake-alt offers no high; the agent's rejection must surface")
	}
}

func TestSetEffortWithoutThoughtLevelOptionIsUnsupported(t *testing.T) {
	e := testEngine(t, gooseConfig(), "goose", t.TempDir())
	sess := startSession(t, e, provider.StartOptions{})
	err := sess.(provider.EffortSetter).SetEffort(context.Background(), "high")
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestDiscoverModelsAttachesEffortsToCurrentModel(t *testing.T) {
	for _, tc := range []struct {
		profile, defaultID string
		modelOptionID      string
	}{
		{"effort", "fake-default", "model"},
		{"effort-selector", "sel-b", ""},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			cfg := gooseConfig()
			cfg.ModelConfigOptionID = tc.modelOptionID
			models, err := testEngine(t, cfg, tc.profile, t.TempDir()).DiscoverModels(context.Background())
			if err != nil {
				t.Fatalf("DiscoverModels: %v", err)
			}
			want := []provider.Effort{
				{ID: "low", Description: "lighter reasoning"},
				{ID: "medium"},
				{ID: "high", Description: "deeper reasoning"},
			}
			for _, m := range models {
				if m.ID == tc.defaultID {
					if !reflect.DeepEqual(m.Efforts, want) || m.DefaultEffort != "medium" {
						t.Fatalf("%s: efforts = %+v default %q, want %+v default medium", m.ID, m.Efforts, m.DefaultEffort, want)
					}
					continue
				}
				// Only the probed model's list is known; the others' may differ.
				if m.Efforts != nil || m.DefaultEffort != "" {
					t.Fatalf("%s: efforts = %+v, want none (not the model the probe ran)", m.ID, m.Efforts)
				}
			}
		})
	}
}

// goose's "no effort knob for this model" is a one-value select, "off"
// (goose-acp-compact.jsonl): no choice, so no Efforts.
func TestAttachEffortsSingleValueIsNoChoice(t *testing.T) {
	models := []provider.Model{{ID: "qwen", Default: true}}
	attachEfforts(models, []configOption{{
		ID: "thinking_effort", Category: thoughtLevelCategory, CurrentValue: "off",
		Options: []configOptionChoice{{Value: "off", Name: "off"}},
	}})
	if models[0].Efforts != nil || models[0].DefaultEffort != "" {
		t.Fatalf("model = %+v, want no efforts", models[0])
	}
}

// hermes-acp answers every set_config_option with `configOptions: []`
// (acp_adapter/server.py:1093); that must not wipe what session/new gave.
func TestAdoptConfigOptionsKeepsListOnEmptyAnswer(t *testing.T) {
	s := &streamSession{configOptions: []configOption{{ID: "x", Category: thoughtLevelCategory}}}
	s.adoptConfigOptions(rpcMessage{Result: []byte(`{"configOptions":[]}`)})
	s.adoptConfigOptions(rpcMessage{Result: []byte(`{}`)})
	if len(s.configOptions) != 1 {
		t.Fatalf("configOptions = %+v, want the session/new list kept", s.configOptions)
	}
	s.adoptConfigOptions(rpcMessage{Result: []byte(`{"configOptions":[{"id":"y","category":"thought_level"}]}`)})
	if len(s.configOptions) != 1 || s.configOptions[0].ID != "y" {
		t.Fatalf("configOptions = %+v, want the agent's updated list", s.configOptions)
	}
}
