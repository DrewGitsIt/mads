// Package footprint answers, across every repo mads knows about: where are
// my branches and worktree folders, is their work in the repo's central
// branch, and what can I safely clean up (docs/FOOTPRINT-DESIGN.md).
//
// It is a domain package with no HTTP: the Router gathers Inputs from the
// data service and serves the results; `mads footprint` runs the same scan
// from the CLI. Everything here reads (and, for cleanup, writes) git repos
// directly and is tested against real git in temp dirs.
package footprint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitTimeout bounds every git call; fetch has its own (fetchTimeout).
const gitTimeout = 30 * time.Second

// gitEnv is the caller's environment minus anything that would redirect git
// away from the dir named on the command line (a Router started from a git
// hook would otherwise inherit GIT_DIR), and with prompts disabled so a fetch
// never blocks on credentials.
func gitEnv() []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, "GIT_DIR="),
			strings.HasPrefix(kv, "GIT_WORK_TREE="),
			strings.HasPrefix(kv, "GIT_INDEX_FILE="),
			strings.HasPrefix(kv, "GIT_OBJECT_DIRECTORY="),
			strings.HasPrefix(kv, "GIT_COMMON_DIR="):
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}

// ExitError is a git command that ran and exited non-zero. Several commands
// answer with their exit code (merge-base --is-ancestor, merge-tree), so
// callers check Code instead of treating every non-zero exit as a failure.
type ExitError struct {
	Args   []string
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.Code, strings.TrimSpace(e.Stderr))
}

// exitCode returns the exit code of a git failure, or -1 when err is not an
// ExitError (git missing, timeout, context cancelled).
func exitCode(err error) int {
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return -1
}

// git runs one git command in dir and returns stdout with the trailing
// newline trimmed. It never commits; cleanup's mutating commands also go
// through here (worktree remove, branch -D, update-ref).
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitTimed(ctx, gitTimeout, dir, args...)
}

// gitTimed is git with an explicit timeout.
func gitTimed(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	return gitStdin(ctx, timeout, dir, nil, args...)
}

// gitStdin is gitTimed with stdin (nil for none).
func gitStdin(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // args are internally constructed
	cmd.Dir = dir
	cmd.Env = gitEnv()
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ctx.Err() == nil {
			return strings.TrimRight(stdout.String(), "\n"), &ExitError{Args: args, Code: ee.ExitCode(), Stderr: stderr.String()}
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

// lines splits git output into non-empty lines.
func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	n := 0
	for _, l := range out {
		if l != "" {
			out[n] = l
			n++
		}
	}
	return out[:n]
}
