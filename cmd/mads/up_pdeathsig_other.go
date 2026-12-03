//go:build !linux

package main

import "syscall"

// dieWithParent: there is no Pdeathsig off Linux. A mads up killed outright
// (SIGKILL) leaves its services running; the next mads up reuses them or
// --restart stops them. SIGTERM, SIGINT, a closed stdin and broken pipes are
// all handled by mads up itself.
func dieWithParent(*syscall.SysProcAttr) {}
