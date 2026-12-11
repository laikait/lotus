package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sdNotify sends a state line to systemd (sd_notify(3)) when the unit is Type=notify; it does nothing otherwise.
// The notify socket is a datagram socket in the file system, or in the abstract namespace when its name starts with
// "@" (Go's net package handles that prefix).
func sdNotify(state string) error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = conn.Write([]byte(state))
	return err
}

// sdNotifyMainPID tells systemd that pid is now the service's main process, and waits until systemd has handled it
// (sd_notify_barrier(3): systemd closes the passed pipe once it has processed every earlier message; a systemd too old
// to know BARRIER=1 closes it too). published says whether the MAINPID line was sent: after a failure with published
// false systemd still has this process as the main one; with published true it has most likely taken the new one
// (it refuses the line only for a process outside the unit, or from a sender NotifyAccess does not allow).
func sdNotifyMainPID(pid int) (published bool, err error) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return false, nil
	}
	// Everything that can fail before the line is sent is made ready first.
	r, w, err := os.Pipe()
	if err != nil {
		return false, err
	}
	defer r.Close()
	defer w.Close()
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return false, err
	}
	defer conn.Close()
	rights := syscall.UnixRights(int(w.Fd()))
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("MAINPID=" + strconv.Itoa(pid))); err != nil {
		return false, err
	}
	err = sendWithRights(conn, []byte("BARRIER=1"), rights)
	w.Close() // only systemd's copy is left: the read below ends when systemd closes it
	if err != nil {
		return true, fmt.Errorf("could not ask systemd to confirm the new main process: %w", err)
	}
	_ = r.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.Copy(io.Discard, r); err != nil {
		return true, fmt.Errorf("systemd did not confirm the new main process: %w", err)
	}
	return true, nil
}

// sendWithRights sends one datagram with descriptors on the connected socket conn. Not WriteMsgUnix: Go refuses it on
// a connected socket ("use of WriteTo with pre-connected connection").
func sendWithRights(conn *net.UnixConn, msg, rights []byte) error {
	rc, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	werr := rc.Write(func(fd uintptr) bool {
		serr = syscall.Sendmsg(int(fd), msg, rights, nil, 0)
		return serr != syscall.EAGAIN // not ready: the poller waits, until the write deadline
	})
	if werr != nil {
		return werr
	}
	return serr
}

// systemdMainPID asks systemd which process it has as the main one of this service (systemctl show MainPID). The
// unit, and whether it belongs to the system manager or to a user's manager (systemctl --user), are found from this
// process's control group.
func systemdMainPID() (int, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return 0, err
	}
	unit, user := unitOfCgroup(string(b))
	if unit == "" {
		return 0, errors.New("not in a systemd service's control group")
	}
	args := []string{"show", "--property", "MainPID", "--value", unit}
	if user {
		args = append([]string{"--user"}, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil {
		return 0, fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// unitOfCgroup returns the service unit in /proc/self/cgroup content ("0::/system.slice/lotus.service"), or "", and
// whether it runs under a user's service manager (a path through "user@UID.service").
func unitOfCgroup(content string) (unit string, user bool) {
	for _, line := range strings.Split(content, "\n") {
		f := strings.SplitN(line, ":", 3) // ID:controllers:path; the path may hold colons itself
		if len(f) != 3 {
			continue
		}
		parts := strings.Split(f[2], "/")
		for j := len(parts) - 1; j >= 0; j-- {
			if !strings.HasSuffix(parts[j], ".service") {
				continue
			}
			for _, p := range parts[:j] {
				if strings.HasPrefix(p, "user@") {
					user = true
				}
			}
			return parts[j], user
		}
	}
	return "", false
}
