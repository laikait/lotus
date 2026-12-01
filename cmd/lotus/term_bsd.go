//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// echoOff stops the terminal from showing what is typed and returns a function that turns it back on. When
// standard input is not a terminal (a pipe), it does nothing.
func echoOff() func() {
	restore, _ := echoOffFile(os.Stdin)
	return restore
}

// echoOffFile does the same for any terminal file (for example /dev/tty) and says whether it worked: false means f is
// not a terminal, or its echo could not be turned off, and a password typed there would be shown or is not typed.
func echoOffFile(f *os.File) (restore func(), ok bool) {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return func() {}, false
	}
	quiet := *old
	quiet.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, &quiet); err != nil {
		return func() {}, false
	}
	return func() { _ = unix.IoctlSetTermios(fd, unix.TIOCSETA, old) }, true
}
