package claudecode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

func effortProvider(t *testing.T, efforts string, extraEnv ...string) *Provider {
	t.Helper()
	p := testProvider(t)
	p.cfg.Env = append(p.cfg.Env, "MADS_FAKE_CLAUDE_EFFORTS="+efforts)
	p.cfg.Env = append(p.cfg.Env, extraEnv...)
	return p
}

func withEfforts(ids ...string) []provider.Model {
	var out []provider.Model
	for _, id := range ids {
		out = append(out, provider.Model{ID: id, Efforts: []provider.Effort{{ID: "low"}, {ID: "medium"}, {ID: "high"}}})
	}
	return out
}

// Each model is asked in its own process launched with --model, so each
// gets its own answer; a model with no effort levels is never probed, and
// one whose answer is null has no default.
func TestEffortDefaultsPerModel(t *testing.T) {
	p := effortProvider(t, "opus=medium,claude-opus-4-7=xhigh,claude-sonnet-4-6=high,odd=null,haiku=!fail")
	models := append(withEfforts("opus", "claude-opus-4-7", "claude-sonnet-4-6", "odd"),
		// No effort levels: must not be spawned — "!fail" would count it as
		// a failure, and its absence from the answer is the point.
		provider.Model{ID: "haiku"})
	got, err := p.EffortDefaults(context.Background(), models)
	if err != nil {
		t.Fatalf("EffortDefaults: %v", err)
	}
	want := map[string]string{"opus": "medium", "claude-opus-4-7": "xhigh", "claude-sonnet-4-6": "high"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("EffortDefaults = %v, want %v", got, want)
	}
}

// One model whose probe fails is skipped; the rest still answer.
func TestEffortDefaultsSkipsFailedModel(t *testing.T) {
	p := effortProvider(t, "good=high,bad=!fail")
	got, err := p.EffortDefaults(context.Background(), withEfforts("good", "bad"))
	if err != nil {
		t.Fatalf("EffortDefaults: %v (one failed probe is not an error)", err)
	}
	if !reflect.DeepEqual(got, map[string]string{"good": "high"}) {
		t.Errorf("EffortDefaults = %v", got)
	}
}

// Every probe failing is an error, so the catalog backs off instead of
// treating "learned nothing" as a fresh answer.
func TestEffortDefaultsAllFailed(t *testing.T) {
	p := effortProvider(t, "a=!fail,b=!fail")
	if _, err := p.EffortDefaults(context.Background(), withEfforts("a", "b")); !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("err = %v, want ErrDiscoveryUnavailable", err)
	}
	q := New(Config{Bin: filepath.Join(t.TempDir(), "does-not-exist")})
	if _, err := q.EffortDefaults(context.Background(), withEfforts("a")); !errors.Is(err, provider.ErrDiscoveryUnavailable) {
		t.Fatalf("missing binary: err = %v, want ErrDiscoveryUnavailable", err)
	}
}

// No more than effortProbeConcurrency processes are alive at once.
func TestEffortDefaultsConcurrencyCap(t *testing.T) {
	dir := t.TempDir()
	p := effortProvider(t, "", "MADS_FAKE_CLAUDE_PROBE_DIR="+dir)
	var ids []string
	for i := 0; i < 14; i++ {
		ids = append(ids, fmt.Sprintf("m%d", i))
	}
	got, err := p.EffortDefaults(context.Background(), withEfforts(ids...))
	if err != nil || len(got) != len(ids) {
		t.Fatalf("EffortDefaults = %v, %v", got, err)
	}
	maxes, _ := filepath.Glob(filepath.Join(dir, "max-*"))
	if len(maxes) != len(ids) {
		t.Fatalf("%d probes recorded, want %d", len(maxes), len(ids))
	}
	peak := 0
	for _, f := range maxes {
		raw, _ := os.ReadFile(f)
		n, _ := strconv.Atoi(string(raw))
		peak = max(peak, n)
	}
	if peak > effortProbeConcurrency {
		t.Errorf("peak concurrent probes = %d, want <= %d", peak, effortProbeConcurrency)
	}
	if peak < 2 {
		t.Errorf("peak concurrent probes = %d; probes are not running in parallel", peak)
	}
}

// A pinned Config.Models must not spawn anything.
func TestEffortDefaultsPinnedSkipsProbe(t *testing.T) {
	p := New(Config{Bin: filepath.Join(t.TempDir(), "does-not-exist"), Models: withEfforts("x")})
	got, err := p.EffortDefaults(context.Background(), withEfforts("x"))
	if err != nil || len(got) != 0 {
		t.Fatalf("EffortDefaults = %v, %v; want empty, nil", got, err)
	}
}
