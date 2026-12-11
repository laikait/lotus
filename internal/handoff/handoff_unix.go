//go:build unix

package handoff

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// Supported reports whether this platform can pass sockets to a new process.
const Supported = true

// FromEnv returns the sockets the old process passed, or nil when this process was not started by an upgrade. It
// removes EnvSockets from the environment and keeps the descriptors out of programs this process starts later.
func FromEnv() (*Inherited, error) {
	s, ok := os.LookupEnv(EnvSockets)
	if !ok {
		return nil, nil
	}
	os.Unsetenv(EnvSockets)
	return parse(s, func(fd int, name string) (*os.File, error) {
		if _, err := syscall.Getsockname(fd); err != nil {
			return nil, fmt.Errorf("descriptor %d is not a socket: %w", fd, err)
		}
		syscall.CloseOnExec(fd)
		return os.NewFile(uintptr(fd), name), nil
	})
}

// SyncFromEnv returns the new process's end of the handshake, or nil when this process was not started by an upgrade.
func SyncFromEnv() (*Sync, error) {
	s, ok := os.LookupEnv(EnvSync)
	if !ok {
		return nil, nil
	}
	os.Unsetenv(EnvSync)
	fd, err := strconv.Atoi(s)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s: %q is not a descriptor", EnvSync, s)
	}
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), "upgrade-sync")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvSync, err)
	}
	return newSync(c), nil
}

func newSync(c net.Conn) *Sync { return &Sync{conn: c, r: bufio.NewReader(c)} }

// NewSyncPair makes the handshake socket pair: the old process keeps the Sync, and passes the file to the new one.
func NewSyncPair() (*Sync, *os.File, error) {
	// ForkLock: a program started at the same moment (php-cgi) must not inherit the pair before it is close-on-exec.
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, fmt.Errorf("upgrade handshake: %w", err)
	}
	mine := os.NewFile(uintptr(fds[0]), "upgrade-sync")
	defer mine.Close()
	c, err := net.FileConn(mine)
	if err != nil {
		syscall.Close(fds[1])
		return nil, nil, fmt.Errorf("upgrade handshake: %w", err)
	}
	return newSync(c), os.NewFile(uintptr(fds[1]), "upgrade-sync"), nil
}
