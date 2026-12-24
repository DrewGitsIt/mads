package provider

import (
	"strings"
	"testing"
)

// fullMatrix returns a valid all-native matrix; overrides adjust rows.
func fullMatrix(overrides map[Behavior]Support) Matrix {
	m := Matrix{}
	for _, b := range Behaviors() {
		m[b] = Native
	}
	for b, s := range overrides {
		m[b] = s
	}
	return m
}

func TestMatrixValidate(t *testing.T) {
	cases := []struct {
		name    string
		m       Matrix
		wantErr string // substring; "" = valid
	}{
		{"all native", fullMatrix(nil), ""},
		{"optional unsupported", fullMatrix(map[Behavior]Support{
			BehaviorBranching: Unsupported, BehaviorCwdReroot: Unsupported,
		}), ""},
		{"pty only", fullMatrix(map[Behavior]Support{BehaviorACP: Unsupported}), ""},
		{"emulated counts as working", fullMatrix(map[Behavior]Support{
			BehaviorACP: Unsupported, BehaviorPTY: Emulated,
		}), ""},
		{"required unsupported", fullMatrix(map[Behavior]Support{
			BehaviorInterrupt: Unsupported,
		}), `required behavior "interrupt"`},
		{"no transport", fullMatrix(map[Behavior]Support{
			BehaviorACP: Unsupported, BehaviorPTY: Unsupported,
		}), "at least one of acp/pty"},
		{"unknown behavior", fullMatrix(map[Behavior]Support{"telepathy": Native}), `unknown behavior "telepathy"`},
		{"invalid support", fullMatrix(map[Behavior]Support{BehaviorResume: "partial"}), `invalid support "partial"`},
		{"compaction without focus", fullMatrix(map[Behavior]Support{BehaviorCompactionFocus: Unsupported}), ""},
		{"focus without compaction", fullMatrix(map[Behavior]Support{
			BehaviorCompaction: Unsupported,
		}), "compaction_focus needs compaction"},
		{"emulated compaction", fullMatrix(map[Behavior]Support{
			BehaviorCompaction: Emulated,
		}), `behavior "compaction" cannot be emulated`},
		{"stable keys without a transcript", fullMatrix(map[Behavior]Support{
			BehaviorTranscript: Unsupported,
		}), "stable_keys needs transcript"},
		{"emulated stable keys", fullMatrix(map[Behavior]Support{BehaviorStableKeys: Emulated}), ""},
		{"stored thinking without keys", fullMatrix(map[Behavior]Support{BehaviorStableKeys: Unsupported}), "stored_thinking needs stable_keys"},
		{"emulated stored thinking", fullMatrix(map[Behavior]Support{BehaviorStoredThinking: Emulated}), `behavior "stored_thinking" cannot be emulated`},
		{"stored tool display without keys", fullMatrix(map[Behavior]Support{BehaviorStableKeys: Unsupported, BehaviorStoredThinking: Unsupported}), "stored_tool_display needs stable_keys"},
		{"emulated stored tool display", fullMatrix(map[Behavior]Support{BehaviorStoredToolDisplay: Emulated}), `behavior "stored_tool_display" cannot be emulated`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.m.Validate()
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("want error containing %q, got %v", c.wantErr, err)
			}
		})
	}

	// A missing row is reported by name, and all problems come at once.
	m := fullMatrix(map[Behavior]Support{BehaviorInterrupt: Unsupported})
	delete(m, BehaviorTranscript)
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), `"transcript" not declared`) ||
		!strings.Contains(err.Error(), `required behavior "interrupt"`) {
		t.Fatalf("want both problems reported together, got %v", err)
	}
}

func TestRequirementLevels(t *testing.T) {
	for b, want := range map[Behavior]Level{
		BehaviorInteractive: LevelRequired,
		BehaviorOneShot:     LevelRequired,
		BehaviorResume:      LevelExpected,
		// The engine falls back to a fresh attempt without it.
		BehaviorOneShotResume: LevelOptional,
		BehaviorBranching:     LevelOptional,
		// A provider without a reviewer is fine: auto_review falls back.
		BehaviorTrustAutoReview: LevelOptional,
		// Most harnesses have no subagents at all.
		BehaviorDelegateLifecycle:  LevelOptional,
		BehaviorDelegateTranscript: LevelOptional,
		BehaviorBackgroundOutput:   LevelOptional,
		BehaviorDelegateSteer:      LevelOptional,
		BehaviorDelegateStop:       LevelOptional,
		// Never emulated: a harness without its own pass just hides Compact.
		BehaviorCompaction:      LevelOptional,
		BehaviorCompactionFocus: LevelOptional,
		BehaviorEffort:          LevelOptional,
		// Conversation plumbing: without it the chat merges by position.
		BehaviorStableKeys:        LevelOptional,
		BehaviorStoredThinking:    LevelOptional,
		BehaviorStoredToolDisplay: LevelOptional,
	} {
		if got := Requirement(b); got != want {
			t.Errorf("Requirement(%s) = %s, want %s", b, got, want)
		}
	}
	if Requirement("telepathy") != "" {
		t.Error("unknown behavior should have no level")
	}
	if n := len(Behaviors()); n != 29 {
		t.Errorf("Behaviors() = %d entries, want 29", n)
	}
}

// TestEffectiveTrust: auto_review on a provider without a working reviewer
// declaration runs as limited — never looser — and every other level, or
// auto_review where the reviewer exists, runs as requested.
func TestEffectiveTrust(t *testing.T) {
	native := fullMatrix(nil)
	emulated := fullMatrix(map[Behavior]Support{BehaviorTrustAutoReview: Emulated})
	none := fullMatrix(map[Behavior]Support{BehaviorTrustAutoReview: Unsupported})
	cases := []struct {
		trust Trust
		m     Matrix
		want  Trust
	}{
		{TrustAutoReview, native, TrustAutoReview},
		{TrustAutoReview, emulated, TrustAutoReview},
		{TrustAutoReview, none, TrustLimited},
		{TrustAutoReview, Matrix{}, TrustLimited}, // no stance is no reviewer
		{TrustAutoReview, nil, TrustLimited},
		{TrustFull, none, TrustFull},
		{TrustLimited, none, TrustLimited},
		{TrustReadOnly, none, TrustReadOnly},
		{"", none, ""},
	}
	for _, c := range cases {
		if got := EffectiveTrust(c.trust, c.m); got != c.want {
			t.Errorf("EffectiveTrust(%q, auto_review=%q) = %q, want %q", c.trust, c.m[BehaviorTrustAutoReview], got, c.want)
		}
	}
}

// TestFullTrustOnly: only a matrix with every restricted level not working
// is full-trust-only; one working level (even emulated) is enough to offer
// a choice.
func TestFullTrustOnly(t *testing.T) {
	restricted := map[Behavior]Support{
		BehaviorTrustLimited: Unsupported, BehaviorTrustReadOnly: Unsupported, BehaviorTrustAutoReview: Unsupported,
	}
	if !FullTrustOnly(fullMatrix(restricted)) {
		t.Error("all three unsupported: want full trust only")
	}
	for _, b := range []Behavior{BehaviorTrustLimited, BehaviorTrustReadOnly, BehaviorTrustAutoReview} {
		m := fullMatrix(restricted)
		m[b] = Emulated
		if FullTrustOnly(m) {
			t.Errorf("%s emulated: want a choice of levels", b)
		}
	}
	if FullTrustOnly(fullMatrix(nil)) {
		t.Error("all native: want a choice of levels")
	}
}
