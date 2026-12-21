package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/laikait/lotus/internal/acme"
	"github.com/laikait/lotus/internal/cache"
	"github.com/laikait/lotus/internal/config"
	"github.com/laikait/lotus/internal/config/diag"
	"github.com/laikait/lotus/internal/config/loader"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/handoff"
	"github.com/laikait/lotus/internal/server"
	"github.com/laikait/lotus/pkg/version"
)

// stopRequest is a request to shut down, from a signal or the control channel.
type stopRequest struct {
	graceful bool
	timeout  time.Duration
	restart  bool // exit with exitRestart afterwards, so that a service manager starts the server again
	upgraded bool // a new binary took over the sockets (binary upgrade); this process finishes and exits with 0
	failed   bool // stop with an error exit code (an upgrade failed after systemd took the new process)
}

// app is a running server plus what is needed to reload and control it. It
// implements control.Backend.
type app struct {
	path     string // the configuration file; a successful reload from another file replaces it
	insecure bool
	srv      *server.Server
	rt       *runtimeSettings
	log      *slog.Logger
	stderr   interface{ Write([]byte) (int, error) }
	started  time.Time

	reloadMu sync.Mutex // held for a whole reload: read, check, switch
	mu       sync.Mutex // guards path and res
	res      *config.Result

	stop chan stopRequest

	// For binary upgrade (upgrade_unix.go).
	exe     string       // the path this binary was started from
	ctlLn   net.Listener // the control socket; nil when the channel is off
	ctlPath string
	admRaw  net.Listener // the admin's TCP socket before the connection limit and TLS; nil without an admin
	admAddr string
	// upgradeMu is held while an upgrade runs; handedOver is set when a new binary took over the sockets. stopping
	// (guarded by upgradeMu) is set when the process has begun to stop: no upgrade starts after that.
	upgradeMu  sync.Mutex
	handedOver atomic.Bool
	stopping   bool
	// lostSuccessor (guarded by upgradeMu) is set when the new process exited after systemd was told it is the main
	// one: this process stops with an error exit code, whatever asked it to stop.
	lostSuccessor bool
	// takingOver is set while this process, started by an upgrade, waits for the old one to hand over: it starts no
	// upgrade of its own until then.
	takingOver atomic.Bool
}

var _ control.Backend = (*app)(nil)

// reload re-reads the configuration (from path, or the current file when
// path is empty) and switches to it. On any failure the running configuration
// stays. The error is a control error so the control channel can return it as
// it is; callers that only log it use its message.
func (a *app) reload(path string) (control.ReloadResult, *control.Error) {
	if !a.reloadMu.TryLock() {
		return control.ReloadResult{}, control.NewError(control.CodeReloadInProgress, "a reload is already in progress", nil)
	}
	defer a.reloadMu.Unlock()

	a.mu.Lock()
	current := a.path
	a.mu.Unlock()
	if path == "" {
		path = current
	} else if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}

	a.log.Info("reloading configuration", "config", path)
	res, diags := config.Check(path, loader.Options{InsecureIncludes: a.insecure})
	for _, d := range diags {
		printDiagnostic(a.stderr, d)
	}
	if res == nil {
		a.log.Error("reload refused: the configuration is invalid; the running configuration was kept", "config", path)
		return control.ReloadResult{}, control.NewError(control.CodeConfigInvalid,
			"the configuration is invalid; the running configuration was kept",
			map[string]any{"diagnostics": diags})
	}
	if err := a.srv.Reload(res.Config); err != nil {
		a.log.Error("reload failed", "error", err)
		return control.ReloadResult{}, control.NewError(control.CodeConfigInvalid, err.Error(), nil)
	}
	a.rt.apply(res.Config.Runtime.MaxProcs, res.Config.Runtime.MemoryLimit)
	a.mu.Lock()
	a.path, a.res = path, res
	a.mu.Unlock()

	out := control.ReloadResult{Generation: a.srv.Generation(), Diagnostics: []json.RawMessage{}, RestartRequired: a.srv.PendingRestart(res.Config)}
	for _, d := range diags {
		if b, err := json.Marshal(d); err == nil {
			out.Diagnostics = append(out.Diagnostics, b)
		}
	}
	return out, nil
}

// Reload implements control.Backend.
func (a *app) Reload(path string) (control.ReloadResult, *control.Error) { return a.reload(path) }

// Upgrade replaces the running binary without dropping connections (Linux and FreeBSD; upgrade_unix.go).
func (a *app) Upgrade(p control.UpgradeParams) (control.UpgradeResult, *control.Error) {
	return a.upgrade(p)
}

// Status implements control.Backend.
func (a *app) Status() control.Status {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	a.mu.Lock()
	path, files := a.path, a.res
	a.mu.Unlock()
	cfg := a.srv.Config()
	pending := []string{}
	if files != nil {
		// What the files ask for, compared with what runs: a reload applied the rest of it and kept these.
		if p := a.srv.PendingRestart(files.Config); p != nil {
			pending = p
		}
	}
	st := control.Status{
		RestartRequired: pending,
		Version:         version.Version,
		PID:             os.Getpid(),
		Started:         a.started,
		Uptime:          time.Since(a.started).Round(time.Second).String(),
		Generation:      a.srv.Generation(),
		ConfigFile:      path,
		Sites:           len(cfg.Sites),
		Goroutines:      runtime.NumGoroutine(),
		MemoryBytes:     m.Alloc,
		Rejected:        a.srv.RejectedConnections(),
		Dropped:         a.srv.DroppedRequests(),
		Listeners:       []control.Listener{},
	}
	addrs := a.srv.Addrs()
	for _, l := range cfg.Listeners {
		addr := l.Address
		if bound, ok := addrs[l.Name]; ok {
			addr = bound.String()
		}
		st.Listeners = append(st.Listeners, control.Listener{Name: l.Name, Address: addr, HTTPS: l.HTTPS})
	}
	return st
}

// Health implements control.Backend.
func (a *app) Health() control.Health {
	h := control.Health{Status: "ok", Checks: []control.HealthCheck{}}
	cfg := a.srv.Config()
	bound := len(a.srv.Addrs())
	check := control.HealthCheck{Name: "listeners", Status: "ok", Detail: fmt.Sprintf("%d of %d listening", bound, len(cfg.Listeners))}
	if bound != len(cfg.Listeners) {
		check.Status, h.Status = "failed", "degraded"
	}
	h.Checks = append(h.Checks, check)
	return h
}

// Sites implements control.Backend.
func (a *app) Sites() []control.Site {
	cfg := a.srv.Config()
	out := make([]control.Site, 0, len(cfg.Sites))
	for _, s := range cfg.Sites {
		aliases, listeners := s.Aliases, s.Listeners
		if aliases == nil {
			aliases = []string{}
		}
		if listeners == nil {
			listeners = []string{}
		}
		out = append(out, control.Site{Name: s.Name, Aliases: aliases, Listeners: listeners, TLS: s.TLS})
	}
	return out
}

// Certificates implements control.Backend.
func (a *app) Certificates() []control.Certificate {
	return toControlCerts(a.srv.Certificates(), time.Now())
}

// certRenewTimeout bounds one renewal. It stays below the admin listener's write timeout, so the page gets an answer.
const certRenewTimeout = 55 * time.Second

// CertRenew implements control.Backend.
func (a *app) CertRenew(domain string) *control.Error {
	ctx, cancel := context.WithTimeout(context.Background(), certRenewTimeout)
	defer cancel()
	err := a.srv.RenewCertificate(ctx, domain)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, acme.ErrNotManaged), errors.Is(err, server.ErrNoACME):
		return control.NewError(control.CodeNotFound, err.Error(), nil)
	case errors.Is(err, acme.ErrRenewedRecently):
		return control.NewError(control.CodeInvalidParams, err.Error(), nil)
	}
	return control.NewError(control.CodeInternal, err.Error(), nil)
}

// CacheStatus implements control.Backend.
func (a *app) CacheStatus(zone string) ([]control.CacheZone, *control.Error) {
	infos, err := a.srv.Caches(zone)
	if err != nil {
		return nil, cacheError(err)
	}
	out := make([]control.CacheZone, 0, len(infos))
	for _, i := range infos {
		out = append(out, control.CacheZone{
			Zone: i.Zone, Entries: i.Entries, Bytes: i.Bytes, MaxBytes: i.MaxBytes, MaxEntrySize: i.MaxEntrySize,
			Hits: i.Hits, Misses: i.Misses, Stale: i.Stale, Bypass: i.Bypass,
			Stored: i.Stored, Evictions: i.Evicted, Purged: i.Purged,
			Revalidated: i.Revalidated, Updating: i.Updating, Refreshes: i.Refreshes, RefreshesSkipped: i.RefreshesSkipped,
			DiskOn: i.Disk.On, DiskEntries: i.Disk.Entries, DiskBytes: i.Disk.Bytes, DiskMaxBytes: i.Disk.Max,
			DiskScanning: i.Disk.Scanning, DiskHits: i.Disk.Hits, DiskWrites: i.Disk.Writes,
			DiskDropped: i.Disk.Dropped, DiskErrors: i.Disk.Errors, DiskCorrupt: i.Disk.Corrupt,
		})
	}
	return out, nil
}

// CachePurge implements control.Backend.
func (a *app) CachePurge(p control.CachePurgeParams) (int, *control.Error) {
	n, err := a.srv.PurgeCache(p.Zone, cache.Match{All: p.All, Host: p.Host, Path: p.Path, Prefix: p.Prefix})
	if err != nil {
		return 0, cacheError(err)
	}
	return n, nil
}

// cacheError maps the server's cache errors to control errors.
func cacheError(err error) *control.Error {
	switch {
	case errors.Is(err, server.ErrNoCacheZone):
		return control.NewError(control.CodeNotFound, err.Error(), nil)
	case errors.Is(err, server.ErrInvalidPurge):
		return control.NewError(control.CodeInvalidParams, err.Error(), nil)
	}
	return control.NewError(control.CodeInternal, err.Error(), nil)
}

// toControlCerts describes the server's certificates for the control channel.
func toControlCerts(infos []server.CertInfo, now time.Time) []control.Certificate {
	out := make([]control.Certificate, 0, len(infos))
	for _, c := range infos {
		domains := c.Domains
		if domains == nil {
			domains = []string{c.Name}
		}
		cert := control.Certificate{
			Name: c.Name, Domains: domains, Issuer: c.Issuer, Managed: c.Source == "acme", Source: c.Source, Site: c.Site,
			Status: control.CertStatus(c.Ready, c.NotAfter, now, control.CertWarnDays*24*time.Hour),
		}
		if c.Ready {
			na := c.NotAfter
			cert.NotAfter = &na
		}
		out = append(out, cert)
	}
	return out
}

// Stop implements control.Backend.
func (a *app) Stop(graceful bool, timeout time.Duration) {
	select {
	case a.stop <- stopRequest{graceful: graceful, timeout: timeout}:
	default: // a stop is already requested
	}
}

// ReopenLogs implements control.Backend.
func (a *app) ReopenLogs() (int, *control.Error) {
	n, err := a.srv.ReopenLogs()
	if err != nil {
		return 0, control.NewError(control.CodeInternal, err.Error(), nil)
	}
	return n, nil
}

// InspectConfig implements control.Backend.
func (a *app) InspectConfig(site string) (json.RawMessage, *control.Error) {
	a.mu.Lock()
	res := a.res
	a.mu.Unlock()
	out, err := res.InspectJSON(site)
	if errors.Is(err, config.ErrNoSuchSite) {
		return nil, control.NewError(control.CodeNotFound, fmt.Sprintf("there is no site named %q", site), nil)
	}
	if err != nil {
		return nil, control.NewError(control.CodeInternal, "could not render the configuration", nil)
	}
	return out, nil
}

// diagnosticsOf extracts the diagnostics from a configuration-invalid error.
func diagnosticsOf(e *control.Error) []diag.Diagnostic {
	var data struct {
		Diagnostics []diag.Diagnostic `json:"diagnostics"`
	}
	if len(e.Data) > 0 {
		_ = json.Unmarshal(e.Data, &data)
	}
	return data.Diagnostics
}

// openControl starts the control channel. With no `control { socket }` in the
// configuration it uses the platform default, and a failure there only
// disables the channel (with a warning): a development server shouldn't need
// /run/lotus. A path the administrator chose that doesn't work is an error.
// The returned closer is nil when the channel is off. Nothing is answered until serve is called.
//
// In a new binary started by an upgrade the socket of the old process is taken over when the path is the same. Its
// file is then never removed by this process (the old one may still need it if the upgrade is called off); a later
// start removes it as a socket nobody answers on.
func (a *app) openControl(cfg *model.Config, in *handoff.Inherited) (io.Closer, func(), error) {
	path, explicit := cfg.Control.Socket, cfg.Control.Socket != ""
	if !explicit {
		path = control.DefaultSocketPath()
	}
	ln, err := in.Listener(handoff.KindControl, "", path)
	if ln != nil {
		if ul, ok := ln.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false)
		}
	}
	if err == nil && ln == nil {
		ln, err = control.Listen(path)
	}
	if err != nil {
		if explicit {
			return nil, nil, err
		}
		a.log.Warn("control channel disabled: lotus reload, stop and status will not work", "socket", path, "reason", err.Error(),
			"fix", "set control { socket \"/path/to/control.sock\" } in the configuration")
		return nil, nil, nil
	}
	a.ctlLn, a.ctlPath = ln, path
	cs := control.NewServer(control.Options{
		Backend: a, ServerName: "lotus/" + version.Version, PID: os.Getpid(), Logger: a.log, Audit: a.srv.Audit(),
	})
	serve := func() {
		go cs.Serve(ln)
		a.log.Info("control channel ready", "socket", path)
	}
	return closerFunc(func() error {
		err := cs.Close()
		ln.Close() // when Serve never ran
		return err
	}), serve, nil
}

// closerFunc is a function as an io.Closer.
type closerFunc func() error

func (f closerFunc) Close() error { return f() }
