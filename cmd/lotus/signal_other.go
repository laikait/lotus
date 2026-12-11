//go:build !unix

package main

import "os"

// reopenSignal returns no channel: Windows has no SIGUSR1 (use `lotus logs reopen`).
func reopenSignal() (<-chan os.Signal, func()) { return nil, func() {} }
