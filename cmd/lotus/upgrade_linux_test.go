package main

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A new process that dies while the old one is still draining is not reaped by the old one: under systemd it must
// reach systemd (the subreaper) with its real exit status once the old process exits (waitexit_linux.go).
func TestUpgradeLeavesADeadNewProcessUnreaped(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradable(t)
	oldPID := s.cmd.Process.Pid
	download := slowDownload(t, s.base) // keeps the old process draining for a few seconds
	if code, out, errOut := runCLI("upgrade", "--control", s.sock); code != 0 {
		t.Fatalf("upgrade: %d %s%s", code, out, errOut)
	}
	newPID := s.status().PID
	if newPID == oldPID || newPID == 0 {
		t.Fatalf("status pid %d", newPID)
	}
	if err := syscall.Kill(newPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	state := ""
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(newPID) + "/stat")
		if err != nil {
			t.Fatalf("the dead new process was reaped while the old one runs: %v", err)
		}
		// pid (comm) state ...: the state follows the last ')'.
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if state = f[0]; state == "Z" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if state != "Z" {
		t.Fatalf("the new process is in state %q, want a zombie", state)
	}
	select {
	case code := <-s.exited:
		t.Fatalf("the old process exited (%d) before the check; the download should keep it draining", code)
	default:
	}
	if err := <-download; err != nil {
		t.Errorf("the download from the old process broke: %v", err)
	}
	s.waitOldExit()
}

// killTree also ends the processes the killed process started, though they are in their own process groups.
func TestKillTreeEndsTheChildren(t *testing.T) {
	// The test needs a shell whose job control gives the child its own process
	// group; dash (Debian's /bin/sh) does not, so prefer bash.
	shell := "sh"
	if b, err := exec.LookPath("bash"); err == nil {
		shell = b
	}
	cmd := exec.Command(shell, "-c", "set -m; sleep 300 & echo $!; wait")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	if pgid, _ := syscall.Getpgid(child); pgid != child {
		_ = syscall.Kill(child, syscall.SIGKILL)
		killTree(cmd.Process)
		_ = cmd.Wait()
		t.Skipf("this shell (%s) gives no job control; the child is in group %d, not its own. Install bash to run this test", shell, pgid)
	}
	killTree(cmd.Process)
	_ = cmd.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for st := procState(child); st != "" && st != "Z" && st != "X"; st = procState(child) { // dead: gone or a zombie
		if time.Now().After(deadline) {
			_ = syscall.Kill(child, syscall.SIGKILL)
			t.Fatalf("the child %d still runs", child)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
