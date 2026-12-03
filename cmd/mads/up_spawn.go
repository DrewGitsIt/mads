package main

import (
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
)

// survivePipes keeps a broken stdout or stderr from killing mads up.
//
// When the app that owns mads up's pipes goes away (killed, or SIGTERMed
// with no chance to wait), the next write to fd 1 or 2 raises SIGPIPE, and a
// Go program with no handler for it exits on the spot: before it has stopped
// a single service, which are left running with no parent. Notifying for
// SIGPIPE turns the write into an EPIPE error, which logf already ignores.
// (signal.Ignore would do the same here, but an ignored signal stays ignored
// across exec: every agent CLI under the services would start with SIGPIPE
// off. A handler is reset to the default by exec.)
func survivePipes() func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	go func() {
		for range ch {
		}
	}()
	return func() { signal.Stop(ch) }
}

// spawner starts every service from one OS thread, locked for the life of
// the process. Linux's Pdeathsig (up_pdeathsig_linux.go) fires when the
// thread that forked the child exits, not when the process does, so a child
// started from whatever thread the scheduler happened to pick would be
// signaled the moment the runtime retired that thread. One locked thread
// that never returns is the thread that dies last, with the process.
type spawner struct {
	once sync.Once
	reqs chan spawnReq
}

type spawnReq struct {
	cmd  *exec.Cmd
	done chan error
}

var services spawner

func (s *spawner) start(cmd *exec.Cmd) error {
	s.once.Do(func() {
		s.reqs = make(chan spawnReq)
		go func() {
			runtime.LockOSThread() // never unlocked: the thread ends with the process
			for r := range s.reqs {
				r.done <- r.cmd.Start()
			}
		}()
	})
	r := spawnReq{cmd: cmd, done: make(chan error, 1)}
	s.reqs <- r
	return <-r.done
}
