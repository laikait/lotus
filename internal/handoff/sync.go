package handoff

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"time"
)

// Sync is one end of the handshake: lines of text over a Unix socket pair.
type Sync struct {
	conn net.Conn
	r    *bufio.Reader
}

// Send writes one message.
func (s *Sync) Send(msg string) error {
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := s.conn.Write([]byte(msg + "\n"))
	return err
}

// Expect waits until timeout for the message want. The other side closing the socket is ErrClosed.
func (s *Sync) Expect(want string, timeout time.Duration) error {
	_ = s.conn.SetReadDeadline(time.Now().Add(timeout))
	line, err := s.r.ReadString('\n')
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return fmt.Errorf("no %q after %s: %w", want, timeout, ErrTimeout)
		}
		return ErrClosed
	}
	if got := strings.TrimSpace(line); got != want {
		return fmt.Errorf("expected %q, got %q", want, got)
	}
	return nil
}

// Close ends the handshake.
func (s *Sync) Close() error { return s.conn.Close() }
