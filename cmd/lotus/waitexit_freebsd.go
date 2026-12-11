package main

import "os"

// watchExit returns a channel that is closed when the process has exited. There is no systemd on FreeBSD to hand a
// dead process to (see waitexit_linux.go), so it is reaped at once.
func watchExit(proc *os.Process) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		_, _ = proc.Wait()
		close(c)
	}()
	return c
}

// reapLater does nothing: watchExit has reaped the process.
func reapLater(*os.Process, <-chan struct{}) {}

// killTree kills the process. The php-cgi processes it started are not found here (no /proc by default): they may
// live on after a forced rollback (docs/architecture/binary-upgrade.md).
func killTree(proc *os.Process) { _ = proc.Kill() }
