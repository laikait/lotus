//go:build !linux

package main

// sdNotify does nothing: systemd runs only on Linux.
func sdNotify(string) error { return nil }
