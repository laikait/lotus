//go:build !windows

package main

import (
	"os"
	"syscall"
)

// syscallZero is the "is it alive" signal.
func syscallZero() os.Signal { return syscall.Signal(0) }
