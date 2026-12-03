package main

import "syscall"

// dieWithParent has the kernel SIGTERM a service when mads up dies, even by
// SIGKILL, so it can't leave services behind with no one to stop them. They
// stop as they do on any SIGTERM. It does not fire for the services on a
// switch's exec of the new mads up: those have been stopped by then, and
// the kernel signals on the parent *thread*'s exit, which is what spawner
// keeps alive.
func dieWithParent(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGTERM }
