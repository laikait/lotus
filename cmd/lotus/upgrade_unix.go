//go:build linux || freebsd

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/handoff"
)

// Binary upgrade (docs/architecture/binary-upgrade.md): the running process starts the new binary with its listening
// sockets, waits until the new one has loaded everything, lets it serve, and then finishes its own running requests
// and exits. Until the new process says it serves, the old one keeps every socket and can call the upgrade off.

const (
	upgradeCheckTimeout    = 60 * time.Second // the new binary's `config validate`
	upgradePreparedTimeout = 90 * time.Second // the new process loads the configuration and binds what is new
	upgradeActiveTimeout   = 30 * time.Second // after commit, until the new process serves
	upgradeH3Grace         = 2 * time.Second  // HTTP/3 requests running at the switch get this long to finish
	upgradeStopWait        = 10 * time.Second // a called-off new process gets this long to exit by itself
)

// upgradeSignal delivers SIGUSR2, which starts an upgrade with the default binary.
func upgradeSignal() (<-chan os.Signal, func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGUSR2)
	return c, func() { signal.Stop(c) }
}

// upgradeBlocked says why the service manager in use can't follow an upgrade, or "" when it can. The process that a
// manager watches exits at the end of an upgrade: a manager that does not learn the new process ID would take that
// for the end of the service (systemd stops what is left, FreeBSD's daemon -r starts a second copy).
func upgradeBlocked() string {
	if os.Getenv("LOTUS_SUPERVISOR") == "daemon" {
		return "this service is run by daemon -r (an old rc.d script), which can't follow a new process: install the current script (lotus service install --force) and restart once, or use: service lotus restart"
	}
	if os.Getenv("INVOCATION_ID") != "" && os.Getenv("NOTIFY_SOCKET") == "" {
		return "the systemd unit is Type=simple, so systemd can't be told the new process ID; install the current unit " +
			"(lotus service install, or the package's lotus.service: Type=notify) and restart once, or use: systemctl restart lotus"
	}
	return ""
}

func (a *app) upgrade(p control.UpgradeParams) (control.UpgradeResult, *control.Error) {
	if why := upgradeBlocked(); why != "" {
		return control.UpgradeResult{}, control.NewError(control.CodeNotSupported, why, nil)
	}
	if a.takingOver.Load() {
		return control.UpgradeResult{}, control.NewError(control.CodeReloadInProgress,
			"this process is still taking over from the one it replaces; try again in a moment", nil)
	}
	if !a.reloadMu.TryLock() {
		return control.UpgradeResult{}, control.NewError(control.CodeReloadInProgress, "a reload or an upgrade is already in progress", nil)
	}
	// A stop that arrives meanwhile waits for the outcome (runServerWith), so that it neither shuts down sockets the
	// new process is about to use nor removes the control socket's file under it.
	a.upgradeMu.Lock()
	defer a.upgradeMu.Unlock()
	keep := false // reloadMu stays locked: the upgrade went through (this process is retiring), or a rollback is pending
	defer func() {
		if !keep {
			a.reloadMu.Unlock()
		}
	}()
	if a.stopping {
		return control.UpgradeResult{}, control.NewError(control.CodeNotSupported, "the server is stopping", nil)
	}

	bin := p.Binary
	if bin == "" {
		bin = a.exe
	}
	if !filepath.IsAbs(bin) {
		return control.UpgradeResult{}, control.NewError(control.CodeInvalidParams, "the binary path must be absolute: "+bin, nil)
	}
	if fi, err := os.Stat(bin); err != nil {
		return control.UpgradeResult{}, control.NewError(control.CodeInvalidParams, "the new binary: "+err.Error(), nil)
	} else if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return control.UpgradeResult{}, control.NewError(control.CodeInvalidParams, "the new binary is not an executable file: "+bin, nil)
	}
	a.mu.Lock()
	path := a.path
	a.mu.Unlock()

	a.log.Info("upgrade: checking the configuration with the new binary", "binary", bin, "config", path)
	ver, cerr := a.checkWithBinary(bin, path)
	if cerr != nil {
		a.log.Error("upgrade refused; the running binary keeps serving", "reason", cerr.Message)
		return control.UpgradeResult{}, cerr
	}

	out := a.startSuccessor(bin, path)
	if out.retire {
		keep = true            // stopping: no reload or upgrade any more
		a.lostSuccessor = true // under upgradeMu: the stop applies it even if another stop request came first
		a.log.Error("upgrade failed after systemd took the new process; this process stops", "reason", out.err.Message)
		select {
		case a.stop <- stopRequest{graceful: true, timeout: shutdownTimeout, failed: true}:
		default:
		}
		return control.UpgradeResult{}, out.err
	}
	if out.err != nil {
		keep = out.pending
		a.log.Error("upgrade called off; the running binary keeps serving", "reason", out.err.Message)
		return control.UpgradeResult{}, out.err
	}
	keep = true
	a.handedOver.Store(true)
	a.log.Info("upgrade: the new binary serves", "new_pid", out.pid, "version", ver)
	if a.ctlLn != nil {
		if ul, ok := a.ctlLn.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false) // the new process answers on the same file now
		}
		a.ctlLn.Close() // new control connections (lotus status right after this) reach the new process only
	}
	// Only now, with this control socket closed, may the new process answer control commands (and so start an
	// upgrade of its own).
	if err := out.hs.Send(handoff.MsgHandover); err != nil {
		a.log.Warn("upgrade: could not tell the new process to take the control socket; it takes it after a wait", "error", err)
	}
	out.hs.Close()
	select {
	case a.stop <- stopRequest{graceful: true, timeout: shutdownTimeout, upgraded: true}:
	default: // a stop is already on its way
	}
	return control.UpgradeResult{OldPID: os.Getpid(), NewPID: out.pid, Binary: bin, Version: ver}, nil
}

// checkWithBinary runs the new binary's `config validate` on the configuration, and returns its version.
func (a *app) checkWithBinary(bin, path string) (string, *control.Error) {
	ctx, cancel := context.WithTimeout(context.Background(), upgradeCheckTimeout)
	defer cancel()
	args := []string{"config", "validate", "--json"}
	if a.insecure {
		args = append(args, "--insecure-includes")
	}
	var out, errOut bytes.Buffer
	cmd := preflight(ctx, bin, append(args, path)...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := runPreflight(cmd)
	var rep validateReport
	if jerr := json.Unmarshal(out.Bytes(), &rep); jerr != nil || runErr != nil || !rep.Valid {
		if jerr != nil || len(rep.Diagnostics) == 0 {
			msg := strings.TrimSpace(errOut.String())
			if msg == "" && runErr != nil {
				msg = runErr.Error()
			}
			return "", control.NewError(control.CodeConfigInvalid, "the new binary could not check the configuration: "+firstLine(msg), nil)
		}
		return "", control.NewError(control.CodeConfigInvalid, "the new binary refuses the configuration",
			map[string]any{"diagnostics": rep.Diagnostics})
	}
	vctx, vcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer vcancel()
	var v bytes.Buffer
	vcmd := preflight(vctx, bin, "version")
	vcmd.Stdout = &v
	if err := runPreflight(vcmd); err != nil {
		return "", control.NewError(control.CodeInvalidParams, "the new binary does not answer `version`: "+err.Error(), nil)
	}
	return strings.TrimSpace(v.String()), nil
}

// preflight is a short command of the new binary. It runs in its own process group, which is killed as a whole when
// ctx ends, and Wait gives up on its output soon after: a program that leaves a child holding the output open must not
// keep the upgrade (and the reload lock) waiting. runPreflight kills what is left of the group in every case.
func preflight(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// runPreflight runs cmd, then kills the rest of its process group: when the program exits while a child of its holds
// the output open, Wait returns after WaitDelay without calling Cancel, and the child would live on.
func runPreflight(cmd *exec.Cmd) error {
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH when the group is already gone
	}
	return err
}

// successorOutcome is the result of startSuccessor. On success hs is the open handshake, for the handover message.
// pending says that a rollback could not finish yet: the new process has not exited, so HTTP/3 stays paused and the
// reload lock held until a background wait sees it exit.
//
// retire says that this process must stop even though the upgrade failed: the new process exited after systemd was
// told it is the main one.
type successorOutcome struct {
	pid     int
	hs      *handoff.Sync
	pending bool
	retire  bool
	err     *control.Error
}

// startSuccessor starts the new binary with the sockets, and returns its process ID once it serves. On any failure
// the new process is stopped and this one serves on as before.
func (a *app) startSuccessor(bin, path string) successorOutcome {
	fail := func(code int, msg string) successorOutcome {
		return successorOutcome{err: control.NewError(code, msg, nil)}
	}
	internal := func(what string, err error) successorOutcome {
		return fail(control.CodeInternal, what+": "+err.Error())
	}
	exports, err := a.srv.ExportSockets()
	if err != nil {
		return internal("passing the sockets", err)
	}
	defer func() {
		for _, e := range exports {
			e.File.Close() // the new process has its own copies once it started
		}
	}()
	for _, extra := range []struct {
		kind, addr string
		ln         net.Listener
	}{{handoff.KindAdmin, a.admAddr, a.admRaw}, {handoff.KindControl, a.ctlPath, a.ctlLn}} {
		if extra.ln == nil {
			continue
		}
		f, err := extra.ln.(interface{ File() (*os.File, error) }).File()
		if err != nil {
			return internal("passing the "+extra.kind+" socket", err)
		}
		exports = append(exports, handoff.Export{Key: handoff.Key{Kind: extra.kind, Addr: extra.addr}, File: f})
	}
	sync, childEnd, err := handoff.NewSyncPair()
	if err != nil {
		return internal("upgrade handshake", err)
	}
	keepSync := false
	defer func() {
		if !keepSync {
			sync.Close()
		}
	}()
	manifest, files, err := handoff.Encode(exports, 3)
	if err != nil {
		childEnd.Close()
		return internal("passing the sockets", err)
	}
	files = append(files, childEnd)

	args := []string{"start", "-config", path}
	if a.insecure {
		args = append(args, "--insecure-includes")
	}
	env := append(withoutUpgradeEnv(os.Environ()),
		handoff.EnvSockets+"="+manifest,
		handoff.EnvSync+"="+strconv.Itoa(3+len(files)-1))
	proc, err := startWithFiles(bin, append([]string{bin}, args...), env, files)
	childEnd.Close()
	if err != nil {
		return internal("starting the new binary", err)
	}
	pid := proc.Pid
	exited := watchExit(proc) // not reaped: see waitexit_linux.go
	a.log.Info("upgrade: new binary started", "pid", pid, "sockets", len(exports))

	// Called off before commit: the new process has accepted nothing. Closing the handshake makes it exit by itself
	// (and stop any php-cgi it started); it is killed if it does not. Nothing here waits on it: it has no HTTP/3.
	callOff := func(why string) successorOutcome {
		reapLater(proc, exited)
		sync.Close()
		select {
		case <-exited:
		case <-time.After(upgradeStopWait):
			killTree(proc)
		}
		return fail(control.CodeInternal, why)
	}
	if err := sync.Expect(handoff.MsgPrepared, upgradePreparedTimeout); err != nil {
		return callOff("the new binary did not start (see its messages in the log): " + err.Error())
	}

	// HTTP/3: only one process may read a UDP socket. Copies of every UDP socket are made first, so that HTTP/3 can
	// start again here if the upgrade is called off after this point.
	resume, release, err := a.srv.PauseHTTP3(upgradeH3Grace)
	if err != nil {
		return callOff("the HTTP/3 sockets could not be kept for a rollback: " + err.Error())
	}
	// takeBack stops a new process that may already serve, and waits until it has exited (it may be reading the UDP
	// sockets) before this process answers HTTP/3 again. systemd still has this process as the main one. The wait is
	// bounded: if the process has not exited even after SIGKILL, the rest happens in the background and the reload
	// lock stays held (no reload or upgrade) until then.
	takeBack := func(why string) successorOutcome {
		reapLater(proc, exited)
		_ = proc.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(shutdownTimeout + upgradeStopWait):
			killTree(proc)
			select {
			case <-exited:
			case <-time.After(upgradeStopWait):
				a.log.Error("upgrade: the new process has not exited after SIGKILL; HTTP/3 stays off and reloads wait until it does",
					"pid", pid)
				go func() {
					<-exited
					// Decided under upgradeMu, which a stop takes before it shuts the server down: HTTP/3 starts
					// again only if the stop has not begun, and the stop then finds it running.
					a.upgradeMu.Lock()
					if a.stopping {
						release()
					} else if rerr := resume(); rerr != nil {
						a.log.Error("upgrade: HTTP/3 could not be started again; restart the service to get it back", "error", rerr)
					}
					a.upgradeMu.Unlock()
					a.reloadMu.Unlock()
					a.log.Info("upgrade: the new process has exited; the rollback is complete", "pid", pid)
				}()
				out := fail(control.CodeInternal, why+" (the rollback finishes when the new process has exited)")
				out.pending = true
				return out
			}
		}
		if rerr := resume(); rerr != nil {
			a.log.Error("upgrade: HTTP/3 could not be started again; restart the service to get it back", "error", rerr)
		}
		return fail(control.CodeInternal, why)
	}
	err = sync.Send(handoff.MsgCommit)
	if err == nil {
		err = sync.Expect(handoff.MsgActive, upgradeActiveTimeout)
	}
	if err != nil {
		return takeBack("the new binary did not start serving: " + err.Error())
	}
	// systemd: the new process becomes the main one only now that it serves, so that a new process that failed
	// before is just a child that exited. With NotifyAccess=main only the main process may say this, and it must be
	// processed before this process exits (or systemd would take the exit for the end of the service): the barrier
	// waits until systemd has handled it. Once the line is out, systemd has most likely taken the new process: going
	// back then would stop the process systemd watches, so a failed confirmation is only logged.
	// Asked before the line is sent too: the answer after it counts only if the manager asked is the one that has
	// this process as the main one (systemctl reached it, and it is the manager the notify socket belongs to).
	checkable := false
	if os.Getenv("NOTIFY_SOCKET") != "" {
		before, qerr := systemdMainPID()
		checkable = qerr == nil && before == os.Getpid()
		if !checkable {
			a.log.Warn("upgrade: systemd can't be asked for the service's main process; the new one is not checked",
				"error", qerr, "main_pid", before)
		}
	}
	// A supervisor (lotus supervise, FreeBSD's rc.d) learns the new process ID the same way: it follows the process
	// from now on. As with systemd there is no going back after it has been told.
	supervised := false
	if os.Getenv("LOTUS_SUPERVISOR_SOCK") != "" {
		if err := superviseMainPID(pid); err != nil {
			return takeBack("could not give the new process ID to the supervisor: " + err.Error())
		}
		supervised = true
	}
	published, err := sdNotifyMainPID(pid)
	if supervised {
		published, err = true, nil
	}
	if err != nil && !published {
		return takeBack("could not give the new process ID to systemd: " + err.Error())
	}
	if err != nil && !checkable {
		a.log.Warn("upgrade: systemd was told the new process ID but did not confirm it; check: systemctl status lotus",
			"error", err)
	}
	if published && checkable {
		// The barrier says systemd has handled the line, not that it accepted it: ask which process it watches.
		mainPID, qerr := systemdMainPID()
		switch {
		case err == nil && qerr == nil && mainPID == os.Getpid():
			// Refused: systemd still has this process as the main one.
			return takeBack("systemd did not take the new process as the service's main process")
		case err != nil:
			a.log.Warn("upgrade: systemd was told the new process ID but did not confirm it; check: systemctl status lotus",
				"error", err)
		case qerr != nil:
			a.log.Warn("upgrade: could not ask systemd for the main process; check: systemctl status lotus", "error", qerr)
		case mainPID != pid:
			a.log.Warn("upgrade: systemd has another main process than the new one; check: systemctl status lotus",
				"main_pid", mainPID, "new_pid", pid)
		}
	}
	select {
	case <-exited:
		if !published {
			return takeBack("the new binary exited right after it started serving")
		}
		// systemd has (most likely) taken the new process as the main one and sees it exit. This process can't
		// become the main one again: it stops too, with an error exit code, so that the ports are free when the
		// service starts again (Restart=on-failure, if systemd still counts this process as the main one).
		release()
		return successorOutcome{retire: true, err: control.NewError(control.CodeInternal,
			"the new binary exited right after systemd took it as the main process; systemd restarts the service "+
				"(see: journalctl -u lotus)", map[string]any{"server_stops": true})}
	default:
	}
	release()
	keepSync = true
	return successorOutcome{pid: pid, hs: sync}
}

// startWithFiles starts bin with the standard streams of this process and files as descriptors 3, 4, ...
//
// Not exec.Cmd or os.StartProcess: they take each file's descriptor with (*os.File).Fd, which puts the socket into
// blocking mode. That mode belongs to the socket, not to one descriptor, so this process's own listeners would block
// in accept(2) inside the kernel, where closing them at the end of the drain can't wake them: the old process would
// not exit until another connection came in. The descriptors are read through SyscallConn instead, which leaves the
// mode alone. The files stay open (and their numbers valid) until the call returns.
func startWithFiles(bin string, argv, env []string, files []*os.File) (*os.Process, error) {
	fds := []uintptr{0, 1, 2} // the same journal or log as this process
	for _, f := range files {
		rc, err := f.SyscallConn()
		if err != nil {
			return nil, err
		}
		var fd uintptr
		if err := rc.Control(func(x uintptr) { fd = x }); err != nil {
			return nil, err
		}
		fds = append(fds, fd)
	}
	pid, err := syscall.ForkExec(bin, argv, &syscall.ProcAttr{Env: env, Files: fds})
	if err != nil {
		return nil, err
	}
	return os.FindProcess(pid)
}

// withoutUpgradeEnv drops upgrade variables a process might still carry.
func withoutUpgradeEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if strings.HasPrefix(kv, handoff.EnvSockets+"=") || strings.HasPrefix(kv, handoff.EnvSync+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
