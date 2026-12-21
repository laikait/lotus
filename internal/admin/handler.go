package admin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/sitefile"
)

//go:embed ui
var uiFiles embed.FS

const (
	cookieName    = "lotus_admin"
	maxBody       = 16 << 10
	maxFailures   = 5                // wrong passwords from one address ...
	failureWindow = 10 * time.Minute // ... within this time lock that address out for the same time
	maxSessions   = 1000
	maxFailTable  = 10000 // addresses remembered for the lock-out
	maxVerifies   = 4     // password checks (argon2id, 64 MiB each) running at the same moment
)

// Options configure a Server.
type Options struct {
	Backend    control.Backend
	Sites      *sitefile.Store                 // the sites.d folder; nil: no site pages
	PHP        func() []PHPPool                // the managed php-cgi pools; nil: none
	PHPInstall PHPInstaller                    // installs and configures PHP versions; nil: no such page
	PHPRestart func(string) bool               // replace the processes of the pool with this name; false: no such pool; nil: not offered
	Restart    func() error                    // restart the whole service (it returns at once); nil: not offered (nothing would start LOTUS again)
	Traffic    func() Traffic                  // running totals for the live traffic page; nil: none
	Upstreams  func() map[string][]BackendLive // the running state of every backend, by upstream name; nil: none
	Logs       func() []LogSource              // the log files that can be shown; nil: none
	Users      Users
	Tokens     Tokens // API tokens; the zero value: next to the users file
	SessionTTL time.Duration
	Allow      []netip.Prefix // empty: any address
	Secure     bool           // the listener is HTTPS: the cookie gets the Secure attribute
	Log        *slog.Logger
	Audit      *audit.Log       // the security audit log; nil records nothing
	Now        func() time.Time // tests set it
}

type session struct {
	user, role, csrf string
	expires          time.Time
	viaToken         bool // an API token, not a browser sign-in: no cookie, no CSRF token
}

type failures struct {
	count   int // wrong passwords inside the window
	pending int // attempts admitted and not yet finished
	first   time.Time
}

// Server is the admin's HTTP handler and listener.
type Server struct {
	opts Options
	log  *slog.Logger
	http *http.Server

	userMu   sync.Mutex // one change of the users file at a time
	jobMu    sync.Mutex // guards jobs
	jobs     map[string]*installJob
	mu       sync.Mutex
	sessions map[string]*session
	fails    map[string]*failures
	tokFails map[string]*failures // the same for API tokens, apart from sign-ins
	lastNow  time.Time            // the latest time seen, so that a clock set back cannot revive an expired token

	verifySlots chan struct{} // one token per password check that is running
}

// New builds a Server. Call Serve to run it.
func New(opts Options) *Server {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.SessionTTL <= 0 {
		opts.SessionTTL = 8 * time.Hour
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Tokens.Path == "" && opts.Users.Path != "" {
		opts.Tokens.Path = TokensPathFor(opts.Users.Path)
	}
	s := &Server{opts: opts, log: opts.Log.With("component", "admin"), sessions: map[string]*session{}, fails: map[string]*failures{}, tokFails: map[string]*failures{},
		verifySlots: make(chan struct{}, maxVerifies)}
	s.http = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		// A browser needs a handful of streams; the default (250 per connection) would let one client hold that many
		// unfinished sign-in bodies.
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 16},
	}
	return s
}

// Serve accepts connections on ln until Shutdown.
func (s *Server) Serve(ln net.Listener) error {
	err := s.http.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// Shutdown stops the listener and waits for requests in progress.
func (s *Server) Shutdown(ctx context.Context) error { return s.http.Shutdown(ctx) }

// Handler returns the routes, wrapped in the allow list and the security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFiles, "ui")
	mux.Handle("GET /", http.FileServerFS(ui))
	// Browsers ask for /favicon.ico by name whatever the page says; they are given the same logo.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(ui, "favicon.svg")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("POST /v1/login", s.login)
	mux.HandleFunc("POST /v1/logout", s.auth(RoleViewer, s.logout))
	mux.HandleFunc("GET /v1/session", s.auth(RoleViewer, s.sessionInfo))
	mux.HandleFunc("GET /v1/status", s.auth(RoleViewer, func(w http.ResponseWriter, r *http.Request, _ *session) {
		writeJSON(w, http.StatusOK, struct {
			control.Status
			CanRestart bool `json:"can_restart"`
		}{s.opts.Backend.Status(), s.opts.Restart != nil})
	}))
	mux.HandleFunc("GET /v1/health", s.auth(RoleViewer, func(w http.ResponseWriter, r *http.Request, _ *session) {
		writeJSON(w, http.StatusOK, s.opts.Backend.Health())
	}))
	mux.HandleFunc("GET /v1/sites", s.auth(RoleViewer, func(w http.ResponseWriter, r *http.Request, _ *session) {
		writeJSON(w, http.StatusOK, s.opts.Backend.Sites())
	}))
	mux.HandleFunc("GET /v1/certs", s.auth(RoleViewer, func(w http.ResponseWriter, r *http.Request, _ *session) {
		writeJSON(w, http.StatusOK, s.opts.Backend.Certificates())
	}))
	mux.HandleFunc("POST /v1/reload", s.auth(RoleAdmin, s.reload))
	mux.HandleFunc("POST /v1/server/restart", s.auth(RoleAdmin, s.serverRestart))
	mux.HandleFunc("POST /v1/certs/renew", s.auth(RoleAdmin, s.certRenew))
	mux.HandleFunc("GET /v1/cache", s.auth(RoleViewer, s.cacheStatus))
	mux.HandleFunc("POST /v1/cache/purge", s.auth(RoleAdmin, s.cachePurge))
	mux.HandleFunc("GET /v1/traffic", s.auth(RoleViewer, s.traffic))
	mux.HandleFunc("GET /v1/php", s.auth(RoleViewer, s.phpStatus))
	mux.HandleFunc("GET /v1/php-versions", s.auth(RoleViewer, s.phpVersions))
	mux.HandleFunc("POST /v1/php-versions", s.auth(RoleAdmin, s.phpInstall))
	mux.HandleFunc("POST /v1/php-versions/use", s.auth(RoleAdmin, s.phpUse))
	mux.HandleFunc("GET /v1/php-repo", s.auth(RoleViewer, s.phpRepoGet))
	mux.HandleFunc("POST /v1/php-repo", s.auth(RoleAdmin, s.phpRepoAdd))
	mux.HandleFunc("GET /v1/php-jobs/{id}", s.auth(RoleViewer, s.phpJob))
	mux.HandleFunc("DELETE /v1/php-versions/{version}", s.auth(RoleAdmin, s.phpRemove))
	mux.HandleFunc("GET /v1/php-versions/{version}/ini", s.auth(RoleViewer, s.phpIniGet))
	mux.HandleFunc("GET /v1/php-versions/{version}/ioncube", s.auth(RoleViewer, s.phpIonCubeGet))
	mux.HandleFunc("POST /v1/php-versions/{version}/ioncube", s.auth(RoleAdmin, s.phpIonCubePost))
	mux.HandleFunc("PUT /v1/php-versions/{version}/ini", s.auth(RoleAdmin, s.phpIniPut))
	mux.HandleFunc("POST /v1/php-versions/{version}/pool", s.auth(RoleAdmin, s.phpMakePool))
	mux.HandleFunc("POST /v1/php/{name}/restart", s.auth(RoleAdmin, s.phpPoolRestart))
	mux.HandleFunc("GET /v1/users", s.auth(RoleAdmin, s.userList))
	mux.HandleFunc("POST /v1/users", s.auth(RoleAdmin, s.userAdd))
	mux.HandleFunc("PUT /v1/users/{name}", s.auth(RoleAdmin, s.userChange))
	mux.HandleFunc("DELETE /v1/users/{name}", s.auth(RoleAdmin, s.userDelete))
	mux.HandleFunc("POST /v1/logs/reopen", s.auth(RoleAdmin, s.reopenLogs))
	// Logs and the raw configuration files can hold addresses, URLs and secrets: admin role only, even to read.
	mux.HandleFunc("GET /v1/logs", s.auth(RoleAdmin, s.logList))
	mux.HandleFunc("GET /v1/logs/{id}", s.auth(RoleAdmin, s.logTail))
	if s.opts.Sites != nil {
		mux.HandleFunc("GET /v1/config/files", s.auth(RoleAdmin, s.configFiles))
		mux.HandleFunc("GET /v1/config/file", s.auth(RoleAdmin, s.configRead))
		mux.HandleFunc("POST /v1/config/validate", s.auth(RoleAdmin, s.configValidate))
		mux.HandleFunc("PUT /v1/config/file", s.auth(RoleAdmin, s.configSave))
		mux.HandleFunc("GET /v1/config/history", s.auth(RoleAdmin, s.configHistory))
		mux.HandleFunc("GET /v1/config/version", s.auth(RoleAdmin, s.configVersion))
		mux.HandleFunc("GET /v1/php-pools", s.auth(RoleViewer, s.phpPoolList))
		mux.HandleFunc("PUT /v1/php-default", s.auth(RoleAdmin, s.phpDefaultSet))
		mux.HandleFunc("PUT /v1/php-pools/{name}", s.auth(RoleAdmin, s.phpPoolSave))
		mux.HandleFunc("DELETE /v1/php-pools/{name}", s.auth(RoleAdmin, s.phpPoolDelete))
		mux.HandleFunc("GET /v1/settings", s.auth(RoleAdmin, s.settingsGet))
		mux.HandleFunc("PUT /v1/settings/{group}", s.auth(RoleAdmin, s.settingSave))
		mux.HandleFunc("DELETE /v1/settings/{group}", s.auth(RoleAdmin, s.settingDelete))
		mux.HandleFunc("GET /v1/listeners", s.auth(RoleViewer, s.listenerList))
		mux.HandleFunc("PUT /v1/listeners/{name}", s.auth(RoleAdmin, s.listenerSave))
		mux.HandleFunc("DELETE /v1/listeners/{name}", s.auth(RoleAdmin, s.listenerDelete))
		mux.HandleFunc("GET /v1/upstreams", s.auth(RoleViewer, s.upstreamList))
		mux.HandleFunc("PUT /v1/upstreams/{name}", s.auth(RoleAdmin, s.upstreamSave))
		mux.HandleFunc("DELETE /v1/upstreams/{name}", s.auth(RoleAdmin, s.upstreamDelete))
		mux.HandleFunc("GET /v1/cache-zones", s.auth(RoleViewer, s.cacheZoneList))
		mux.HandleFunc("PUT /v1/cache-zones/{name}", s.auth(RoleAdmin, s.cacheZoneSave))
		mux.HandleFunc("DELETE /v1/cache-zones/{name}", s.auth(RoleAdmin, s.cacheZoneDelete))
		mux.HandleFunc("GET /v1/https", s.auth(RoleAdmin, s.httpsStatus))
		mux.HandleFunc("PUT /v1/https", s.auth(RoleAdmin, s.httpsSave))
		mux.HandleFunc("DELETE /v1/https", s.auth(RoleAdmin, s.httpsDelete))
		mux.HandleFunc("GET /v1/panel-cert", s.auth(RoleAdmin, s.panelCertGet))
		mux.HandleFunc("PUT /v1/panel-cert", s.auth(RoleAdmin, s.panelCertSave))
		mux.HandleFunc("DELETE /v1/panel-cert", s.auth(RoleAdmin, s.panelCertDelete))
		mux.HandleFunc("GET /v1/site-files/{name}/ssl", s.auth(RoleViewer, s.siteSSLGet))
		mux.HandleFunc("PUT /v1/site-files/{name}/certificate", s.auth(RoleAdmin, s.siteCertInstall))
		mux.HandleFunc("GET /v1/site-files", s.auth(RoleViewer, s.listSiteFiles))
		mux.HandleFunc("POST /v1/site-files", s.auth(RoleAdmin, s.addSite))
		mux.HandleFunc("PUT /v1/site-files/{name}", s.auth(RoleAdmin, s.updateSite))
		mux.HandleFunc("DELETE /v1/site-files/{name}", s.auth(RoleAdmin, s.deleteSite))
	}
	return s.guard(mux)
}

// guard applies the allow list and the headers every response carries.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.opts.Allow) > 0 && !s.allowed(r) {
			s.denied(r, "", "allow_list")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			h.Set("Cache-Control", "no-store")
		} else {
			// The page, script and style are part of the program and change with every version: a browser must not
			// show an old copy after an upgrade (the files carry no validators, so they are fetched again).
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) allowed(r *http.Request) bool {
	ip, ok := clientIP(r)
	if !ok {
		return false
	}
	for _, p := range s.opts.Allow {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP is the address of the connection. X-Forwarded-For is not read: the
// admin is reached directly.
func clientIP(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func remote(r *http.Request) string {
	if ip, ok := clientIP(r); ok {
		return ip.String()
	}
	return "unknown"
}

// auth wraps a handler: it needs a valid session of at least the given role,
// and, for anything but GET, the session's CSRF token in X-CSRF-Token.
func (s *Server) auth(min string, next func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		change := r.Method != http.MethodGet && r.Method != http.MethodHead
		var sess *session
		if len(r.Header.Values("Authorization")) > 0 {
			if sess = s.bearer(w, r); sess == nil {
				return
			}
		} else if sess = s.sessionOf(r); sess == nil {
			if change { // a page polling for its session after the sign-in expired is not worth a line
				s.denied(r, "", "no_session")
			}
			writeError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		if change && !sess.viaToken {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.csrf)) != 1 {
				s.denied(r, sess.user, "csrf")
				writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
				return
			}
		}
		if min == RoleAdmin && sess.role != RoleAdmin {
			s.denied(r, sess.user, "role")
			writeError(w, http.StatusForbidden, "this needs the admin role")
			return
		}
		ev, ok := changeEvents[r.Pattern]
		if !ok || !change {
			next(w, r, sess)
			return
		}
		rec := &statusWriter{ResponseWriter: w}
		defer func() {
			// Also when the handler panics: the change may have been made. (net/http's own recovery answers 500
			// or closes the connection.)
			status := rec.status
			if p := recover(); p != nil {
				status = http.StatusInternalServerError
				defer panic(p)
			}
			s.changed(r, sess, ev, status)
		}()
		next(rec, r, sess)
	}
}

func (s *Server) sessionOf(r *http.Request) *session {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[c.Value]
	if sess == nil {
		return nil
	}
	if !s.opts.Now().Before(sess.expires) {
		delete(s.sessions, c.Value)
		return nil
	}
	return sess
}

func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // no randomness: nothing safe can be done
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type loginBody struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := remote(r)
	// The request is read first (at most 16 KiB, and the server's own read deadline): a client that sends nothing or
	// sends slowly uses up a connection, not the sign-in budget of its address (that would let one client behind a
	// shared address lock the others out without ever guessing a password).
	var body loginBody
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "send the name and password as JSON")
		return
	}
	// A password check costs 64 MiB and some CPU (argon2id). Only a few run at once, for all addresses together, so
	// an attacker with many addresses cannot use sign-in to exhaust the memory of the server. The slot is taken
	// BEFORE the table of addresses is touched: a request that is turned away as busy changes nothing there (it
	// cannot push another address's lock-out out of a full table).
	select {
	case s.verifySlots <- struct{}{}:
	default:
		s.log.Warn("sign-in refused: too many checks at once", "ip", ip)
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "the server is busy; try again in a moment")
		return
	}
	defer func() { <-s.verifySlots }() // also when the check panics
	// The attempt is counted before the password is checked: parallel requests from one address cannot all pass the
	// lock-out check before the first of them fails. The reservation is ended by the deferred release whatever
	// happens (a return, a panic): only a completed wrong password counts against the address.
	if !s.admit(ip) {
		// Not in the audit log: the failures that caused the lock-out are, and so is the lock-out itself.
		s.log.Warn("sign-in refused: too many failures", "ip", ip)
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins; try again later")
		return
	}
	wrong, success := false, false
	defer func() {
		if s.release(ip, wrong, success) {
			s.opts.Audit.Record(audit.Record{Event: "admin.login_lockout", Channel: audit.ChannelAdmin, SourceIP: auditIP(r),
				Outcome: audit.Denied, Reason: "too_many_failures"})
		}
	}()
	user, ok := s.opts.Users.Verify(body.Name, body.Password)
	if !ok {
		wrong = true
		// The audit log does not keep the name that was tried: it may be a password typed in the wrong box.
		s.opts.Audit.Record(audit.Record{Event: "admin.login_failed", Channel: audit.ChannelAdmin, SourceIP: auditIP(r),
			Outcome: audit.Denied, Status: http.StatusUnauthorized})
		s.log.Warn("sign-in failed", "ip", ip, "user", truncate(body.Name, 64))
		writeError(w, http.StatusUnauthorized, "wrong name or password")
		return
	}
	sess := &session{user: user.Name, role: user.Role, csrf: token(), expires: s.opts.Now().Add(s.opts.SessionTTL)}
	id := token()
	s.mu.Lock()
	s.expireLocked()
	if len(s.sessions) >= maxSessions {
		s.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "too many sessions open")
		return
	}
	s.sessions[id] = sess
	s.mu.Unlock()
	success = true
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: id, Path: "/", HttpOnly: true, Secure: s.opts.Secure,
		SameSite: http.SameSiteStrictMode, Expires: sess.expires})
	s.log.Info("signed in", "ip", ip, "user", user.Name, "role", user.Role)
	s.record(user.Role, audit.Record{Event: "admin.login_succeeded", Channel: audit.ChannelAdmin, Actor: user.Name,
		SourceIP: auditIP(r), Outcome: audit.Success, Reason: "role_" + user.Role})
	writeJSON(w, http.StatusOK, sessionView(sess))
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, sess *session) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.opts.Secure, SameSite: http.SameSiteStrictMode})
	s.log.Info("signed out", "ip", remote(r), "user", sess.user)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request, sess *session) {
	writeJSON(w, http.StatusOK, sessionView(sess))
}

func sessionView(sess *session) map[string]string {
	return map[string]string{"user": sess.user, "role": sess.role, "csrf": sess.csrf}
}

func (s *Server) reload(w http.ResponseWriter, r *http.Request, sess *session) {
	res, rerr := s.opts.Backend.Reload("")
	if rerr != nil {
		s.log.Warn("reload refused", "ip", remote(r), "user", sess.user, "reason", rerr.Message)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "message": rerr.Message, "diagnostics": rerr.Data})
		return
	}
	s.log.Info("reloaded", "ip", remote(r), "user", sess.user, "generation", res.Generation)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "generation": res.Generation, "diagnostics": res.Diagnostics})
}

// ---- failed sign-ins and expiry ----

// admit reserves one sign-in attempt for an address and says whether it may go on: false when the address already has
// maxFailures wrong passwords, or attempts still being checked, inside the window, or when the table of addresses is
// full of attempts in progress. Every admitted attempt must be ended with release.
func (s *Server) admit(ip string) bool { return s.admitIn(s.fails, ip) }

// admitIn is admit for one table of addresses (sign-ins and API tokens each have their own, so that failures of one
// kind cannot push the other's lock-outs out of a full table).
func (s *Server) admitIn(tbl map[string]*failures, ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	f := tbl[ip]
	if f != nil && f.pending == 0 && f.count > 0 && now.Sub(f.first) > failureWindow {
		delete(tbl, ip)
		f = nil
	}
	if f == nil {
		makeRoom(tbl, now)
		if len(tbl) >= maxFailTable {
			return false // every remembered address is being checked right now: refuse a new one
		}
		f = &failures{first: now}
		tbl[ip] = f
	}
	if f.count+f.pending >= maxFailures {
		return false
	}
	f.pending++
	return true
}

// release ends an attempt that admit allowed. A wrong password counts against the address; a right one clears the
// wrong ones counted so far (the attempts of the same address that are still being checked keep their reservation).
// An attempt that never got as far as a check counts for nothing. An address with nothing left is forgotten.
// It reports whether this wrong password locked the address out.
func (s *Server) release(ip string, wrong, success bool) (lockedOut bool) {
	return s.releaseIn(s.fails, ip, wrong, success)
}

func (s *Server) releaseIn(tbl map[string]*failures, ip string, wrong, success bool) (lockedOut bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := tbl[ip]
	if f == nil {
		return false
	}
	if f.pending > 0 {
		f.pending--
	}
	switch {
	case wrong:
		if f.count == 0 {
			f.first = s.opts.Now() // the window starts at the first wrong password (after a reset, too)
		}
		f.count++
		lockedOut = f.count == maxFailures
	case success:
		f.count = 0
	}
	if f.pending == 0 && f.count == 0 {
		delete(tbl, ip)
	}
	return lockedOut
}

// makeRoomLocked keeps the table of failing addresses bounded without forgetting everybody at once: first the
// entries whose window has passed, then, if the table is still full, the oldest ones.
func (s *Server) makeRoomLocked(now time.Time) { makeRoom(s.fails, now) }

func makeRoom(tbl map[string]*failures, now time.Time) {
	if len(tbl) < maxFailTable {
		return
	}
	for ip, f := range tbl {
		if f.pending == 0 && now.Sub(f.first) > failureWindow {
			delete(tbl, ip)
		}
	}
	for len(tbl) >= maxFailTable {
		oldest, when := "", now
		for ip, f := range tbl {
			if f.pending == 0 && !f.first.After(when) {
				oldest, when = ip, f.first
			}
		}
		if oldest == "" {
			return // everything left is being checked right now
		}
		delete(tbl, oldest)
	}
}

func (s *Server) expireLocked() {
	now := s.opts.Now()
	for id, sess := range s.sessions {
		if !now.Before(sess.expires) {
			delete(s.sessions, id)
		}
	}
}

// ---- JSON ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "message": msg})
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
