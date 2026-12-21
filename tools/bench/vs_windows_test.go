//go:build windows

package main

import "os"

// There is no signal 0 on Windows: the kill signal stands in and the test skips what needs it.
func syscallZero() os.Signal { return os.Kill }
