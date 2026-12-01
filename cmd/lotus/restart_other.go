//go:build !windows

package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
)

// canRestart says whether something will start LOTUS again after it exits. On Linux that is systemd, which sets
// INVOCATION_ID for the processes it starts (the unit has Restart=on-failure). A foreground `lotus start`, or another
// system without such a manager, would just stop.
func canRestart() bool {
	return runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != ""
}

// requestRestart makes the server shut down gracefully and exit with exitRestart, a failure code, so that systemd
// starts it again.
func (a *app) requestRestart() error {
	select {
	case a.stop <- stopRequest{graceful: true, timeout: shutdownTimeout, restart: true}:
	default: // a stop is already requested
	}
	return nil
}

// serviceRestart is `lotus service restart`: only the Windows service has it (on Linux use `systemctl restart lotus`).
func serviceRestart(stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "lotus: service restart is for the Windows service; use `systemctl restart lotus` (or your system's own command)")
	return exitNotSupported
}
