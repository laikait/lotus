//go:build linux || freebsd

package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const superviseUsage = `usage: lotus supervise [--stop-wait DURATION] -- COMMAND [ARGS...]

Runs COMMAND (normally: lotus start -config FILE), starts it again when it crashes, and follows it through a binary
upgrade (lotus upgrade): the new process takes over from the old one, and this program watches the new one. It is what
the FreeBSD rc.d script runs, because FreeBSD's daemon -r would start a second copy of an upgraded server.

A clean stop of the server (lotus stop, a signal to it) ends this program too; SIGTERM or SIGINT sent to this program
stops the server and exits. COMMAND gets LOTUS_SUPERVISOR=lotus and LOTUS_SUPERVISOR_SOCK in its environment.`

// Messages from the server to its supervisor, one line each, over the socket named by LOTUS_SUPERVISOR_SOCK. The
// supervisor answers "ok" to each.
const (
	superviseMainMsg = "main " // main PID: a new process took over from the one that was running
	superviseByeMsg  = "bye"   // the server is stopping on purpose: do not start it again
)

// superviseSend tells the supervisor something and waits for its answer.
func superviseSend(sock, line string) error {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(c, "%s\n", line); err != nil {
		return err
	}
	ans, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimSpace(ans) != "ok" {
		return fmt.Errorf("the supervisor answered %q", strings.TrimSpace(ans))
	}
	return nil
}

// superviseMainPID tells the supervisor (if there is one) that pid is the server now.
func superviseMainPID(pid int) error {
	sock := os.Getenv("LOTUS_SUPERVISOR_SOCK")
	if sock == "" {
		return nil
	}
	return superviseSend(sock, superviseMainMsg+strconv.Itoa(pid))
}

// superviseBye tells the supervisor that the server stops on purpose; an error is not worth stopping for.
func superviseBye() {
	if sock := os.Getenv("LOTUS_SUPERVISOR_SOCK"); sock != "" {
		_ = superviseSend(sock, superviseByeMsg)
	}
}

func cmdSupervise(args []string, stdout, stderr io.Writer) int {
	stopWait := 45 * time.Second
	for len(args) > 0 && args[0] != "--" {
		if args[0] == "--stop-wait" && len(args) > 1 {
			d, err := time.ParseDuration(args[1])
			if err != nil {
				fmt.Fprintln(stderr, "lotus supervise: bad --stop-wait:", err)
				return exitUsage
			}
			stopWait, args = d, args[2:]
			continue
		}
		fmt.Fprintln(stderr, superviseUsage)
		return exitUsage
	}
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(stderr, superviseUsage)
		return exitUsage
	}
	s := &supervisor{argv: args[1:], stopWait: stopWait, out: stdout, errOut: stderr, restartMin: time.Second, restartMax: 10 * time.Second,
		poll: 250 * time.Millisecond}
	return s.run()
}

type supervisor struct {
	argv                   []string
	stopWait               time.Duration
	out, errOut            io.Writer
	restartMin, restartMax time.Duration
	poll                   time.Duration

	mu       sync.Mutex
	pid      int  // the server now: the child, or a process that took over from it
	bye      bool // the server said it stops on purpose
	stopping bool // this program was asked to stop
}

func (s *supervisor) logf(format string, a ...any) {
	fmt.Fprintf(s.errOut, "lotus supervise: "+format+"\n", a...)
}

func (s *supervisor) run() int {
	dir, err := os.MkdirTemp("", "lotus-sup")
	if err != nil {
		s.logf("%v", err)
		return exitRuntime
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		s.logf("%v", err)
		return exitRuntime
	}
	defer ln.Close()
	_ = os.Chmod(sock, 0o600)
	go s.serve(ln)

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	go func() {
		<-sigs
		s.mu.Lock()
		s.stopping = true
		pid := s.pid
		s.mu.Unlock()
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}()

	delay := s.restartMin
	for {
		started := time.Now()
		code, followed := s.runOnce(sock)
		s.mu.Lock()
		done := s.bye || s.stopping
		s.mu.Unlock()
		if done {
			return code
		}
		if !followed && code == 0 {
			return 0 // the server ended by itself without a crash: a stop that did not announce itself
		}
		if time.Since(started) > 30*time.Second {
			delay = s.restartMin
		}
		s.logf("the server ended unexpectedly (%s): starting it again in %v", describe(code, followed), delay)
		time.Sleep(delay)
		delay = min(delay*2, s.restartMax)
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if stopping {
			return 0
		}
	}
}

func describe(code int, followed bool) string {
	if followed {
		return "the process that took over from the first one is gone"
	}
	return "exit code " + strconv.Itoa(code)
}

// serve answers the server's messages.
func (s *supervisor) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			line, err := bufio.NewReader(io.LimitReader(c, 256)).ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, superviseMainMsg):
				pid, err := strconv.Atoi(strings.TrimPrefix(line, superviseMainMsg))
				if err != nil || pid <= 1 || syscall.Kill(pid, 0) != nil {
					fmt.Fprint(c, "error\n")
					return
				}
				s.mu.Lock()
				s.pid = pid
				s.mu.Unlock()
			case line == superviseByeMsg:
				s.mu.Lock()
				s.bye = true
				s.mu.Unlock()
			default:
				fmt.Fprint(c, "error\n")
				return
			}
			fmt.Fprint(c, "ok\n")
		}()
	}
}

// runOnce starts the server and waits until it, or the process that took over from it, is gone. followed says it
// was a successor (its exit code is not known).
func (s *supervisor) runOnce(sock string) (code int, followed bool) {
	cmd := exec.Command(s.argv[0], s.argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LOTUS_SUPERVISOR") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "LOTUS_SUPERVISOR=lotus", "LOTUS_SUPERVISOR_SOCK="+sock)
	s.mu.Lock()
	s.pid, s.bye = 0, false
	s.mu.Unlock()
	if err := cmd.Start(); err != nil {
		s.logf("%v", err)
		return 127, false
	}
	s.mu.Lock()
	s.pid = cmd.Process.Pid
	if s.stopping {
		_ = syscall.Kill(s.pid, syscall.SIGTERM)
	}
	s.mu.Unlock()
	err := cmd.Wait()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = 1
	}
	// A successor named itself before the first process ended: follow it. It is not our child, so its exit is seen by
	// looking for the process (and it may name a successor of its own meanwhile).
	for {
		s.mu.Lock()
		pid := s.pid
		s.mu.Unlock()
		if pid == cmd.Process.Pid {
			return code, followed
		}
		followed = true
		for syscall.Kill(pid, 0) == nil { // a successor that says bye is still draining: wait until it is gone
			time.Sleep(s.poll)
			s.mu.Lock()
			next := s.pid
			s.mu.Unlock()
			if next != pid {
				break // it handed over again
			}
		}
		s.mu.Lock()
		next := s.pid
		s.mu.Unlock()
		if next == pid {
			return code, true
		}
	}
}
