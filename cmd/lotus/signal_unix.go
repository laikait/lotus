//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// reopenSignal delivers SIGUSR1, which reopens the log files (after a rotation), like `lotus logs reopen`.
func reopenSignal() (<-chan os.Signal, func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGUSR1)
	return c, func() { signal.Stop(c) }
}
