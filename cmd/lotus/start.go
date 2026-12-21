package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/handoff"
	"github.com/laikait/lotus/internal/logging"
	"github.com/laikait/lotus/internal/server"
)

// Exit codes (docs/architecture/control-protocol.md §5).
const (
	exitNotSupported = 6  // the configuration uses a feature that isn't implemented yet
	exitRuntime      = 10 // the server could not start, or stopped because of an error
	exitRestart      = 11 // the web admin asked for a restart: the server stopped on purpose and a service manager starts it again
)

// upgradeCommitWait is how long a new binary started by an upgrade waits for the old process to let it serve.
const upgradeCommitWait = 60 * time.Second

// upgradeHandoverWait is how often such a binary, once it serves and while it waits for the old process to give up
// the control socket, logs that it is still waiting.
const upgradeHandoverWait = 60 * time.Second

// shutdownTimeout is how long running requests get to finish on shutdown.
const shutdownTimeout = 30 * time.Second

// defaultConfigPath is where lotus looks for its configuration when -config is not given.
func defaultConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramFiles")
		if base == "" {
			base = `C:\Program Files`
		}
		return filepath.Join(base, "Lotus", "main.conf")
	case "freebsd", "openbsd", "netbsd", "dragonfly":
		return "/usr/local/etc/lotus/main.conf"
	}
	return "/etc/lotus/main.conf"
}

// cmdStart runs the server in the foreground until it receives SIGINT or
// SIGTERM, and reloads its configuration on SIGHUP (Unix). `lotus reload` and
// `lotus stop` do the same through the control channel, which also works on
// Windows. Service managers (systemd, the Windows service control manager,
// rc.d) are responsible for running it in the background.
func cmdStart(args []string, stdout, stderr io.Writer) int {
	if code, ok := runAsService(args, stdout, stderr); ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// SIGHUP is never delivered on Windows.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	reloads := make(chan struct{}, 1)
	go func() {
		for range hup {
			select {
			case reloads <- struct{}{}:
			default: // a reload is already waiting; one more would do the same
			}
		}
	}()
	upgrades, stopUpgrades := upgradeSignal() // SIGUSR2 on Linux and FreeBSD
	defer stopUpgrades()
	return runServerWith(ctx, args, stdout, stderr, nil, reloads, upgrades)
}

// runStart is runServer without reloads.
func runStart(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(map[string]net.Addr)) int {
	return runServer(ctx, args, stdout, stderr, ready, nil)
}

// runServer starts the server and runs it until ctx ends or a stop is
// requested. Each value received on reloads makes it re-read the configuration
// file and switch to it; ready, if not nil, is called once the listeners are
// bound.
func runServer(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(map[string]net.Addr), reloads <-chan struct{}) int {
	return runServerWith(ctx, args, stdout, stderr, ready, reloads, nil)
}

// runServerWith is runServer that also starts a binary upgrade for each value received on upgrades.
//
// When this process is the new binary of an upgrade (docs/architecture/binary-upgrade.md), it takes the listening
// sockets of the old one instead of binding them, tells the old one when everything is ready, and starts serving
// only when the old one says so.
func runServerWith(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(map[string]net.Addr), reloads <-chan struct{}, upgrades <-chan os.Signal) int {
	reopens, stopReopens := reopenSignal() // SIGUSR1 on Unix: reopen the log files
	defer stopReopens()
	fs := flag.NewFlagSet("lotus start", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "configuration file (default "+defaultConfigPath()+")")
	fs.StringVar(cfgPath, "c", "", "shorthand for -config")
	insecure := fs.Bool("insecure-includes", false, "skip permission checks on included files (development only)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lotus start [-config FILE] [--insecure-includes]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitUsage
	}
	path := *cfgPath
	if path == "" {
		path = defaultConfigPath()
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}

	// Under systemd, from the start: reading the configuration may already be slow. Not in a process started by an
	// upgrade, which never says READY=1 (the old process makes it the main one).
	stopExtending := func() {}
	if os.Getenv(handoff.EnvSync) == "" {
		stopExtending = extendStartTimeout()
	}
	defer stopExtending()

	res, diags := config.Check(path, loader.Options{InsecureIncludes: *insecure})
	if res == nil {
		for _, d := range diags {
			printDiagnostic(stderr, d)
		}
		fmt.Fprintf(stderr, "%s: configuration is invalid; not starting\n", path)
		return exitInvalidConfig
	}
	for _, d := range diags { // warnings
		printDiagnostic(stderr, d)
	}
	cfg := res.Config

	// Started by an upgrade: the sockets of the old process, and the handshake with it.
	inherited, err := handoff.FromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "lotus: upgrade: %v\n", err)
		return exitRuntime
	}
	hs, err := handoff.SyncFromEnv()
	if err != nil {
		inherited.Close()
		fmt.Fprintf(stderr, "lotus: upgrade: %v\n", err)
		return exitRuntime
	}
	oldPID := 0 // the old process, which started this one
	if hs != nil {
		oldPID = os.Getppid()
		defer hs.Close() // the old process sees the end of the handshake, also when this one fails (Close twice is fine)
	}

	rt := newRuntimeSettings()
	rt.apply(cfg.Runtime.MaxProcs, cfg.Runtime.MemoryLimit)

	log := logging.NewErrorLogger(stderr, "server")
	srv, err := server.New(cfg, server.Options{Logger: log, Stdout: stdout, Stderr: stderr, Inherited: inherited})
	if err != nil {
		inherited.Close()
		var unsupported *server.UnsupportedError
		if errors.As(err, &unsupported) {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitNotSupported
		}
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitRuntime
	}
	// Runs last (also after the admin and the control channel are closed, and on every early return): what was
	// recorded is written, at most two seconds more.
	defer srv.Audit().Close(2 * time.Second)

	a := &app{
		path: path, insecure: *insecure, srv: srv, rt: rt, log: log, stderr: stderr,
		started: time.Now(), res: res, stop: make(chan stopRequest, 1),
	}
	// The path this binary was started from: an upgrade runs the file now there (a package replaces it in place).
	// Taken now because on Linux the running file's own name gets " (deleted)" once it is replaced.
	if exe, err := os.Executable(); err == nil {
		a.exe = exe
	}

	// The control socket is opened before the listeners so that a bad explicit
	// path fails the start instead of leaving a half-working server.
	ctl, serveControl, err := a.openControl(cfg, inherited)
	if err != nil {
		inherited.Close()
		fmt.Fprintf(stderr, "lotus: control channel: %v\n", err)
		_ = srv.Shutdown(context.Background())
		return exitRuntime
	}
	var adm io.Closer // the web admin, when the configuration has an admin block
	closeControl := func() {
		if ctl != nil {
			ctl.Close()
		}
		if adm != nil {
			adm.Close()
		}
	}

	if err := srv.Prepare(); err != nil {
		inherited.Close()
		closeControl()
		_ = srv.Shutdown(context.Background())
		fmt.Fprintf(stderr, "lotus: cannot start: %v\n", err)
		return exitRuntime
	}
	var serveAdmin func()
	if adm, serveAdmin, err = a.openAdmin(cfg, inherited); err != nil {
		inherited.Close()
		closeControl()
		srv.Release()
		fmt.Fprintf(stderr, "lotus: admin: %v\n", err)
		return exitRuntime
	}
	// Sockets of the old process that this configuration does not use.
	for _, k := range inherited.Remaining() {
		log.Info("upgrade: an inherited socket is not used by this configuration; closing it", "socket", k.String())
	}
	inherited.Close()
	if hs != nil {
		err := hs.Send(handoff.MsgPrepared)
		if err == nil {
			err = hs.Expect(handoff.MsgCommit, upgradeCommitWait)
		}
		if err != nil {
			closeControl()
			srv.Release()
			fmt.Fprintf(stderr, "lotus: upgrade called off before this process served: %v\n", err)
			return exitRuntime
		}
	}
	if err := srv.Activate(); err != nil {
		closeControl()
		srv.Release()
		fmt.Fprintf(stderr, "lotus: cannot start: %v\n", err)
		return exitRuntime
	}
	if serveAdmin != nil {
		serveAdmin()
	}
	if hs == nil {
		if serveControl != nil {
			serveControl()
		}
		// In an upgrade the old process makes this one the main process instead, once it serves.
		stopExtending()
		if err := sdNotify("READY=1"); err != nil {
			log.Warn("could not tell systemd that the server is ready", "error", err)
		}
	} else {
		// The control socket is answered only once the old process has closed its own and systemd knows this one
		// (the handover message): until then a command could reach either process, and an upgrade started here
		// could not be undone if the old process still calls this one off.
		a.takingOver.Store(true)
		if err := hs.Send(handoff.MsgActive); err != nil {
			log.Warn("upgrade: could not tell the old process that this one serves", "error", err)
		}
		log.Info("upgrade: serving with the sockets of the old process", "pid", os.Getpid())
		go a.awaitHandover(hs, oldPID, serveControl)
	}
	log.Info("started", "config", path, "sites", len(cfg.Sites), "listeners", len(cfg.Listeners))
	if ready != nil {
		ready(srv.Addrs())
	}

	code := exitOK
	timeout := shutdownTimeout
	graceful := true
	upgraded := false
wait:
	for {
		select {
		case <-ctx.Done():
			log.Info("shutting down", "timeout", shutdownTimeout.String())
			break wait
		case req := <-a.stop:
			graceful, timeout = req.graceful, req.timeout
			if req.restart {
				code = exitRestart
			}
			if req.failed {
				code = exitRuntime
			}
			upgraded = req.upgraded
			if req.upgraded {
				log.Info("upgrade: the new binary serves; finishing running requests", "timeout", timeout.String())
			} else {
				log.Info("stop requested through the control channel", "graceful", graceful, "timeout", timeout.String())
			}
			break wait
		case err := <-srv.Errors():
			log.Error("a listener stopped unexpectedly", "error", err)
			code = exitRuntime
			break wait
		case <-upgrades:
			go func() {
				res, uerr := a.upgrade(control.UpgradeParams{})
				auditSignal(srv.Audit(), "server.upgrade", uerr)
				if uerr != nil {
					log.Error("upgrade (SIGUSR2) did not complete; the running binary keeps serving", "reason", uerr.Message)
					return
				}
				log.Info("upgrade (SIGUSR2) done", "new_pid", res.NewPID, "binary", res.Binary)
			}()
		case <-reloads:
			_, rerr := a.reload("")
			auditSignal(srv.Audit(), "config.reload", rerr)
			if rerr != nil {
				log.Error("reload did not complete", "reason", rerr.Message)
			}
		case <-reopens:
			_, rerr := a.ReopenLogs()
			auditSignal(srv.Audit(), "logs.reopen", rerr)
			if rerr != nil {
				log.Error("reopening the log files (SIGUSR1) did not complete", "reason", rerr.Message)
			}
		}
	}

	// An upgrade in progress finishes first: if it went through, this process hands over instead of just stopping.
	a.upgradeMu.Lock()
	a.stopping = true // no upgrade starts after this point
	if a.handedOver.Load() {
		upgraded, graceful, timeout, code = true, true, shutdownTimeout, exitOK
	}
	if a.lostSuccessor {
		code = exitRuntime // the new process systemd watched has exited: so that Restart=on-failure applies
	}
	a.upgradeMu.Unlock()
	// No new commands while shutting down. Closed alongside the shutdown, not before it: Close waits for running
	// commands (a certificate renewal can take a minute), and the site listeners must stop accepting at once.
	// The control channel and the admin are closed apart, so that neither waits for the other's running requests.
	var closing sync.WaitGroup
	for _, c := range []io.Closer{ctl, adm} {
		if c == nil {
			continue
		}
		closing.Add(1)
		go func() {
			defer closing.Done()
			c.Close()
		}()
	}
	defer func() {
		done := make(chan struct{})
		go func() { closing.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second): // a command still running ends with the process
		}
	}()
	if !graceful {
		timeout = time.Millisecond // close the connections that are left almost at once
	}
	if !upgraded {
		superviseBye() // a supervisor (lotus supervise) must not start the server again
	}
	srv.BeginShutdown() // a reload in progress finishes first, before the deadline starts (the sites keep serving)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	shutdown := srv.Shutdown
	if upgraded {
		shutdown = srv.ShutdownAfterHandover // answer every request this process accepted before the new one took over
	}
	if err := shutdown(shutdownCtx); err != nil && graceful {
		log.Error("shutdown did not finish cleanly", "error", err)
		if code == exitOK {
			code = exitRuntime
		}
	}
	log.Info("stopped")
	return code
}

// runtimeSettings applies the runtime block of the configuration, and can
// return to Go's defaults when a setting is removed.
type runtimeSettings struct {
	defaultProcs int
}

func newRuntimeSettings() *runtimeSettings {
	return &runtimeSettings{defaultProcs: runtime.GOMAXPROCS(0)}
}

// apply sets GOMAXPROCS and the soft memory limit; 0 means "the default".
func (r *runtimeSettings) apply(maxProcs int, memoryLimit int64) {
	if maxProcs <= 0 {
		maxProcs = r.defaultProcs
	}
	if maxProcs != runtime.GOMAXPROCS(0) {
		runtime.GOMAXPROCS(maxProcs)
	}
	if memoryLimit <= 0 {
		memoryLimit = math.MaxInt64
	}
	if memoryLimit != debug.SetMemoryLimit(-1) {
		debug.SetMemoryLimit(memoryLimit)
	}
}

// awaitHandover runs in a process started by an upgrade, once it serves: it answers control commands (and may start
// an upgrade of its own) only after the old process has closed its control socket and said so. Until then the old
// process can still call this upgrade off, and a command could reach either process.
//
// The handshake closing without the message means one of two things. The old process called the upgrade off: it has
// sent SIGTERM first, so this process is stopping and does nothing more. Or the old process ended (it crashed or was
// killed): this process then serves alone and takes the control socket. They are told apart by the parent process,
// which changes when the old process is gone.
func (a *app) awaitHandover(hs *handoff.Sync, oldPID int, serveControl func()) {
	defer hs.Close()
	for {
		err := hs.Expect(handoff.MsgHandover, upgradeHandoverWait)
		if err == nil {
			break
		}
		if errors.Is(err, handoff.ErrTimeout) {
			a.log.Warn("upgrade: still waiting for the old process to hand over the control socket", "old_pid", oldPID)
			continue
		}
		if !parentGone(oldPID, 5*time.Second) {
			a.log.Warn("upgrade: the old process called the upgrade off; this process stops", "reason", err)
			return
		}
		a.log.Warn("upgrade: the old process ended before it handed over; this process takes the control socket",
			"old_pid", oldPID)
		break
	}
	if serveControl != nil {
		serveControl() // does nothing if the control channel has been closed meanwhile (shutdown)
	}
	a.takingOver.Store(false)
}

// parentGone says whether the parent process oldPID has exited, waiting up to wait for the kernel to give this process
// a new parent (the handshake socket closes as a process exits, just before that).
func parentGone(oldPID int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if os.Getppid() != oldPID {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// extendStartTimeout keeps systemd's start deadline (TimeoutStartSec, 90 s by default) from ending a start that takes
// longer, for example one that starts many managed PHP pools one after another: until stop is called it asks systemd
// for another minute every 20 seconds. The unit is Type=notify, so the start lasts until READY=1; the earlier
// Type=simple unit had no such deadline at all, and this keeps it that way. It does nothing outside systemd.
func extendStartTimeout() (stop func()) {
	if os.Getenv("NOTIFY_SOCKET") == "" {
		return func() {}
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			_ = sdNotify("EXTEND_TIMEOUT_USEC=60000000")
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-finished // no extension is sent after this returns (READY=1 follows)
	}
}

// auditSignal records an operation a Unix signal started (SIGHUP, SIGUSR1, SIGUSR2) in the audit log.
func auditSignal(l *audit.Log, event string, rerr *control.Error) {
	rec := audit.Record{Event: event, Channel: audit.ChannelSignal, Outcome: audit.Success}
	if rerr != nil {
		rec.Outcome, rec.Reason = audit.Failed, "code_"+strconv.Itoa(rerr.Code)
	}
	l.Operator(rec)
}
