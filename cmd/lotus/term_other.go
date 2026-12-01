//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package main

import "os"

// echoOff does nothing on this system: a typed password is shown. Use --password-stdin to avoid that.
func echoOff() func() { return func() {} }

// echoOffFile cannot turn echo off here, so it always says no: `lotus setup` then refuses to ask for a password at
// a terminal and wants --password-stdin or --password-file.
func echoOffFile(*os.File) (func(), bool) { return func() {}, false }
