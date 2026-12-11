package server

import (
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// Reload switches to a new configuration without dropping connections.
//
// The new configuration is built completely first: document roots opened, log
// files opened, certificates loaded. Only if that succeeds is it swapped in,
// with one atomic store, so a request sees either the old configuration or the
// new one, never a mix. If anything fails, the old configuration keeps running
// untouched and the error says why. Reopening the log files (after log
// rotation) is the same operation: a reload with an unchanged configuration.
//
// What can change: sites, aliases, routes, certificates (tls manual), log
// files, security headers, per-site body limits, trusted_proxies, and the
// listeners: new ones are bound before the new configuration is used (a bind
// that fails fails the reload), removed ones finish their running requests and
// close, a changed one is a new listener on the new address (see
// prepareListeners). What a running server can't change is the admin and
// metrics listeners, the server-wide limits and timeouts, the control settings,
// the minimum TLS version and how certificates are obtained. A reload does not
// refuse a configuration for that: it applies everything else, keeps these
// settings as they are running (see keepFixed), and PendingRestart says which
// of them the files now ask for, until the service restarts. (Refusing would
// stop every other change, such as a new site, until the next restart.)
func (s *Server) Reload(cfg *model.Config) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	err := s.reloadLocked(cfg)
	s.countReload(err)
	return err
}

// reloadLocked is Reload for callers that hold reloadMu.
func (s *Server) reloadLocked(cfg *model.Config) error {
	start := time.Now()
	if s.closing {
		return errors.New("the server is shutting down")
	}

	if items := Unsupported(cfg); len(items) > 0 {
		return &UnsupportedError{Items: items}
	}
	old := s.gen.Load()
	if items := s.PendingRestart(cfg); len(items) > 0 {
		s.log.Info("these settings take effect when the service restarts", "settings", items)
		cfg = keepFixed(old.cfg, cfg)
	}

	// A manager made by this reload is undone if the reload fails, so a refused configuration leaves no trace.
	madeACME := false
	if s.acmeManager() == nil {
		if err := s.setupACME(cfg); err != nil {
			return fmt.Errorf("reload failed, the running configuration was kept: %w", err)
		}
		madeACME = s.acmeManager() != nil
	}
	g, err := s.buildGeneration(cfg)
	if err != nil {
		if madeACME {
			s.closeACME()
		}
		return fmt.Errorf("reload failed, the running configuration was kept: %w", err)
	}
	change, err := s.prepareListeners(cfg)
	if err != nil {
		g.closeNow()
		if madeACME {
			s.closeACME()
		}
		return fmt.Errorf("reload failed, the running configuration was kept: %w", err)
	}
	// A PROXY protocol listener that the reload replaces stops now, before the new configuration is published: a
	// header still on its way was checked against the old allow list and must not reach the new routes.
	for _, r := range change.retire {
		if _, ok := r.ln.(*proxyListener); ok {
			r.stopAccepting(false)
		}
	}
	s.publish(g)
	old.retire()
	s.commitListeners(change)
	s.manageCertificates(cfg)
	s.log.Info("configuration reloaded", "sites", len(cfg.Sites), "took", time.Since(start).Round(time.Millisecond).String())
	return nil
}

// restartRequired lists the differences between two configurations that a
// running server can't apply.
func restartRequired(old, cfg *model.Config) []string {
	var out []string
	// Listeners are not here: prepareListeners applies them.
	// max_request_body is per site and applied at request time; the rest is fixed.
	a, b := old.Limits, cfg.Limits
	a.MaxRequestBody, b.MaxRequestBody = 0, 0
	if a != b {
		out = append(out, "server-wide limits changed (max_connections, max_header_bytes or a timeout)")
	}
	if !reflect.DeepEqual(old.Metrics, cfg.Metrics) {
		out = append(out, "the metrics listener changed")
	}
	if !reflect.DeepEqual(old.Admin, cfg.Admin) {
		out = append(out, "the admin listener changed")
	}
	if old.Control != cfg.Control {
		out = append(out, "the control settings changed")
	}
	if old.TLS.MinVersion != cfg.TLS.MinVersion {
		out = append(out, "tls min_version changed")
	}
	return out
}

// restartRequiredACME is restartRequired for what depends on the running
// manager: how certificates are obtained can't change in a reload.
func (s *Server) restartRequiredACME(cfg *model.Config) []string { return s.acmeRestartRequired(cfg) }

// PendingRestart lists what cfg asks for that the running server can't apply, in words for a person: the settings
// that take effect only after the service restarts. It is empty when nothing is pending.
func (s *Server) PendingRestart(cfg *model.Config) []string {
	old := s.gen.Load()
	if old == nil || cfg == nil {
		return nil
	}
	return append(restartRequired(old.cfg, cfg), s.restartRequiredACME(cfg)...)
}

// keepFixed is cfg with the settings a running server can't change taken from old, so that a reload which applies the
// rest leaves the running state consistent. cfg itself is not changed.
func keepFixed(old, cfg *model.Config) *model.Config {
	m := *cfg
	body := m.Limits.MaxRequestBody // applied at request time
	m.Limits = old.Limits
	m.Limits.MaxRequestBody = body
	m.Metrics = old.Metrics
	m.Admin = old.Admin
	m.Control = old.Control
	m.TLS.MinVersion = old.TLS.MinVersion
	if old.TLS.ACME != nil {
		m.TLS.ACME = old.TLS.ACME
	}
	return &m
}

// ErrReloadInProgress is returned by TryReload when another reload is running.
var ErrReloadInProgress = errors.New("a reload is already in progress")

// TryReload is Reload that fails at once, instead of waiting, when another
// reload is running.
func (s *Server) TryReload(cfg *model.Config) error {
	if !s.reloadMu.TryLock() {
		return ErrReloadInProgress
	}
	defer s.reloadMu.Unlock()
	err := s.reloadLocked(cfg)
	s.countReload(err)
	return err
}

// ReopenLogs reopens every log file, which is what log rotation needs after a
// file was moved. It is a reload of the running configuration. It returns how
// many log files were opened.
func (s *Server) ReopenLogs() (int, error) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	if s.closing {
		return 0, errors.New("the server is shutting down")
	}
	old := s.gen.Load()
	g, err := s.buildGeneration(old.cfg)
	if err != nil {
		return 0, fmt.Errorf("reopening logs failed, the running configuration was kept: %w", err)
	}
	s.publish(g)
	old.retire()
	s.log.Info("log files reopened", "files", g.logFiles)
	return g.logFiles, nil
}

// Generation numbers the configuration in use: 1 at start, plus one for each
// reload or log reopen.
func (s *Server) Generation() uint64 { return s.gen.Load().number }

// Config returns the configuration in use. It must not be modified.
func (s *Server) Config() *model.Config { return s.gen.Load().cfg }
