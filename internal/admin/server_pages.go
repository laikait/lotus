package admin

import (
	"net/http"
	"time"

	"github.com/laikait/lotus/internal/control"
)

// PHPPool describes one managed php-cgi pool, for the PHP page.
type PHPPool struct {
	Name      string `json:"name"`
	Command   string `json:"command"`
	Processes int    `json:"processes"` // wanted
	Alive     int    `json:"alive"`     // running now
	Restarts  int64  `json:"restarts"`
}

// SiteTraffic is one site's running totals since the server started.
type SiteTraffic struct {
	Name           string   `json:"name"`
	Requests       uint64   `json:"requests"`
	Class          []uint64 `json:"class"` // by Traffic.Classes
	Bytes          uint64   `json:"bytes"`
	RateLimited    uint64   `json:"rate_limited"`
	LatencySeconds float64  `json:"latency_seconds"` // total time spent answering
}

// Traffic is what the live traffic page polls: totals only, so the page works out rates from two samples.
type Traffic struct {
	TimeMS          int64         `json:"time_ms"` // when the figures were read, Unix milliseconds
	UptimeSeconds   float64       `json:"uptime_seconds"`
	Connections     int           `json:"connections"`
	ConnectionLimit int           `json:"connection_limit"`
	Rejected        uint64        `json:"rejected"`
	Dropped         uint64        `json:"dropped"`
	Classes         []string      `json:"classes"`
	Sites           []SiteTraffic `json:"sites"`
	Unrouted        SiteTraffic   `json:"unrouted"`
}

func (s *Server) traffic(w http.ResponseWriter, r *http.Request, _ *session) {
	if s.opts.Traffic == nil {
		writeError(w, http.StatusNotFound, "traffic figures are not available")
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Traffic())
}

// httpStatusOf maps a control error to an HTTP status.
func httpStatusOf(e *control.Error) int {
	switch e.Code {
	case control.CodeInvalidParams:
		return http.StatusUnprocessableEntity
	case control.CodeNotFound:
		return http.StatusNotFound
	case control.CodeReloadInProgress:
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

type renewBody struct {
	Domain string `json:"domain"`
}

// certRenew gets a new certificate for one automatic-TLS name now. It waits for the CA, for up to a minute.
func (s *Server) certRenew(w http.ResponseWriter, r *http.Request, sess *session) {
	var b renewBody
	if !decodeBody(w, r, &b) {
		return
	}
	if b.Domain == "" {
		writeError(w, http.StatusUnprocessableEntity, "say which domain to renew")
		return
	}
	if err := s.opts.Backend.CertRenew(b.Domain); err != nil {
		s.log.Warn("certificate renewal refused", "domain", b.Domain, "user", sess.user, "ip", remote(r), "reason", err.Message)
		writeError(w, httpStatusOf(err), err.Message)
		return
	}
	s.log.Info("certificate renewed", "domain", b.Domain, "user", sess.user, "ip", remote(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) cacheStatus(w http.ResponseWriter, r *http.Request, _ *session) {
	zones, err := s.opts.Backend.CacheStatus("")
	if err != nil {
		writeError(w, httpStatusOf(err), err.Message)
		return
	}
	if zones == nil {
		zones = []control.CacheZone{}
	}
	writeJSON(w, http.StatusOK, zones)
}

type purgeBody struct {
	Zone   string `json:"zone"`
	Host   string `json:"host"`
	Path   string `json:"path"`
	Prefix string `json:"prefix"`
	All    bool   `json:"all"`
}

func (s *Server) cachePurge(w http.ResponseWriter, r *http.Request, sess *session) {
	var b purgeBody
	if !decodeBody(w, r, &b) {
		return
	}
	n, err := s.opts.Backend.CachePurge(control.CachePurgeParams{Zone: b.Zone, Host: b.Host, Path: b.Path, Prefix: b.Prefix, All: b.All})
	if err != nil {
		writeError(w, httpStatusOf(err), err.Message)
		return
	}
	s.log.Info("cache purged", "zone", b.Zone, "host", b.Host, "path", b.Path, "prefix", b.Prefix, "all", b.All, "removed", n, "user", sess.user, "ip", remote(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "purged": n})
}

// restartDelay is how long the answer has to get out before the restart starts.
const restartDelay = 500 * time.Millisecond

// serverRestart restarts the whole service: running requests finish, then LOTUS starts again. It is offered only when
// something will start LOTUS again (a service manager); the answer is sent first.
func (s *Server) serverRestart(w http.ResponseWriter, r *http.Request, sess *session) {
	if s.opts.Restart == nil {
		writeError(w, http.StatusConflict, "this LOTUS was not started by a service manager, so nothing would start it again: restart it by hand")
		return
	}
	s.log.Warn("restart requested", "user", sess.user, "ip", remote(r))
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	restart := s.opts.Restart
	time.AfterFunc(restartDelay, func() {
		if err := restart(); err != nil {
			s.log.Error("restart failed", "error", err)
		}
	})
}

func (s *Server) reopenLogs(w http.ResponseWriter, r *http.Request, sess *session) {
	n, err := s.opts.Backend.ReopenLogs()
	if err != nil {
		writeError(w, httpStatusOf(err), err.Message)
		return
	}
	s.log.Info("logs reopened", "files", n, "user", sess.user, "ip", remote(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reopened": n})
}

func (s *Server) phpStatus(w http.ResponseWriter, r *http.Request, _ *session) {
	pools := []PHPPool{}
	if s.opts.PHP != nil {
		pools = s.opts.PHP()
		if pools == nil {
			pools = []PHPPool{}
		}
	}
	writeJSON(w, http.StatusOK, pools)
}
