// Package fdhygiene stops file descriptors a process inherited by accident
// from reaching the processes it starts.
//
// Go opens every file it creates close-on-exec, but a parent need not: the
// Electron shell's Chromium held its DevTools listen socket without
// close-on-exec, so it reached `mads up`, every service, and an agent CLI
// those started, which then kept the port busy after mads quit (the rc.4
// packaged test, 2026-12-03). `mads up` calls CloseOnExecInherited first
// thing, so nothing it starts inherits more than stdin, stdout and stderr
// plus what it passes on purpose (exec.Cmd.ExtraFiles clears the flag on the
// fds it hands over).
package fdhygiene

// CloseOnExecInherited marks every open descriptor numbered 3 and up
// close-on-exec, and returns how many it found. Descriptors Go itself
// opened are already close-on-exec; setting it again is harmless.
func CloseOnExecInherited() (int, error) { return closeOnExecInherited() }
