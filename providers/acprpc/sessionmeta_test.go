package acprpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// forkerConfig drives the forker profile the way agycli drives agy: the
// persona in the opening request's _meta (the fake's own namespace standing
// in for agy's "antigravity"), session/fork for Fork+Resume, and the
// prompt result's cache halves read.
func forkerConfig() Config {
	return Config{
		TrustModes:           map[provider.Trust]string{provider.TrustFull: "auto", provider.TrustLimited: "approve", provider.TrustReadOnly: "approve"},
		SendModeAtSessionNew: true,
		ModelConfigOptionID:  "model",
		SystemPrompt: SystemPromptStrategy{
			Mode: SystemPromptSessionMeta,
			Meta: func(text string) any {
				return map[string]any{"fake": map[string]any{"systemPrompt": map[string]any{"append": text}}}
			},
		},
		ToolIdentity:     ToolIdentity{Mode: ToolIdentityKindBased},
		Fork:             true,
		UsageCacheTokens: true,
	}
}

// sentMeta is the `_meta` the fake last received on method ("absent" when
// the params carried none).
func sentMeta(t *testing.T, dir, method string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "meta-"+strings.ReplaceAll(method, "/", "-")))
	if err != nil {
		t.Fatalf("%s never reached the agent: %v", method, err)
	}
	return string(raw)
}

func TestSessionMetaOnNewLoadAndFork(t *testing.T) {
	dir := t.TempDir()
	e := testEngine(t, forkerConfig(), "forker", dir)

	sess := startSession(t, e, provider.StartOptions{SystemPrompt: "persona-one"})
	if got := sentMeta(t, dir, "session/new"); got != `{"fake":{"systemPrompt":{"append":"persona-one"}}}` {
		t.Fatalf("session/new _meta = %s", got)
	}
	if got := turnText(sendTurn(t, sess, "sysprompt")); got != "sysprompt: persona-one" {
		t.Fatalf("persona on new: reply = %q", got)
	}
	// Delivered at session/new, so never prefixed onto a send.
	if got := turnText(sendTurn(t, sess, "reflect x")); got != "reflect x" {
		t.Fatalf("first-send text = %q, want no prefix", got)
	}
	sendTurn(t, sess, "echo alpha")
	ref := sess.Ref()
	_ = sess.Close()

	t.Run("load carries a changed persona", func(t *testing.T) {
		resumed := startSession(t, e, provider.StartOptions{Resume: ref, SystemPrompt: "persona-two"})
		if got := sentMeta(t, dir, "session/load"); got != `{"fake":{"systemPrompt":{"append":"persona-two"}}}` {
			t.Fatalf("session/load _meta = %s", got)
		}
		if got := turnText(sendTurn(t, resumed, "sysprompt")); got != "sysprompt: persona-two" {
			t.Fatalf("persona on load: reply = %q", got)
		}
		_ = resumed.Close()
	})
	t.Run("load without a persona sends no _meta", func(t *testing.T) {
		resumed := startSession(t, e, provider.StartOptions{Resume: ref})
		if got := sentMeta(t, dir, "session/load"); got != "absent" {
			t.Fatalf("session/load _meta = %s, want none", got)
		}
		_ = resumed.Close()
	})
	t.Run("fork carries the persona and leaves the original alone", func(t *testing.T) {
		forked := startSession(t, e, provider.StartOptions{Resume: ref, Fork: true, SystemPrompt: "persona-three"})
		if forked.Ref() == "" || forked.Ref() == ref {
			t.Fatalf("fork ref = %q, want a new one (original %q)", forked.Ref(), ref)
		}
		if got := sentMeta(t, dir, "session/fork"); got != `{"fake":{"systemPrompt":{"append":"persona-three"}}}` {
			t.Fatalf("session/fork _meta = %s", got)
		}
		if got := turnText(sendTurn(t, forked, "sysprompt")); got != "sysprompt: persona-three" {
			t.Fatalf("persona on fork: reply = %q", got)
		}
		sendTurn(t, forked, "echo beta")
		if got := turnText(sendTurn(t, forked, "recall")); got != "earlier you said: alpha, beta" {
			t.Fatalf("fork recall = %q", got)
		}
		_ = forked.Close()

		original := startSession(t, e, provider.StartOptions{Resume: ref})
		if got := turnText(sendTurn(t, original, "recall")); got != "earlier you said: alpha" {
			t.Fatalf("original recall after the fork = %q, want only alpha", got)
		}
	})
}

// Every other strategy sends no _meta on any opening request — goose's,
// kiro's and hermes's params are exactly what they were.
func TestNoSessionMetaUnderOtherStrategies(t *testing.T) {
	for _, tc := range []struct {
		name string
		sp   SystemPromptStrategy
	}{
		{"extension", gooseConfig().SystemPrompt},
		{"first-send prefix", SystemPromptStrategy{}},
		{"none", SystemPromptStrategy{Mode: SystemPromptNone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := gooseConfig()
			cfg.SystemPrompt = tc.sp
			e := testEngine(t, cfg, "goose", dir)
			sess := startSession(t, e, provider.StartOptions{SystemPrompt: "persona"})
			sendTurn(t, sess, "echo alpha")
			ref := sess.Ref()
			_ = sess.Close()
			if got := sentMeta(t, dir, "session/new"); got != "absent" {
				t.Fatalf("session/new _meta = %s, want none", got)
			}
			resumed := startSession(t, e, provider.StartOptions{Resume: ref, SystemPrompt: "persona"})
			_ = resumed.Close()
			if got := sentMeta(t, dir, "session/load"); got != "absent" {
				t.Fatalf("session/load _meta = %s, want none", got)
			}
		})
	}
}

func TestSessionMetaRequiresBuilder(t *testing.T) {
	cfg := forkerConfig()
	cfg.SystemPrompt.Meta = nil
	e := testEngine(t, cfg, "forker", t.TempDir())
	if _, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, SystemPrompt: "p"}); err == nil {
		t.Fatal("Start succeeded with SystemPromptSessionMeta and no Meta builder")
	}
}

func TestForkGates(t *testing.T) {
	t.Run("no knob refuses", func(t *testing.T) {
		cfg := forkerConfig()
		cfg.Fork = false
		e := testEngine(t, cfg, "forker", t.TempDir())
		_, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Resume: "sess_1", Fork: true})
		if !errors.Is(err, provider.ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
	})
	t.Run("unadvertised fork refuses", func(t *testing.T) {
		cfg := gooseConfig()
		cfg.Fork = true
		e := testEngine(t, cfg, "goose", t.TempDir())
		_, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Resume: "sess_1", Fork: true})
		if !errors.Is(err, provider.ErrUnsupported) || !strings.Contains(err.Error(), "sessionCapabilities.fork") {
			t.Fatalf("err = %v, want ErrUnsupported naming the capability", err)
		}
	})
	t.Run("unknown ref is the agent's typed error", func(t *testing.T) {
		e := testEngine(t, forkerConfig(), "forker", t.TempDir())
		_, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Resume: "sess_never", Fork: true})
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32002 || rpcErr.Method != "session/fork" {
			t.Fatalf("err = %v, want an RPCError -32002 from session/fork", err)
		}
	})
}

func TestRPCErrorKeepsText(t *testing.T) {
	e := testEngine(t, gooseConfig(), "goose", t.TempDir())
	_, err := e.Start(context.Background(), provider.StartOptions{Mode: provider.ModeACP, Resume: "sess_never_existed"})
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32603 {
		t.Fatalf("err = %v, want an RPCError carrying the agent's code", err)
	}
	if !strings.HasSuffix(err.Error(), "session/load: Session not found: sess_never_existed") {
		t.Fatalf("err text = %q, want the pre-RPCError wording", err.Error())
	}
}

func TestUsageCacheTokensKnob(t *testing.T) {
	for _, on := range []bool{false, true} {
		cfg := forkerConfig()
		cfg.UsageCacheTokens = on
		e := testEngine(t, cfg, "forker", t.TempDir())
		sess := startSession(t, e, provider.StartOptions{})
		u := turnEnd(t, sendTurn(t, sess, "echo hi")).Usage
		if u == nil || u.InputTokens != 20 || u.OutputTokens != 10 {
			t.Fatalf("knob %v: usage = %+v", on, u)
		}
		wantRead, wantWrite := 0, 0
		if on {
			wantRead, wantWrite = 5, 2
		}
		if u.CacheReadInputTokens != wantRead || u.CacheCreationInputTokens != wantWrite {
			t.Fatalf("knob %v: cache = %d/%d, want %d/%d", on, u.CacheReadInputTokens, u.CacheCreationInputTokens, wantRead, wantWrite)
		}
	}
}
