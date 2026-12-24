package conformance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/codexcli"
	"github.com/drewkidwell/mads/providers/hermescli"
	"github.com/drewkidwell/mads/providers/provider"
)

// The resume probes keep provider.ResumeChecker honest against the real
// CLIs (docs/FOOTPRINT-DESIGN.md, "Can the session still resume?"): in a
// scratch config home and cwd, a planted and an absent session are resumed
// by the real binary, and the store check must agree with what it says.
// Gated: they launch agent CLIs (never against a real config dir).
//
//	MADS_PROBE_CLIS=1 go test ./providers/conformance -run ResumeProbe -v

func needProbe(t *testing.T, bin string) string {
	t.Helper()
	if os.Getenv("MADS_PROBE_CLIS") != "1" {
		t.Skip("set MADS_PROBE_CLIS=1 to launch the real CLIs")
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		t.Skipf("%s not installed", bin)
	}
	return path
}

// probeEnv builds the CLI's environment from scratch: PATH, TMPDIR and a
// throwaway HOME, plus extra (the config-dir variable). Nothing else of the
// process environment is inherited, so no credential (ANTHROPIC_*,
// OPENAI_*, CODEX_*, *_API_KEY, *_TOKEN, ...) can reach the CLI and a probe
// can never run a model on the user's account.
func probeEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + os.TempDir()}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "OPENAI_") ||
			strings.HasSuffix(k, "_API_KEY") || strings.HasSuffix(k, "_TOKEN") {
			t.Fatalf("probe env must not carry %s", k)
		}
		env = append(env, kv)
	}
	return env
}

// syncBuf is a bytes.Buffer safe to read while the child writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// runCLI runs argv in cwd with exactly env (probeEnv), stdin closed, and
// returns the combined output once the process exits or the output satisfies
// answered, whichever is first (the process is then killed: the probe only
// needs the lookup's verdict, never the run after it). A 20 s timeout fails
// the test.
func runCLI(t *testing.T, cwd string, env []string, answered func(string) bool, argv ...string) (string, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin = nil
	out := &syncBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return out.String(), time.Since(start)
		case <-tick.C:
			if answered(out.String()) {
				cancel()
				<-done
				return out.String(), time.Since(start)
			}
		case <-ctx.Done():
			<-done
			t.Fatalf("%v timed out; output: %s", argv, out.String())
		}
	}
}

func TestResumeProbeClaude(t *testing.T) {
	bin := needProbe(t, "claude")
	home, cwd := t.TempDir(), t.TempDir()
	cwd, _ = filepath.EvalSymlinks(cwd)
	// claude names the project dir after the cwd with every non-alphanumeric
	// character turned into "-".
	proj := filepath.Join(home, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(cwd, "-"))
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	planted, absent := "11111111-2222-4333-8444-555555555555", "99999999-8888-4777-8666-555555555555"
	line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": planted, "uuid": "aaaaaaaa-2222-4333-8444-555555555555",
		"parentUuid": nil, "cwd": cwd, "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "user", "content": "hello"}})
	if err := os.WriteFile(filepath.Join(proj, planted+".jsonl"), append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	p := claudecode.New(claudecode.Config{TranscriptDir: filepath.Join(home, "projects")})
	env := probeEnv(t, "CLAUDE_CONFIG_DIR="+home)
	for _, c := range []struct {
		id       string
		want     string
		notFound bool
	}{{planted, provider.ResumeAvailable, false}, {absent, provider.ResumeExpired, true}} {
		st, err := p.CanResume(context.Background(), c.id)
		if err != nil || st.Status != c.want {
			t.Fatalf("CanResume(%s) = %+v, %v; want %s", c.id, st, err, c.want)
		}
		out, d := runCLI(t, cwd, env, func(o string) bool {
			return strings.Contains(o, "No conversation found") || strings.Contains(o, "Not logged in")
		}, bin, "-p", "--resume", c.id, "ping")
		got := strings.Contains(out, "No conversation found")
		t.Logf("claude resume %s: store=%s notFound=%v in %v: %.160q", c.id[:4], st.Status, got, d.Round(time.Millisecond), out)
		if got != c.notFound {
			t.Errorf("store says %s but the CLI's \"No conversation found\" = %v", st.Status, got)
		}
	}
}

func TestResumeProbeCodex(t *testing.T) {
	bin := needProbe(t, "codex")
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home) // the store check reads it; the CLI gets probeEnv's
	planted, absent := "01a15a26-05ee-7b42-86c0-cde049dc2257", "01a15a26-0000-7000-8000-000000000000"
	dir := filepath.Join(home, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := "2026-12-01T00:00:00.000Z"
	meta, _ := json.Marshal(map[string]any{"timestamp": ts, "type": "session_meta", "payload": map[string]any{
		"session_id": planted, "id": planted, "timestamp": ts, "cwd": cwd, "originator": "mads-probe",
		"cli_version": "0.154.0", "source": "exec", "model_provider": "openai"}})
	file := filepath.Join(dir, fmt.Sprintf("rollout-2026-12-01T00-00-00-%s.jsonl", planted))
	if err := os.WriteFile(file, append(meta, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	p := codexcli.New(codexcli.Config{EnvPassthrough: []string{"CODEX_HOME"}})
	env := probeEnv(t, "CODEX_HOME="+home)
	// After the lookup, codex must fail fast and never reach a model: the
	// only provider is a dead local port, with no retries.
	dead := []string{
		"-c", `model_provider="dead"`,
		"-c", `model_providers.dead={name="dead",base_url="http://127.0.0.1:9",wire_api="responses",request_max_retries=0,stream_max_retries=0}`,
		"--sandbox", "read-only",
	}
	for _, c := range []struct {
		id       string
		want     string
		notFound bool
	}{{planted, provider.ResumeAvailable, false}, {absent, provider.ResumeExpired, true}} {
		st, err := p.CanResume(context.Background(), c.id)
		if err != nil || st.Status != c.want {
			t.Fatalf("CanResume(%s) = %+v, %v; want %s", c.id, st, err, c.want)
		}
		argv := append([]string{bin, "exec", "--skip-git-repo-check"}, dead...)
		out, d := runCLI(t, cwd, env, func(o string) bool {
			return strings.Contains(o, "no rollout found") || strings.Contains(o, "session id:")
		}, append(argv, "resume", c.id, "ping")...)
		got := strings.Contains(out, "no rollout found")
		t.Logf("codex resume %s: store=%s notFound=%v in %v: %.200q", c.id[:4], st.Status, got, d.Round(time.Millisecond), out)
		if got != c.notFound {
			t.Errorf("store says %s but the CLI's \"no rollout found\" = %v", st.Status, got)
		}
		if d > 10*time.Second {
			t.Errorf("codex took %v; the probe must fail fast", d)
		}
	}
}

// Hermes: store only. A fresh HERMES_HOME makes hermes install a whole
// runtime, so the binary is never launched; the home holds nothing and
// CanResume must say expired for it.
func TestResumeProbeHermesStoreOnly(t *testing.T) {
	if os.Getenv("MADS_PROBE_CLIS") != "1" {
		t.Skip("set MADS_PROBE_CLIS=1")
	}
	st, err := hermescli.New(hermescli.Config{Home: t.TempDir()}).CanResume(context.Background(), "20260101_000000_abcdef")
	if err != nil || st.Status != provider.ResumeExpired {
		t.Fatalf("empty home: %+v, %v", st, err)
	}
}
