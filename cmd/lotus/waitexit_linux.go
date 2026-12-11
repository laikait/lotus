package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// watchExit returns a channel that is closed when the process has exited, without reaping it (waitid with WNOWAIT).
//
// After a binary upgrade systemd watches the new process, but this process is its parent: if it reaped a new process
// that died while this one drains, systemd would never see its exit status, and a crash could look like a clean exit
// to Restart=on-failure. Left unreaped, the dead process stays until this process exits; the kernel then hands it to
// systemd (the subreaper), which reads its real status. Only when the upgrade is called off, and the new process is
// just a child of this one, is it reaped (reapLater).
func watchExit(proc *os.Process) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		defer close(c)
		var info [128]byte // siginfo_t
		const pPID, wExited, wNoWait = 1, 4, 0x1000000
		for {
			_, _, e := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(proc.Pid), uintptr(unsafe.Pointer(&info[0])),
				wExited|wNoWait, 0, 0)
			if e != syscall.EINTR {
				return
			}
		}
	}()
	return c
}

// reapLater reaps the process once it has exited.
func reapLater(proc *os.Process, exited <-chan struct{}) {
	go func() {
		<-exited
		_, _ = proc.Wait()
	}()
}

// killTree kills a new process that did not stop when asked, and the processes it started (php-cgi, each in its own
// process group, would otherwise live on: they stop only when the server stops them). The process is frozen first,
// so that it starts nothing more while its children are looked up.
func killTree(proc *os.Process) {
	_ = proc.Signal(syscall.SIGSTOP)
	waitStopped(proc.Pid, time.Second) // a fork in progress has finished once every thread is stopped
	for _, child := range childrenOf(proc.Pid) {
		_ = syscall.Kill(-child, syscall.SIGKILL) // its process group: a php-cgi and what it started
		_ = syscall.Kill(child, syscall.SIGKILL)
	}
	_ = proc.Kill()
}

// waitStopped waits until the process has stopped as a whole (the group stop, which the kernel reports to the parent
// only once every thread has stopped, so no thread is still inside fork) or has exited, for up to wait. The event is
// left in place (WNOWAIT).
func waitStopped(pid int, wait time.Duration) {
	const pPID, wStopped, wExited, wNoHang, wNoWait = 1, 2, 4, 1, 0x1000000
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		var info [128]byte // siginfo_t; si_pid stays 0 when nothing is to report
		_, _, e := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid), uintptr(unsafe.Pointer(&info[0])),
			wStopped|wExited|wNoHang|wNoWait, 0, 0)
		if e != 0 && e != syscall.EINTR {
			return // not a child (any more)
		}
		if e == 0 && *(*int32)(unsafe.Pointer(&info[siPIDOffset])) != 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// siPIDOffset is where si_pid sits in siginfo_t: after three ints, and on 64-bit systems after the padding that aligns
// the union that follows.
const siPIDOffset = 12 + 4*(unsafe.Sizeof(uintptr(0))/8)

// procState is the state letter of a process from /proc/PID/stat ("R", "S", "T", "Z", ...), or "" when it is gone.
func procState(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return ""
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// childrenOf lists the processes whose parent is pid, from /proc.
func childrenOf(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: the fields after the last ')'; comm may hold spaces and parentheses.
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) > 1 && f[1] == strconv.Itoa(pid) {
			out = append(out, child)
		}
	}
	return out
}
