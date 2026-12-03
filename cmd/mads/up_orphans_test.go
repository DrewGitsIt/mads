package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
)

// orphanRig is a mads up whose stdout and stderr are pipes the test owns
// (as the Electron shell's are), started on free ports from a temp install.
type orphanRig struct {
	cmd     *exec.Cmd
	stdin   *os.File
	outR    *os.File
	errR    *os.File
	instDir string
	exited  chan error
}

func startOrphanRig(t *testing.T) *orphanRig {
	t.Helper()
	if testing.Short() {
		t.Skip("builds seven programs")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	home := t.TempDir()
	buildInstall(t, home, "v9.9.9-test")
	instDir, err := installdir.New(home).CurrentDir()
	if err != nil {
		t.Fatal(err)
	}
	instDir, _ = filepath.EvalSymlinks(instDir)
	env := []string{"MADS_DATA_ADDR=" + freeAddr(t), "MADS_ROUTER_ADDR=" + freeAddr(t),
		"MADS_UPDATE_ADDR=" + freeAddr(t), "MADS_APP_LOG_DIR=" + t.TempDir()}

	cmd := exec.Command(filepath.Join(home, "current", "bin", "mads"), "up", "--exit-on-stdin-close")
	cmd.Env = upTestEnv(home, env)
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = inR.Close()
	_ = outW.Close()
	_ = errW.Close()
	r := &orphanRig{cmd: cmd, stdin: inW, outR: outR, errR: errR, instDir: instDir, exited: make(chan error, 1)}
	go func() { r.exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = inW.Close()
		_ = outR.Close()
		_ = errR.Close()
		for _, pid := range r.services() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	ready := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "mads up: ready") {
				ready <- true
				return
			}
		}
		ready <- false
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("mads up ended before ready")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("no ready line in 60s")
	}
	if len(r.services()) < 4 {
		t.Fatalf("services running: %v", runningFrom(instDir))
	}
	return r
}

// services lists the pids of the programs mads up started (not mads itself).
func (r *orphanRig) services() []int {
	var pids []int
	for _, s := range runningFrom(r.instDir) {
		parts := strings.Fields(s)
		if len(parts) != 2 || parts[1] == "mads" {
			continue
		}
		if pid, err := strconv.Atoi(parts[0]); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r *orphanRig) waitServicesGone(t *testing.T, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if len(r.services()) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	exit := "mads up still running"
	select {
	case err := <-r.exited:
		exit = "mads up exited: " + fmt.Sprint(err)
	default:
	}
	t.Fatalf("services still running %s later (%s): %v", d, exit, runningFrom(r.instDir))
}

// The shell is gone and so are the pipes it held: mads up's next write to
// stdout or stderr is a broken pipe, which kills a Go program on fd 1 and 2
// unless SIGPIPE is dealt with. It must still stop its services.
func TestUpStopsServicesWhenItsPipesAreGone(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, 0} { // a signal, or stdin's EOF alone
		name := "SIGTERM"
		if sig == 0 {
			name = "stdin EOF"
		}
		t.Run(name, func(t *testing.T) {
			r := startOrphanRig(t)
			_ = r.outR.Close()
			_ = r.errR.Close()
			if sig == 0 {
				_ = r.stdin.Close()
			} else if err := r.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			r.waitServicesGone(t, 45*time.Second)
			select {
			case err := <-r.exited:
				if err != nil {
					t.Fatalf("mads up exit: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("mads up did not exit")
			}
		})
	}
}

// A SIGKILLed mads up gets no chance to stop anything; the kernel must.
func TestUpKilledTakesItsServicesWithIt(t *testing.T) {
	r := startOrphanRig(t)
	if err := r.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-r.exited; err == nil {
		t.Fatal("mads up exited cleanly after SIGKILL?")
	}
	r.waitServicesGone(t, 45*time.Second)
}
