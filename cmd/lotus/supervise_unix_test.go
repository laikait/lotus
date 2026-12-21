//go:build linux || freebsd

package main

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testSupervisor(argv ...string) *supervisor {
	return &supervisor{argv: argv, stopWait: time.Second, out: io.Discard, errOut: io.Discard,
		restartMin: 20 * time.Millisecond, restartMax: 50 * time.Millisecond, poll: 20 * time.Millisecond}
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, _ := os.ReadFile(path)
	return strings.Fields(string(b))
}

// A server that crashes is started again; one that ends cleanly ends the supervisor.
func TestSuperviseRestartsACrashAndStopsOnACleanExit(t *testing.T) {
	log := filepath.Join(t.TempDir(), "runs")
	s := testSupervisor("/bin/sh", "-c", `echo x >> `+log+`; [ $(wc -l < `+log+`) -ge 3 ]`)
	done := make(chan int, 1)
	go func() { done <- s.run() }()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor did not return")
	}
	if n := len(lines(t, log)); n != 3 {
		t.Errorf("the server was started %d times, want 3 (two crashes, then a clean exit)", n)
	}
}

// The server hands over to a new process and exits: the supervisor follows the new one, and starts the server again
// when the new one vanishes without saying bye; when it says bye first, the supervisor ends.
func TestSuperviseFollowsASuccessor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bye        bool
		wantStarts int
	}{
		{"a crash of the successor starts the server again", false, 2},
		{"a clean stop of the successor ends the supervisor", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runs, pidFile, sockFile := filepath.Join(dir, "runs"), filepath.Join(dir, "pid"), filepath.Join(dir, "sock")
			// First run: start a background process (the successor), write its pid and the socket, exit 0 (the old
			// process after a handover). A second run only ends.
			script := `echo x >> ` + runs + `; if [ $(wc -l < ` + runs + `) -ge 2 ]; then exit 0; fi
sleep 1 & echo $! > ` + pidFile + `; echo "$LOTUS_SUPERVISOR_SOCK" > ` + sockFile + `; sleep 0.3; exit 0`
			s := testSupervisor("/bin/sh", "-c", script)
			done := make(chan int, 1)
			start := time.Now()
			go func() { done <- s.run() }()

			var pid int
			var sock string
			for i := 0; i < 200 && (pid == 0 || sock == ""); i++ {
				time.Sleep(10 * time.Millisecond)
				b, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				b, _ = os.ReadFile(sockFile)
				sock = strings.TrimSpace(string(b))
			}
			if pid == 0 || sock == "" {
				t.Fatal("the first run did not start")
			}
			if err := superviseSend(sock, "main "+strconv.Itoa(pid)); err != nil {
				t.Fatal(err)
			}
			if tc.bye {
				if err := superviseSend(sock, "bye"); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case code := <-done:
				if code != 0 {
					t.Errorf("exit code %d", code)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the supervisor did not return")
			}
			if n := len(lines(t, runs)); n != tc.wantStarts {
				t.Errorf("the server was started %d times, want %d", n, tc.wantStarts)
			}
			if took := time.Since(start); took < 900*time.Millisecond {
				t.Errorf("returned after %v, before the successor (1 s) was gone", took)
			}
		})
	}
}

// A message about a process that does not exist, or nonsense, is refused.
func TestSuperviseRefusesNonsense(t *testing.T) {
	dir := t.TempDir()
	sockFile := filepath.Join(dir, "sock")
	s := testSupervisor("/bin/sh", "-c", `echo "$LOTUS_SUPERVISOR_SOCK" > `+sockFile+`; sleep 1`)
	go s.run()
	var sock string
	for i := 0; i < 200 && sock == ""; i++ {
		time.Sleep(10 * time.Millisecond)
		b, _ := os.ReadFile(sockFile)
		sock = strings.TrimSpace(string(b))
	}
	for _, line := range []string{"main 999999999", "main x", "main 1", "hello", "main -5"} {
		if err := superviseSend(sock, line); err == nil {
			t.Errorf("%q was accepted", line)
		}
	}
}
