//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// echoOff stops the console from showing what is typed and returns a function that turns it back on. When
// standard input is not a console (a pipe), it does nothing.
func echoOff() func() {
	restore, _ := echoOffFile(os.Stdin)
	return restore
}

// echoOffFile does the same for any console file and says whether it worked: false means f is not a console, or its
// echo could not be turned off.
func echoOffFile(f *os.File) (restore func(), ok bool) {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return func() {}, false
	}
	if err := windows.SetConsoleMode(h, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return func() {}, false
	}
	return func() { _ = windows.SetConsoleMode(h, mode) }, true
}
