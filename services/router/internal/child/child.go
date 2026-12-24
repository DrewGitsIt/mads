// Package child spawns and supervises one OS child process. The child
// listens on the Unix socket Spawn hands it (-socket, docs/
// LOCAL-FRONT-DOOR-DESIGN.md D9) — never a TCP port — and its "listening on
// <addr>" log line (the convention every mads service follows via the
// stdlib log package to stderr) is the readiness signal. This is a soft
// contract, not a shared interface: if a future service changes its log
// wording, spawning breaks silently with a readyTimeout, not a compile error.
package child

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/providers/provider"
)

var listeningRe = regexp.MustCompile(`listening on (\S+)`)

// readyTimeout bounds how long Spawn waits for the child to log its
// address. Generous for "go run"'s compile step in dev; tests should spawn
// a prebuilt binary to stay fast.
const readyTimeout = 15 * time.Second

// killGroup signals an entire process group (the negative-pid form of
// kill(2)) rather than a single process, so a wrapper like "go run" or "sh
// -c" and every process it forked without its own setpgid call — which is
// how both behave — dies together. ESRCH means the group is already gone,
// tolerated as success.
func killGroup(pid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// Process is one supervised child.
type Process struct {
	ID   string // caller-assigned identity; also the lease "holder" string
	Cmd  *exec.Cmd
	Addr string // the Unix socket path the child listens on (pkg/childsock)
	// StartedAt is when Spawn started the process.
	StartedAt time.Time

	expected atomic.Bool
	done     chan struct{}
	exitErr  error
}

// Spawn starts argv (argv[0] is the binary/command, e.g. "go"; the rest are
// its args), always appending "-socket" socket — so the child listens on
// that Unix socket and opens no TCP port — waits up to readyTimeout for the
// child to log that it is listening, and returns once it has (or errors and kills the child on timeout/early exit). onExit
// is invoked exactly once from a background goroutine after the process
// exits, with whether the exit was expected (Terminate was called) or not,
// and the exit error (nil for a clean exit). env, if non-nil, is appended on
// top of this process's own environment (os.Environ()) — additive, not a
// replacement, so the child still inherits PATH etc. A nil/empty env is the
// pre-existing full-inheritance behavior.
func Spawn(ctx context.Context, id, socket string, argv []string, env []string, onExit func(p *Process, expected bool, err error)) (*Process, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("child: empty argv")
	}
	if socket == "" {
		return nil, fmt.Errorf("child %s: no socket path", id)
	}
	full := append(append([]string{}, argv...), "-socket", socket)
	cmd := exec.Command(full[0], full[1:]...) //nolint:gosec // argv is operator-configured, not user input
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	// Own process group (Pgid left zero, so the child becomes its own group
	// leader): anything it forks without calling setpgid itself — a "go
	// run" wrapper's compiled binary, a "sh -c" chain — inherits the same
	// pgid, so killGroup below reaches the whole tree, not just this pid.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("child %s: stderr pipe: %w", id, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("child %s: start %v: %w", id, full, err)
	}

	p := &Process{ID: id, Cmd: cmd, StartedAt: time.Now(), done: make(chan struct{})}

	readyCh := make(chan string, 1)
	var readySent atomic.Bool

	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 4096), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			log.Printf("[child %s] %s", id, line)
			if m := listeningRe.FindStringSubmatch(line); m != nil && readySent.CompareAndSwap(false, true) {
				readyCh <- m[1]
			}
		}
	}()

	// Must start unconditionally right after cmd.Start(), not after port
	// discovery: a child that fails before ever logging "listening on"
	// still needs cmd.Wait() reaped and onExit fired, otherwise Spawn's
	// ready-wait goroutine leaks forever and the process becomes a zombie.
	exitedCh := make(chan struct{})
	go func() {
		waitErr := cmd.Wait()
		p.exitErr = waitErr
		// The socket goes with the process (before onExit, so a respawn
		// under the same id never finds — or loses — a file of the old one).
		if fi, err := os.Lstat(socket); err == nil && fi.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(socket)
		}
		expected := p.expected.Load()
		// Run onExit (and let it finish, e.g. its lease ReleaseAll) before
		// closing done: Terminate callers — notably Bounce, which respawns
		// under the same holder ID right after Terminate returns — must not
		// observe the process as gone until its exit handling has actually
		// completed, or a late ReleaseAll could release the new child's
		// freshly claimed leases.
		if onExit != nil {
			onExit(p, expected, waitErr)
		}
		close(p.done)
		close(exitedCh)
	}()

	select {
	case <-readyCh:
		p.Addr = socket
		return p, nil
	case <-exitedCh:
		var ee *exec.ExitError
		if errors.As(p.exitErr, &ee) && ee.ExitCode() == childsock.ExitSignInRequired {
			// A session child whose harness refused its signed-out login:
			// the child's own error, carried across the exit status.
			return nil, fmt.Errorf("child %s: exited before ready: %w", id, provider.ErrSignInRequired)
		}
		return nil, fmt.Errorf("child %s: exited before ready: %w", id, p.exitErr)
	case <-time.After(readyTimeout):
		p.expected.Store(true)
		_ = killGroup(cmd.Process.Pid, syscall.SIGKILL)
		<-exitedCh
		return nil, fmt.Errorf("child %s: timed out waiting for ready", id)
	case <-ctx.Done():
		p.expected.Store(true)
		_ = killGroup(cmd.Process.Pid, syscall.SIGKILL)
		<-exitedCh
		return nil, ctx.Err()
	}
}

// Terminate sends SIGTERM, waits up to grace, then SIGKILL. Marks the exit
// "expected" before signaling, so the onExit callback fired from the
// monitor goroutine knows not to treat this as a crash. Safe to call after
// the process has already exited on its own (no-op).
func (p *Process) Terminate(ctx context.Context, grace time.Duration) error {
	p.expected.Store(true)

	select {
	case <-p.done:
		return nil
	default:
	}

	if err := killGroup(p.Cmd.Process.Pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("child %s: signal: %w", p.ID, err)
	}

	select {
	case <-p.done:
		return nil
	case <-time.After(grace):
	case <-ctx.Done():
	}

	select {
	case <-p.done:
		return nil
	default:
	}
	_ = killGroup(p.Cmd.Process.Pid, syscall.SIGKILL)
	<-p.done
	return nil
}
