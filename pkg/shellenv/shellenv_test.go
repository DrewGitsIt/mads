package shellenv

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeEnv is a process environment the test owns, so Apply never touches
// the real one.
type fakeEnv map[string]string

func (e fakeEnv) get(k string) string { return e[k] }
func (e fakeEnv) set(k, v string) error {
	e[k] = v
	return nil
}

// fakeShell writes an executable standing in for the user's login shell:
// it prints rc-file noise, then runs the capture script (its last argument)
// under /bin/sh with the given environment, exactly as `$SHELL -i -l -c
// script` would. Each run appends a line to the returned counter file.
func fakeShell(t *testing.T, env string, extra string) (shell, runs string) {
	t.Helper()
	dir := t.TempDir()
	runs = filepath.Join(dir, "runs")
	shell = filepath.Join(dir, "fakesh")
	script := "#!/bin/sh\n" +
		"echo run >> " + runs + "\n" +
		"echo 'Welcome back! (rc noise)'\n" +
		extra + "\n" +
		"for last; do :; done\n" +
		"exec env -i " + env + " /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return shell, runs
}

func runCount(t *testing.T, runs string) int {
	t.Helper()
	data, err := os.ReadFile(runs)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "run")
}

func opts(t *testing.T, shell string, env fakeEnv, madsHome string) Options {
	t.Helper()
	return Options{MadsHome: madsHome, Shell: shell, Timeout: 5 * time.Second, Getenv: env.get, Setenv: env.set}
}

func TestApplyMergesPATHAndAdoptsOnlyHarnessHomes(t *testing.T) {
	shell, _ := fakeShell(t, "PATH=/home/u/.local/bin:/usr/bin CODEX_HOME=/home/u/codex AWS_SECRET_ACCESS_KEY=leak", "")
	env := fakeEnv{"PATH": "/usr/bin:/bin", "HOME": t.TempDir()}

	res := Apply(context.Background(), opts(t, shell, env, t.TempDir()))

	if res.Source != SourceCaptured {
		t.Fatalf("Source = %s (%v); want captured", res.Source, res.Err)
	}
	if got, want := env["PATH"], "/home/u/.local/bin:/usr/bin:/bin"; got != want {
		t.Errorf("PATH = %q; want shell dirs first, then the process's extras: %q", got, want)
	}
	if !slices.Equal(res.AddedPATH, []string{"/home/u/.local/bin"}) {
		t.Errorf("AddedPATH = %v", res.AddedPATH)
	}
	if env["CODEX_HOME"] != "/home/u/codex" || !slices.Contains(res.Adopted, "CODEX_HOME") {
		t.Errorf("CODEX_HOME = %q, Adopted = %v; want adopted from the shell", env["CODEX_HOME"], res.Adopted)
	}
	if _, ok := env["AWS_SECRET_ACCESS_KEY"]; ok {
		t.Error("a variable outside the allowlist was adopted")
	}
}

func TestApplyKeepsAnExplicitProcessValue(t *testing.T) {
	shell, _ := fakeShell(t, "PATH=/usr/bin CODEX_HOME=/from/shell", "")
	env := fakeEnv{"PATH": "/usr/bin", "HOME": t.TempDir(), "CODEX_HOME": "/explicit"}

	res := Apply(context.Background(), opts(t, shell, env, ""))

	if env["CODEX_HOME"] != "/explicit" || slices.Contains(res.Adopted, "CODEX_HOME") {
		t.Errorf("CODEX_HOME = %q, Adopted = %v; the process's own value must win", env["CODEX_HOME"], res.Adopted)
	}
}

func TestApplyUsesCacheUntilAnRCFileChanges(t *testing.T) {
	shell, runs := fakeShell(t, "PATH=/shell/bin:/usr/bin", "")
	home, madsHome := t.TempDir(), t.TempDir()
	rc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(rc, []byte("export X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	first := Apply(context.Background(), opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome))
	second := Apply(context.Background(), opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome))
	if first.Source != SourceCaptured || second.Source != SourceCache || runCount(t, runs) != 1 {
		t.Fatalf("sources %s, %s with %d shell runs; want captured then cache, one run", first.Source, second.Source, runCount(t, runs))
	}

	later := time.Now().Add(time.Minute)
	if err := os.WriteFile(rc, []byte("export X=2\nexport PATH=$PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(rc, later, later); err != nil {
		t.Fatal(err)
	}
	third := Apply(context.Background(), opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome))
	if third.Source != SourceCaptured || runCount(t, runs) != 2 {
		t.Errorf("after editing .zshrc: Source = %s, runs = %d; want a fresh capture", third.Source, runCount(t, runs))
	}
}

func TestApplyRecapturesAStaleCache(t *testing.T) {
	shell, runs := fakeShell(t, "PATH=/shell/bin", "")
	home, madsHome := t.TempDir(), t.TempDir()
	now := time.Now()
	o := opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome)
	o.Now = func() time.Time { return now }
	Apply(context.Background(), o)

	o.Getenv = fakeEnv{"PATH": "/usr/bin", "HOME": home}.get
	o.Now = func() time.Time { return now.Add(25 * time.Hour) }
	if res := Apply(context.Background(), o); res.Source != SourceCaptured || runCount(t, runs) != 2 {
		t.Errorf("a day-old cache: Source = %s, runs = %d; want a fresh capture", res.Source, runCount(t, runs))
	}
}

func TestApplyTimesOutAndLeavesEnvAlone(t *testing.T) {
	// The shell backgrounds a grandchild and hangs: the whole process group
	// must die at the timeout, not just the shell.
	shell, _ := fakeShell(t, "PATH=/shell/bin", "sleep 30 & sleep 30")
	env := fakeEnv{"PATH": "/usr/bin", "HOME": t.TempDir()}
	o := opts(t, shell, env, t.TempDir())
	o.Timeout = 300 * time.Millisecond

	start := time.Now()
	res := Apply(context.Background(), o)

	if res.Source != SourceFailed || !strings.Contains(res.Err.Error(), "timed out") {
		t.Fatalf("Source = %s, Err = %v; want failed with a timeout", res.Source, res.Err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Apply took %s; the timeout must kill the group, not wait for its children", elapsed)
	}
	if env["PATH"] != "/usr/bin" {
		t.Errorf("PATH = %q after a failed capture; want it unchanged", env["PATH"])
	}
	if !strings.Contains(res.Summary(), "using mads's own PATH") {
		t.Errorf("Summary = %q", res.Summary())
	}
}

func TestApplyToleratesAFailingRCAfterACompleteBlock(t *testing.T) {
	dir := t.TempDir()
	shell := filepath.Join(dir, "fakesh")
	script := "#!/bin/sh\nfor last; do :; done\nenv -i PATH=/shell/bin /bin/sh -c \"$last\"\nexit 1\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := fakeEnv{"PATH": "/usr/bin", "HOME": t.TempDir()}
	if res := Apply(context.Background(), opts(t, shell, env, "")); res.Source != SourceCaptured {
		t.Errorf("Source = %s (%v); a non-zero exit after the env block must still count", res.Source, res.Err)
	}
}

func TestApplySkipsHermeticRunsWithoutRunningTheShell(t *testing.T) {
	shell, runs := fakeShell(t, "PATH=/shell/bin", "")
	for name, env := range map[string]fakeEnv{
		"agent bin dir": {"PATH": "/usr/bin", "MADS_AGENT_BIN_DIR": "/stand-ins"},
		"disabled":      {"PATH": "/usr/bin", EnvDisable: "off"},
	} {
		res := Apply(context.Background(), opts(t, shell, env, t.TempDir()))
		if res.Source != SourceSkipped || env["PATH"] != "/usr/bin" {
			t.Errorf("%s: Source = %s, PATH = %q; want skipped and untouched", name, res.Source, env["PATH"])
		}
	}
	if n := runCount(t, runs); n != 0 {
		t.Errorf("the shell ran %d times; a skipped Apply must never run it", n)
	}
}

func TestParseEnvBlockIgnoresNoiseAndContinuationLines(t *testing.T) {
	out := "PATH=/noise/before\n" + beginMarker + "\nPATH=/a:/b\nMULTI=line one\nCODEX_HOME=spoof?\n  continuation=x\n" +
		"CODEX_HOME=/real\n" + endMarker + "\nPATH=/noise/after\n"
	env, ok := parseEnvBlock([]byte(out))
	if !ok {
		t.Fatal("no block found")
	}
	if env["PATH"] != "/a:/b" {
		t.Errorf("PATH = %q; want only the fenced value", env["PATH"])
	}
	if _, ok := env["  continuation"]; ok {
		t.Error("a continuation line parsed as a variable")
	}
	if _, ok := parseEnvBlock([]byte(beginMarker + "\nPATH=/a\n")); ok {
		t.Error("an unterminated block counted as complete")
	}
}

func TestMergePATH(t *testing.T) {
	merged, added := MergePATH("/s1::relative:/shared:/s1", "/shared:/p1:")
	if merged != "/s1:/shared:/p1" {
		t.Errorf("merged = %q", merged)
	}
	if !slices.Equal(added, []string{"/s1"}) {
		t.Errorf("added = %v", added)
	}
}

func TestCaptureRealShell(t *testing.T) {
	// The real /bin/sh in login+interactive mode: proves the flags and the
	// script work outside a fake. HOME points at an empty dir so no user rc
	// file runs.
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ENV", "")
	path, _, err := Capture(context.Background(), "/bin/sh", 5*time.Second)
	if err != nil || path == "" {
		t.Fatalf("Capture(/bin/sh) = %q, %v", path, err)
	}
}

func TestApplyForceBypassesCache(t *testing.T) {
	shell, runs := fakeShell(t, "PATH=/shell/bin:/usr/bin", "")
	home, madsHome := t.TempDir(), t.TempDir()
	Apply(context.Background(), opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome))
	o := opts(t, shell, fakeEnv{"PATH": "/usr/bin", "HOME": home}, madsHome)
	o.Force = true
	if res := Apply(context.Background(), o); res.Source != SourceCaptured || runCount(t, runs) != 2 {
		t.Errorf("Force: Source = %s, runs = %d; want a fresh capture", res.Source, runCount(t, runs))
	}
}
