package main

import (
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUnitOfCgroup(t *testing.T) {
	for _, c := range []struct {
		in, unit string
		user     bool
	}{
		{"0::/system.slice/lotus.service\n", "lotus.service", false},
		{"0::/system.slice/lotus.service/sub\n", "lotus.service", false},
		{"12:pids:/system.slice/a.service\n0::/user.slice/x.scope\n", "a.service", false},
		{"0::/user.slice/user-1000.slice/user@1000.service/app.slice/lotus.service\n", "lotus.service", true},
		{"0::/user.slice/user-1000.slice/user@1000.service/app.slice/lotus:blue.service\n", "lotus:blue.service", true},
		{"0::/system.slice/a:b.service\n", "a:b.service", false},
		{"0::/user.slice/user-1000.slice/session-2.scope\n", "", false},
		{"", "", false},
	} {
		if unit, user := unitOfCgroup(c.in); unit != c.unit || user != c.user {
			t.Errorf("unitOfCgroup(%q) = %q, %v; want %q, %v", c.in, unit, user, c.unit, c.user)
		}
	}
}

// fakeNotify is a notify socket like systemd's: it records the lines it gets and closes every passed descriptor
// (which is how a barrier is answered).
func fakeNotify(t *testing.T) (lines chan string) {
	t.Helper()
	path := filepath.Join(socketDir(t), "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	t.Setenv("NOTIFY_SOCKET", path)
	lines = make(chan string, 10)
	go func() {
		buf, oob := make([]byte, 4096), make([]byte, 1024)
		for {
			n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, m := range msgs {
					fds, _ := syscall.ParseUnixRights(&m)
					for _, fd := range fds {
						syscall.Close(fd)
					}
				}
			}
			lines <- string(buf[:n])
		}
	}()
	return lines
}

func TestSdNotifyMainPIDWaitsForTheBarrier(t *testing.T) {
	lines := fakeNotify(t)
	published, err := sdNotifyMainPID(4242)
	if err != nil || !published {
		t.Fatalf("published=%v err=%v", published, err)
	}
	got := []string{<-lines, <-lines}
	if strings.Join(got, ",") != "MAINPID=4242,BARRIER=1" {
		t.Errorf("lines = %q", got)
	}
}

func TestSdNotifyMainPIDWithoutAnswer(t *testing.T) {
	// A notify socket nobody reads: the line goes out (published), the barrier is never answered.
	path := filepath.Join(socketDir(t), "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	t.Setenv("NOTIFY_SOCKET", path)
	start := time.Now()
	published, err := sdNotifyMainPID(4242)
	if !published || err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Errorf("published=%v err=%v, want published, then no confirmation", published, err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %v", d)
	}
	// No socket at all: nothing is published.
	t.Setenv("NOTIFY_SOCKET", filepath.Join(socketDir(t), "none"))
	if published, err := sdNotifyMainPID(4242); published || err == nil {
		t.Errorf("missing socket: published=%v err=%v", published, err)
	}
}

func TestExtendStartTimeout(t *testing.T) {
	lines := fakeNotify(t)
	stop := extendStartTimeout()
	select {
	case l := <-lines:
		if l != "EXTEND_TIMEOUT_USEC=60000000" {
			t.Errorf("line %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no EXTEND_TIMEOUT_USEC")
	}
	stop()
	stop() // twice is fine
}
