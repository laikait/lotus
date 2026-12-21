//go:build linux || freebsd

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/control"
)

// Binary upgrade with real processes: the test binary acts as lotus (testmain_test.go), so the server, the new
// binary it starts and the CLI are separate programs as in production.

const bigFileSize = 16 << 20

// upServer is a lotus process started by a test.
type upServer struct {
	t       *testing.T
	cmd     *exec.Cmd
	sock    string
	dir     string
	base    string // http://127.0.0.1:port
	metrics string
	log     string // the file with the server's output (the new process writes to the same file)
	exited  chan int
}

// lotusEnv is the environment for a process that acts as lotus: no service manager variables of the machine running
// the tests (a CI runner may itself be a systemd service).
func lotusEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "INVOCATION_ID", "NOTIFY_SOCKET", "LOTUS_SUPERVISOR", "LOTUS_SUPERVISOR_SOCK", "LOTUS_CONTROL":
			continue
		}
		env = append(env, kv)
	}
	return append(env, envActAsLotus+"=1")
}

func startUpgradable(t *testing.T) *upServer { return startUpgradableWith(t, false) }

// startUpgradableWith starts the server directly, or under `lotus supervise` (s.cmd is then the supervisor).
func startUpgradableWith(t *testing.T, supervised bool) *upServer {
	t.Helper()
	port, mport := freePort(t), freePort(t)
	dir := socketDir(t)
	sock := filepath.Join(dir, "ctl", "control.sock")
	cfgPath, root := siteConfig(t, port, fmt.Sprintf("    control { socket \"%s\" }\n    metrics { address \"127.0.0.1:%d\" }", sock, mport))
	big := make([]byte, bigFileSize)
	for i := range big {
		big[i] = byte(i)
	}
	if err := os.WriteFile(filepath.Join(root, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "server.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(self, "start", "-config", cfgPath)
	if supervised {
		cmd = exec.Command(self, "supervise", "--", self, "start", "-config", cfgPath)
	}
	cmd.Env = lotusEnv()
	// A file, not a pipe: the new process inherits it and would keep a pipe (and Wait) open after the old one exits.
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &upServer{t: t, cmd: cmd, sock: sock, dir: dir, base: fmt.Sprintf("http://127.0.0.1:%d", port),
		metrics: fmt.Sprintf("http://127.0.0.1:%d/metrics", mport), log: logPath, exited: make(chan int, 1)}
	go func() {
		err := cmd.Wait()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}
		s.exited <- code
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if r, err := http.Get(s.base + "/"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not start:\n%s", s.output())
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Cleanup(s.stopAll)
	return s
}

func (s *upServer) output() string {
	b, _ := os.ReadFile(s.log)
	return string(b)
}

// status asks the running server (whichever process it is) for its status.
func (s *upServer) status() control.Status {
	s.t.Helper()
	code, out, errOut := runCLI("status", "--json", "--control", s.sock)
	if code != 0 {
		s.t.Fatalf("status: %d %s\n%s", code, errOut, s.output())
	}
	var st control.Status
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		s.t.Fatalf("status: %v\n%s", err, out)
	}
	return st
}

// waitOldExit waits for the first process to exit and returns its exit code.
func (s *upServer) waitOldExit() int {
	s.t.Helper()
	select {
	case code := <-s.exited:
		s.exited <- code // for stopAll
		return code
	case <-time.After(shutdownTimeout + 15*time.Second):
		_ = s.cmd.Process.Signal(syscall.SIGQUIT) // Go prints every goroutine's stack into the log
		time.Sleep(time.Second)
		s.t.Fatalf("the old process did not exit:\n%s", s.output())
		return -1
	}
}

// stopAll stops the server that answers now and the first process if it still runs.
func (s *upServer) stopAll() {
	pid := 0
	if code, out, _ := runCLI("status", "--json", "--control", s.sock); code == 0 {
		var st control.Status
		if json.Unmarshal([]byte(out), &st) == nil {
			pid = st.PID
		}
	}
	runCLI("stop", "--now", "--control", s.sock)
	if pid > 0 {
		for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	_ = s.cmd.Process.Kill()
	if s.t.Failed() {
		s.t.Logf("server output:\n%s", s.output())
	}
}

// load sends requests without pause until stopped, on kept-alive and on new connections, and counts failures.
type load struct {
	ok, failed atomic.Int64
	// closedBeforeResponse counts requests sent on a reused kept-alive connection that the server closed before any
	// byte of an answer (EOF or reset, never a timeout): the one case where HTTP/1.1 lets a client send the request
	// again (RFC 9112 section 9.3.1), which the raw client does. The client can't tell whether the server had begun to
	// handle the request; the test's GET is safe to repeat.
	closedBeforeResponse atomic.Int64
	mu                   sync.Mutex
	errs                 []string
	stop                 chan struct{}
	wg                   sync.WaitGroup
}

func startLoad(base string) *load {
	l := &load{stop: make(chan struct{})}
	worker := func(kind string, c *http.Client) {
		defer l.wg.Done()
		for {
			select {
			case <-l.stop:
				return
			default:
			}
			r, err := c.Get(base + "/")
			if err == nil {
				body, rerr := io.ReadAll(r.Body)
				r.Body.Close()
				switch {
				case rerr != nil:
					err = rerr
				case r.StatusCode != 200 || string(body) != "hello from lotus":
					err = fmt.Errorf("status %d, body %q", r.StatusCode, body)
				}
			}
			if err != nil {
				l.failed.Add(1)
				l.mu.Lock()
				if len(l.errs) < 10 {
					l.errs = append(l.errs, kind+": "+time.Now().Format("15:04:05.000")+": "+err.Error())
				}
				l.mu.Unlock()
				continue
			}
			l.ok.Add(1)
		}
	}
	// Go's client on new connections only: it never retries a request on a connection that was not reused.
	fresh := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for i := 0; i < 4; i++ {
		l.wg.Add(2)
		go l.rawKeepAlive(strings.TrimPrefix(base, "http://"))
		go worker("new connection", fresh)
	}
	return l
}

// countingConn counts the bytes read from a connection.
type countingConn struct {
	net.Conn
	n int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	k, err := c.Conn.Read(p)
	c.n += int64(k)
	return k, err
}

// rawKeepAlive sends requests over kept-alive connections with its own HTTP/1.1 client, so that no failure is hidden
// by a retry. A request is sent again only when the server closed a reused connection before any byte of the answer.
func (l *load) rawKeepAlive(addr string) {
	defer l.wg.Done()
	var conn *countingConn
	var br *bufio.Reader
	reused := false
	fail := func(err error) {
		l.failed.Add(1)
		l.mu.Lock()
		if len(l.errs) < 10 {
			l.errs = append(l.errs, "kept-alive: "+time.Now().Format("15:04:05.000")+": "+err.Error())
		}
		l.mu.Unlock()
	}
	closeConn := func() {
		if conn != nil {
			conn.Close()
		}
		conn, reused = nil, false
	}
	defer closeConn()
	for {
		select {
		case <-l.stop:
			return
		default:
		}
		if conn == nil {
			c, err := net.DialTimeout("tcp", addr, 5*time.Second)
			if err != nil {
				fail(err)
				continue
			}
			conn = &countingConn{Conn: c}
			br = bufio.NewReader(conn)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		before := conn.n
		_, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"))
		var resp *http.Response
		if err == nil {
			resp, err = http.ReadResponse(br, nil)
		}
		if err != nil {
			if reused && conn.n == before && peerClosed(err) {
				l.closedBeforeResponse.Add(1) // send it again on a new connection
			} else {
				fail(err)
			}
			closeConn()
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil && (resp.StatusCode != 200 || string(body) != "hello from lotus") {
			err = fmt.Errorf("status %d, body %q", resp.StatusCode, body)
		}
		if err != nil {
			fail(err)
			closeConn()
			continue
		}
		l.ok.Add(1)
		reused = true
		if resp.Close {
			closeConn()
		}
	}
}

func (l *load) finish(t *testing.T) {
	t.Helper()
	close(l.stop)
	l.wg.Wait()
	if n := l.failed.Load(); n > 0 {
		t.Errorf("%d of %d requests failed, for example: %v", n, n+l.ok.Load(), l.errs)
	}
	if l.ok.Load() < 50 {
		t.Errorf("only %d requests succeeded", l.ok.Load())
	}
	t.Logf("%d requests, none failed; %d sent again after a reused connection closed before the response",
		l.ok.Load(), l.closedBeforeResponse.Load())
}

// peerClosed says whether err means the server closed the connection (not a timeout or another failure).
func peerClosed(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// slowDownload starts reading big.bin slowly, so that it is still running when the old process hands over. The
// channel gets the number of bytes read and the error.
func slowDownload(t *testing.T, base string) <-chan error {
	t.Helper()
	r, err := http.Get(base + "/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer r.Body.Close()
		buf := make([]byte, 64<<10)
		n := 0
		for {
			k, err := r.Body.Read(buf)
			n += k
			if err == io.EOF {
				break
			}
			if err != nil {
				done <- fmt.Errorf("after %d bytes: %w", n, err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n != bigFileSize {
			done <- fmt.Errorf("read %d bytes, want %d", n, bigFileSize)
			return
		}
		done <- nil
	}()
	return done
}

func TestUpgradeKeepsServing(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradable(t)
	oldPID := s.cmd.Process.Pid
	if st := s.status(); st.PID != oldPID {
		t.Fatalf("status pid %d, started %d", st.PID, oldPID)
	}
	l := startLoad(s.base)
	time.Sleep(300 * time.Millisecond)
	download := slowDownload(t, s.base)

	code, out, errOut := runCLI("upgrade", "--control", s.sock)
	if code != 0 || !strings.Contains(out, "upgraded") {
		t.Fatalf("upgrade: %d\n%s%s\n%s", code, out, errOut, s.output())
	}
	newPID := s.status().PID
	if newPID == oldPID || newPID == 0 {
		t.Fatalf("after the upgrade the status pid is %d (old %d)", newPID, oldPID)
	}
	if !strings.Contains(out, fmt.Sprint(newPID)) {
		t.Errorf("the CLI output does not name the new process %d: %s", newPID, out)
	}
	if err := <-download; err != nil {
		t.Errorf("a download running during the upgrade broke: %v", err)
	}
	if code := s.waitOldExit(); code != 0 {
		t.Errorf("the old process exited with %d, want 0", code)
	}
	time.Sleep(300 * time.Millisecond) // requests after the old process is gone
	l.finish(t)

	r, err := http.Get(s.metrics)
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("metrics after the upgrade: %v %v", r, err)
	}
	r.Body.Close()
	if code, _, errOut := runCLI("reload", "--control", s.sock); code != 0 {
		t.Errorf("reload of the new process: %d %s", code, errOut)
	}
	// The new process can be upgraded again.
	code, out, errOut = runCLI("upgrade", "--control", s.sock)
	if code != 0 {
		t.Fatalf("second upgrade: %d\n%s%s", code, out, errOut)
	}
	if third := s.status().PID; third == newPID || third == oldPID {
		t.Errorf("after the second upgrade the pid is %d", third)
	}
}

// writeScript writes an executable shell script.
func writeScript(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpgradeFailuresKeepTheOldProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradable(t)
	oldPID := s.cmd.Process.Pid
	self, _ := os.Executable()
	l := startLoad(s.base)

	cases := []struct {
		name, binary string
		wantCode     int
		wantMsg      string
	}{
		{"missing", filepath.Join(s.dir, "nothing-here"), exitUsage, "the new binary"},
		{"refuses the configuration", writeScript(t, filepath.Join(s.dir, "badconf.sh"),
			"if [ \"$1\" = config ]; then echo 'nope' >&2; exit 2; fi\nexec "+self+" \"$@\"\n"), 2, "could not check the configuration"},
		{"fails to start", writeScript(t, filepath.Join(s.dir, "nostart.sh"),
			"if [ \"$1\" = start ]; then echo 'boom' >&2; exit 1; fi\nexec "+self+" \"$@\"\n"), 0, "did not start"},
		{"fails on a socket it does not know", writeScript(t, filepath.Join(s.dir, "badenv.sh"),
			"if [ \"$1\" = start ]; then LOTUS_UPGRADE_SOCKETS='{\"v\":99}' exec "+self+" \"$@\"; fi\nexec "+self+" \"$@\"\n"), 0, "did not start"},
	}
	for _, tc := range cases {
		code, out, errOut := runCLI("upgrade", "--control", s.sock, "--binary", tc.binary)
		if code == 0 {
			t.Errorf("%s: the upgrade succeeded: %s", tc.name, out)
			continue
		}
		if tc.wantCode != 0 && code != tc.wantCode {
			t.Errorf("%s: exit code %d, want %d: %s", tc.name, code, tc.wantCode, errOut)
		}
		if !strings.Contains(errOut, "the running server is unchanged") || !strings.Contains(errOut, tc.wantMsg) {
			t.Errorf("%s: message %q", tc.name, errOut)
		}
		if pid := s.status().PID; pid != oldPID {
			t.Fatalf("%s: the server pid is %d, want the old %d", tc.name, pid, oldPID)
		}
	}
	// A relative path, sent as it is (the CLI would make it absolute): the server refuses it.
	c, code := dial(s.sock, io.Discard)
	if c == nil {
		t.Fatalf("dial: %d", code)
	}
	var res control.UpgradeResult
	err := c.Call(control.MethodUpgrade, control.UpgradeParams{Binary: "lotus-new"}, &res)
	c.Close()
	if ce, ok := err.(*control.Error); !ok || ce.Code != control.CodeInvalidParams || !strings.Contains(ce.Message, "absolute") {
		t.Errorf("a relative binary path: %v", err)
	}
	select {
	case code := <-s.exited:
		t.Fatalf("the old process exited (%d) after a failed upgrade", code)
	default:
	}
	// After the failures a real upgrade still works: nothing was left locked or half open.
	if code, out, errOut := runCLI("upgrade", "--control", s.sock); code != 0 {
		t.Fatalf("upgrade after the failures: %d %s%s\n%s", code, out, errOut, s.output())
	}
	if code := s.waitOldExit(); code != 0 {
		t.Errorf("the old process exited with %d", code)
	}
	l.finish(t)
}

func TestUpgradeBySignal(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradable(t)
	oldPID := s.cmd.Process.Pid
	l := startLoad(s.base)
	time.Sleep(200 * time.Millisecond)
	if err := s.cmd.Process.Signal(syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	if code := s.waitOldExit(); code != 0 {
		t.Errorf("the old process exited with %d", code)
	}
	if pid := s.status().PID; pid == oldPID {
		t.Errorf("the status pid is still the old one")
	}
	l.finish(t)
}

func TestUpgradeRefusedUnderTypeSimpleUnit(t *testing.T) {
	t.Setenv("INVOCATION_ID", "test")
	t.Setenv("NOTIFY_SOCKET", "")
	if why := upgradeBlocked(); !strings.Contains(why, "Type=simple") {
		t.Errorf("upgradeBlocked = %q", why)
	}
	t.Setenv("NOTIFY_SOCKET", "/run/systemd/notify")
	if why := upgradeBlocked(); why != "" {
		t.Errorf("with Type=notify: %q", why)
	}
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("LOTUS_SUPERVISOR", "daemon")
	if why := upgradeBlocked(); !strings.Contains(why, "rc.d") {
		t.Errorf("under daemon(8): %q", why)
	}
}

// Clients that have sent only part of their first request header when the upgrade happens must still be answered by
// the old process, which accepted their connections, for as long as the 15-second header timeout allows: one whose
// header is already older than net/http's 5-second rule when the handover begins (it finishes soon after), and one
// that begins just before the upgrade and finishes 6 seconds after it.
func TestUpgradeAnswersASlowFirstRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradable(t)
	partial := func() net.Conn {
		conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n")); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	finish := func(name string, conn net.Conn) {
		if _, err := conn.Write([]byte("\r\n")); err != nil {
			t.Errorf("%s: the rest of the header: %v", name, err)
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Errorf("%s: no answer to the slow request: %v", name, err)
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "hello from lotus" {
			t.Errorf("%s: %d %q", name, resp.StatusCode, body)
		}
	}
	old := partial()
	time.Sleep(5500 * time.Millisecond) // past net/http's 5 seconds before the handover starts
	fresh := partial()
	time.Sleep(200 * time.Millisecond) // accepted by the old process
	upgraded := time.Now()
	if code, out, errOut := runCLI("upgrade", "--control", s.sock); code != 0 {
		t.Fatalf("upgrade: %d %s%s", code, out, errOut)
	}
	time.Sleep(time.Second)
	finish("header older than 5 s at the handover", old)
	time.Sleep(time.Until(upgraded.Add(6 * time.Second)))
	finish("header finished 6 s after the handover", fresh)
	if code := s.waitOldExit(); code != 0 {
		t.Errorf("the old process exited with %d", code)
	}
}

// A new binary whose check exits while a child of its still holds the output open: the check ends, and the child does
// not live on.
func TestUpgradePreflightLeavesNoChild(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := writeScript(t, filepath.Join(dir, "lingers.sh"), "sleep 300 &\necho $! > "+pidFile+"\nexit 1\n")
	a := &app{}
	start := time.Now()
	if _, cerr := a.checkWithBinary(script, filepath.Join(dir, "main.conf")); cerr == nil {
		t.Fatal("the check succeeded")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the check took %v", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil { // gone, once init has reaped it
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the child %d of the check still runs", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Under `lotus supervise` (the FreeBSD rc.d script) an upgrade is allowed, the supervisor follows the new process,
// a crash of the new process starts the server again, and a clean stop ends the supervisor.
func TestUpgradeUnderTheSupervisor(t *testing.T) {
	if testing.Short() {
		t.Skip("starts real processes")
	}
	s := startUpgradableWith(t, true)
	first := s.status().PID
	if first == s.cmd.Process.Pid {
		t.Fatalf("the status pid %d is the supervisor's", first)
	}
	l := startLoad(s.base)
	time.Sleep(200 * time.Millisecond)
	code, out, errOut := runCLI("upgrade", "--control", s.sock)
	if code != 0 || !strings.Contains(out, "upgraded") {
		t.Fatalf("upgrade under the supervisor: %d\n%s%s\n%s", code, out, errOut, s.output())
	}
	second := s.status().PID
	if second == first || second == 0 {
		t.Fatalf("status pid after the upgrade: %d (before %d)", second, first)
	}
	time.Sleep(500 * time.Millisecond)
	l.finish(t)
	select {
	case code := <-s.exited:
		s.exited <- code
		t.Fatalf("the supervisor ended (code %d) when the first process did\n%s", code, s.output())
	default:
	}
	// A second upgrade: the new process tells the supervisor too.
	if code, out, errOut := runCLI("upgrade", "--control", s.sock); code != 0 {
		t.Fatalf("second upgrade: %d\n%s%s", code, out, errOut)
	}
	third := s.status().PID
	if third == second {
		t.Fatalf("the second upgrade kept pid %d", third)
	}

	// The process the supervisor follows is killed (a crash): the server is started again.
	time.Sleep(300 * time.Millisecond)
	if err := syscall.Kill(third, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	var fourth int
	for time.Now().Before(deadline) {
		if code, out, _ := runCLI("status", "--json", "--control", s.sock); code == 0 {
			var st control.Status
			if json.Unmarshal([]byte(out), &st) == nil && st.PID != 0 && st.PID != third {
				fourth = st.PID
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if fourth == 0 {
		t.Fatalf("the supervisor did not start the server again after a crash\n%s", s.output())
	}

	// A clean stop ends the supervisor, with exit code 0.
	if code, _, errOut := runCLI("stop", "--control", s.sock); code != 0 {
		t.Fatalf("stop: %d %s", code, errOut)
	}
	select {
	case code := <-s.exited:
		s.exited <- code
		if code != 0 {
			t.Errorf("the supervisor exited with %d after a clean stop", code)
		}
	case <-time.After(20 * time.Second):
		t.Errorf("the supervisor did not end after a clean stop\n%s", s.output())
	}
}
