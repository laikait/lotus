// Package server turns a compiled configuration into running HTTP and HTTPS
// listeners. It uses Go's net/http and crypto/tls for the protocols (HTTP/1.1,
// HTTP/2 over TLS) and adds virtual hosting, certificate selection by SNI,
// routing, static file serving, access logging, connection limits and
// configuration reload.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/cache"
	"github.com/laikait/lotus/internal/clientip"
	"github.com/laikait/lotus/internal/compress"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/fastcgi"
	"github.com/laikait/lotus/internal/fspath"
	"github.com/laikait/lotus/internal/handoff"
	"github.com/laikait/lotus/internal/logging"
	"github.com/laikait/lotus/internal/proxy"
	"github.com/laikait/lotus/internal/staticfiles"
	"github.com/laikait/lotus/internal/vhost"
)

// Options configure a Server.
type Options struct {
	// Logger receives server events. Nil logs to stderr.
	Logger *slog.Logger
	// Stdout is where access logs go when a site has no log file. Nil is os.Stdout.
	Stdout io.Writer
	// Stderr is where error logs go when a site has no log file. Nil is os.Stderr.
	Stderr io.Writer
	// Now returns the current time, for certificate checks. Nil is time.Now.
	Now func() time.Time
	// Inherited are the sockets passed by the process this one replaces (binary upgrade). Start (or Prepare) takes
	// the ones the configuration uses instead of binding them again. Nil binds everything.
	Inherited *handoff.Inherited
}

// Server runs the listeners of one configuration, and can switch to a new
// configuration without dropping connections (Reload).
type Server struct {
	log     *slog.Logger
	opts    Options
	limiter *connLimiter
	// proxy counts the connections of listeners with proxy_protocol on.
	proxy *proxyStats
	// audit is the security audit log (off unless the configuration names a file); it outlives the generations.
	audit *audit.Log
	// defaultAccess is shared by all generations so lines from the old and the
	// new one never interleave.
	defaultAccess *logging.Access

	gen    atomic.Pointer[generation]
	acmeRT atomic.Pointer[acmeRuntime] // automatic certificates; nil without `tls automatic`
	genSeq atomic.Uint64
	// tracker notices requests that net/http rejects before the handler runs.
	tracker *connTracker

	// compLimiter bounds the responses compressed at the same time.
	compLimiter *compress.Limiter

	reloadMu sync.Mutex // one reload at a time

	// siteLogs lists, by generation, the site log files of every published generation not yet closed (an older one
	// keeps its logs while it finishes its requests), so no audit file is shared with one of them.
	siteLogsMu sync.Mutex
	siteLogs   map[*generation][]os.FileInfo
	outputIDs  []os.FileInfo // LOTUS's own output, when it is a file (the Windows service's logs\lotus.log)

	// pools are the php-cgi process pools in use, shared by the generations
	// that ask for the same settings, so a reload that doesn't change them
	// neither restarts the processes nor runs two sets side by side.
	poolMu sync.Mutex
	pools  map[string]*sharedPool

	// caches are the response cache zones by name. They outlive generations: a
	// reload keeps what is stored.
	cacheMu sync.Mutex
	caches  map[string]*cache.Store

	// listeners is replaced as a whole by a reload (never changed in place); read it with listenerList.
	lmu       sync.RWMutex
	listeners []*boundListener

	stats   serverStats
	metrics *metricsServer // the metrics listener; nil when the configuration has none

	errc chan error

	mu       sync.Mutex
	prepared bool // the sockets are bound (Prepare)
	started  bool // serving (Activate)
	inherit  *handoff.Inherited
	released bool // releaseBound ran

	// handingOver is set by ShutdownAfterHandover: every answer closes its connection.
	handingOver atomic.Bool
	// upgraded counts the connections that were switched to another protocol (WebSocket) and are being relayed: the
	// old process of a binary upgrade waits for them (upgradeWait) before it exits.
	upgraded atomic.Int64
	// upgradeWait is how long ShutdownAfterHandover waits for them; 0 means upgradeWaitDefault.
	upgradeWait time.Duration
	// closing (guarded by reloadMu) is set when a shutdown begins (BeginShutdown): no reload changes the listeners after the
	// shutdown has taken its list of them.
	closing bool
}

// BeginShutdown marks the server as shutting down, after any reload in progress has finished: no reload or log
// reopen changes anything after it. Shutdown and ShutdownAfterHandover call it; a caller may call it first, so that
// the wait for a running reload does not count against the shutdown's deadline.
func (s *Server) BeginShutdown() {
	s.reloadMu.Lock()
	s.closing = true
	s.reloadMu.Unlock()
}

type boundListener struct {
	conf  model.Listener
	srv   *http.Server
	https bool
	// h3TLS is a copy of srv.TLSConfig made before serving starts: net/http changes srv.TLSConfig (for HTTP/2) on
	// the serving goroutine, so HTTP/3, which may start later, must not read it.
	h3TLS *tls.Config
	ln    net.Listener
	raw   net.Listener   // ln without the connection limiter or the PROXY header reader, for passing the socket to a new binary
	h3    *h3Listener    // HTTP/3 on the same port number; nil when off
	udp   net.PacketConn // the UDP socket for h3, bound together with the TCP listener
	// altSvc is the Alt-Svc header value announcing HTTP/3 on responses over
	// TCP; nil until HTTP/3 is running.
	altSvc atomic.Pointer[string]
	// retired is set when a reload stops this listener, so that closing its sockets is not reported as a failure.
	retired atomic.Bool
	// served is closed when the Serve loop returns (after startServing); every connection it accepted is then known
	// to the connection tracker.
	served chan struct{}
}

// New prepares a server: it opens document roots and log files, loads
// certificates and builds the request handlers. Nothing is bound to the
// network until Start.
func New(cfg *model.Config, opts Options) (*Server, error) {
	if items := Unsupported(cfg); len(items) > 0 {
		return nil, &UnsupportedError{Items: items}
	}
	if opts.Logger == nil {
		opts.Logger = logging.NewErrorLogger(os.Stderr, "server")
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	s := &Server{
		log:           opts.Logger,
		opts:          opts,
		limiter:       newConnLimiter(cfg.Limits.MaxConnections, cfg.Limits.MaxConnectionsPerIP),
		proxy:         newProxyStats(),
		audit:         audit.New(),
		siteLogs:      map[*generation][]os.FileInfo{},
		defaultAccess: logging.NewAccess(opts.Stdout),
		inherit:       opts.Inherited,
		// Room for a failure of every listener, also of the ones a reload adds later.
		errc: make(chan error, len(cfg.Listeners)+64),
	}
	s.tracker = newConnTracker(s.log)
	s.proxy.audit = s.audit
	// The identity of LOTUS's own output files, taken once: a reload compares the audit file with them without
	// reading them again.
	for _, w := range []io.Writer{opts.Stdout, opts.Stderr} {
		if f, ok := w.(*os.File); ok {
			if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
				s.outputIDs = append(s.outputIDs, fi)
			}
		}
	}
	s.compLimiter = compress.NewLimiter(0)
	s.stats.started = time.Now()
	s.stats.sites = map[string]*siteStats{}
	s.stats.lastReload.Store(time.Now().Unix())
	if err := s.setupACME(cfg); err != nil {
		return nil, err
	}
	s.limiter.exempt = func(a netip.Addr) bool {
		g := s.gen.Load()
		return g != nil && g.clients.Trusted(a)
	}
	g, err := s.buildGeneration(cfg)
	if err != nil {
		return nil, err
	}
	s.publish(g)

	for _, l := range cfg.Listeners {
		s.listeners = append(s.listeners, s.newBoundListener(cfg, l))
	}
	return s, nil
}

// acquire returns the current generation with a reference held, or nil if the
// server has shut down.
func (s *Server) acquire() *generation {
	for {
		g := s.gen.Load()
		if g.acquire() {
			return g
		}
		if s.gen.Load() == g {
			return nil // closed and not replaced: the server is shutting down
		}
	}
}

// publish makes g the current generation and numbers it. Numbers count the
// configurations that were actually used, so a failed build doesn't consume one.
func (s *Server) publish(g *generation) {
	g.number = s.genSeq.Add(1)
	// The audit log follows the configuration: on, off, another file, or the same file reopened (rotation).
	g.auditOwned = false
	s.audit.SetFileInfo(g.auditFile, g.auditID)
	if len(g.siteLogs) > 0 {
		s.siteLogsMu.Lock()
		s.siteLogs[g] = g.siteLogs
		s.siteLogsMu.Unlock()
		g.forget = func() {
			s.siteLogsMu.Lock()
			delete(s.siteLogs, g)
			s.siteLogsMu.Unlock()
		}
	}
	s.gen.Store(g)
	s.syncCaches(g)
}

// buildGeneration opens everything cfg needs. On failure nothing stays open.
func (s *Server) buildGeneration(cfg *model.Config) (*generation, error) {
	g := &generation{
		cfg:      cfg,
		tables:   map[string]*vhost.Table[*siteRuntime]{},
		clients:  clientip.New(cfg.TrustedProxies),
		fallback: s.defaultAccess,
		php:      make(map[string]phpBackend, len(cfg.PHPBackends)),
	}
	if cfg.AuditLog != "" {
		f, err := audit.Open(cfg.AuditLog)
		if err != nil {
			return nil, err
		}
		id, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("audit_log %s: %w", cfg.AuditLog, err)
		}
		g.auditFile, g.auditID, g.auditOwned = f, id, true
		g.logFiles++
	}
	for _, b := range cfg.PHPBackends {
		if b.Managed() {
			be, closer, err := s.managedPool(b)
			if err != nil {
				g.closeNow()
				return nil, fmt.Errorf("php_backend %q: %w", b.Name, err)
			}
			g.php[b.Name] = be
			g.closers = append(g.closers, closer)
			continue
		}
		c := &fastcgi.Client{Network: b.Network, Address: b.Address, Timeout: time.Duration(b.Timeout)}
		g.php[b.Name] = c
		g.closers = append(g.closers, poolCloser{c})
	}
	g.upstream = make(map[string]*proxy.Upstream, len(cfg.Upstreams))
	for _, mu := range cfg.Upstreams {
		pc, err := upstreamConfig(mu, s.log)
		if err == nil {
			var up *proxy.Upstream
			if up, err = proxy.New(pc, s.log); err == nil {
				g.upstream[mu.Name] = up
				g.closers = append(g.closers, upstreamCloser{up})
			}
		}
		if err != nil {
			g.closeNow()
			return nil, fmt.Errorf("upstream %q: %w", mu.Name, err)
		}
	}
	g.caches = make(map[string]*cache.Store, len(cfg.Caches))
	for _, z := range cfg.Caches {
		plan, err := s.planCache(z)
		if err != nil {
			g.closeNow()
			return nil, err
		}
		g.caches[z.Name] = plan.st
		g.cachePlans = append(g.cachePlans, plan)
		g.closers = append(g.closers, plan)
	}
	sites := make(map[string]*siteRuntime, len(cfg.Sites))
	for i := range cfg.Sites {
		rt, err := s.newSite(g, &cfg.Sites[i])
		if err != nil {
			g.closeNow()
			return nil, err
		}
		sites[cfg.Sites[i].Name] = rt
	}
	for _, l := range cfg.Listeners {
		var entries []vhost.Entry[*siteRuntime]
		for i := range cfg.Sites {
			site := &cfg.Sites[i]
			if !contains(site.Listeners, l.Name) {
				continue
			}
			entries = append(entries, vhost.Entry[*siteRuntime]{
				Name:  site.Name,
				Value: sites[site.Name],
				Hosts: append([]string{site.Name}, site.Aliases...),
			})
		}
		g.tables[l.Name] = vhost.BuildWith(entries, cfg.DefaultSite)
	}
	g.sites = sites
	if err := s.checkAuditFileShared(g); err != nil {
		g.closeNow()
		return nil, err
	}
	return g, nil
}

// checkAuditFileShared refuses a generation whose audit file is also written by an ordinary log, or whose site log
// is the audit file, also across generations: an older one still finishing its requests keeps its site logs, and
// the audit file of a log just turned off stays open for a minute. Such lines would go into the audit log
// unlimited and uncounted.
//
// Only the files this generation opened are read (Stat); the others are compared by the identity taken when they
// were opened, so a file system that hangs under an old file does not hold up a reload away from it.
func (s *Server) checkAuditFileShared(g *generation) error {
	if g.auditFile != nil {
		for _, fi := range s.outputIDs {
			if os.SameFile(fi, g.auditID) {
				return fmt.Errorf("audit_log %s is the file LOTUS's own output goes to; give the audit log a file of its own", g.cfg.AuditLog)
			}
		}
		s.siteLogsMu.Lock()
		var live []os.FileInfo
		for _, ids := range s.siteLogs {
			live = append(live, ids...)
		}
		s.siteLogsMu.Unlock()
		for _, fi := range live {
			if os.SameFile(fi, g.auditID) {
				return fmt.Errorf("audit_log %s is still open as a site log of the running configuration; give the audit log a file of its own, or try again once that site log is closed", g.cfg.AuditLog)
			}
		}
	}
	for _, fi := range g.siteLogs {
		for _, a := range s.audit.Files() {
			if os.SameFile(fi, a) {
				return fmt.Errorf("a site log is the audit file still in use (%s); give it a file of its own", fi.Name())
			}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Server) newSite(g *generation, site *model.Site) (*siteRuntime, error) {
	rt := &siteRuntime{
		audit:    s.audit,
		upgraded: &s.upgraded,
		site:     site,
		headers:  site.SecurityHeaders,
		maxBody:  site.Limits.MaxRequestBody,
		php:      g.php,
		phpSite:  site.UsesPHP(),
		tlsAuto:  site.TLS == model.TLSAutomatic,
		stats:    s.siteStatsFor(site.Name),

		upstreams: g.upstream,
		caches:    g.caches,
	}
	rt.compress = s.compressConfig(site, rt.stats)

	access, err := s.logWriter(g, site.Logs.Access, s.opts.Stdout)
	if err != nil {
		return nil, fmt.Errorf("site %q: access log: %w", site.Name, err)
	}
	rt.access = logging.NewAccess(access)
	// The error log is opened (so a bad path fails at start) and used for the
	// handler's own error reports.
	errw, err := s.logWriter(g, site.Logs.Error, s.opts.Stderr)
	if err != nil {
		return nil, fmt.Errorf("site %q: error log: %w", site.Name, err)
	}
	siteLog := logging.NewErrorLogger(errw, site.Name)

	rt.log = siteLog
	rt.handlers = map[string]*staticfiles.Handler{}

	// One resolver per distinct document root, one handler per root and index list.
	resolvers := map[string]*fspath.Resolver{}
	addRoot := func(root string, index []string) error {
		if root == "" {
			return nil
		}
		key := filesKey(root, index)
		if rt.handlers[key] != nil {
			return nil
		}
		res := resolvers[root]
		if res == nil {
			var err error
			res, err = fspath.New(root, fspath.Policy{
				Symlinks:      symlinkPolicy(site.Symlinks),
				AllowDotfiles: site.Dotfiles == model.DotfilesAllow,
			})
			if err != nil {
				return fmt.Errorf("site %q: %w", site.Name, err)
			}
			resolvers[root] = res
			g.closers = append(g.closers, res)
		}
		opts := staticfiles.Options{Index: index, Logger: siteLog, ErrorFn: httpError}
		if c := site.Compression; c != nil && c.Precompressed {
			opts.Precompressed = c.Algorithms
		}
		rt.handlers[key] = staticfiles.New(res, opts)
		return nil
	}
	var walk func(routes []model.Route) error
	walk = func(routes []model.Route) error {
		for i := range routes {
			if err := addRoot(routes[i].Root, routes[i].Index); err != nil {
				return err
			}
			if err := walk(routes[i].Children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := addRoot(site.Root, site.Index); err != nil {
		return nil, err
	}
	if err := walk(site.Routes); err != nil {
		return nil, err
	}
	if err := walk(site.Named); err != nil {
		return nil, err
	}
	rt.rate = newRateLimit(site.RateLimit)
	rt.routeRates = map[*model.Route]*rateLimit{}
	routeLimits(site.Routes, rt.routeRates)
	routeLimits(site.Named, rt.routeRates)
	rt.defaultFiles = rt.handlers[filesKey(site.Root, site.Index)]
	rt.resolvers = resolvers
	// The names of the site's security_headers: .htaccess files and proxied
	// backends can't change them.
	rt.protected = map[string]bool{}
	for _, h := range site.SecurityHeaders {
		rt.protected[http.CanonicalHeaderKey(h.Name)] = true
	}
	if site.HTAccess != nil {
		rt.ht = newHTRuntime(site.HTAccess, siteLog)
		rt.ht.audit, rt.ht.site = s.audit, site.Name
	}

	if site.BasicAuth != nil {
		a, err := newSiteAuth(site.BasicAuth, site.Name, s.audit, siteLog.Error)
		if err != nil {
			return nil, fmt.Errorf("site %q: %w", site.Name, err)
		}
		rt.basicAuth = a
	}
	if site.ClientAuth != nil {
		p, err := newClientAuthPolicy(site.ClientAuth)
		if err != nil {
			return nil, fmt.Errorf("site %q: %w", site.Name, err)
		}
		rt.clientAuth = p
	}
	if site.TLS == model.TLSManual {
		cert, err := loadCertificate(site, s.log, s.opts.Now())
		if err != nil {
			return nil, err
		}
		rt.cert = cert
	}
	return rt, nil
}

func symlinkPolicy(p string) fspath.SymlinkPolicy {
	switch p {
	case model.SymlinksFollow:
		return fspath.SymlinksFollow
	case model.SymlinksOwnerMatch:
		return fspath.SymlinksOwnerMatch
	}
	return fspath.SymlinksDeny
}

// logWriter returns where a log goes: nowhere, a file, or the default stream.
func (s *Server) logWriter(g *generation, t model.LogTarget, def io.Writer) (io.Writer, error) {
	switch {
	case t.Off:
		return io.Discard, nil
	case t.Path != "":
		f, err := logging.OpenFile(t.Path)
		if err != nil {
			return nil, err
		}
		if of, ok := f.(*os.File); ok {
			fi, err := of.Stat()
			if err != nil {
				f.Close()
				return nil, err // without its identity it could not be kept apart from the audit file
			}
			if g.auditID != nil && os.SameFile(fi, g.auditID) {
				// Its lines would go into the audit log unlimited and uncounted (the compiler refuses the same path;
				// this catches a link or another spelling of it).
				f.Close()
				return nil, fmt.Errorf("log file %s is the audit_log file; give the audit log a file of its own", t.Path)
			}
			g.siteLogs = append(g.siteLogs, fi) // its identity, compared later without any I/O
		}
		g.closers = append(g.closers, f)
		g.logFiles++
		return f, nil
	}
	return def, nil
}

// Start binds every listener and begins serving. If any listener can't be
// bound, nothing is left running and the error says which one.
func (s *Server) Start() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	return s.Activate()
}

// Prepare binds every listener (or takes the inherited socket) without serving yet. A new binary in an upgrade
// prepares, tells the old process, and activates only when the old one agrees, so that nothing it accepted is lost
// if the upgrade is called off. If any listener can't be bound, nothing is left open.
func (s *Server) Prepare() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prepared {
		return errors.New("server already started")
	}
	defer func() { s.inherit = nil }() // only the first start takes inherited sockets
	for _, bl := range s.listeners {
		if err := s.bindTCP(bl); err != nil {
			s.releaseBound()
			return fmt.Errorf("listener %q: %w", bl.conf.Name, err)
		}
	}
	if err := s.startMetrics(s.gen.Load().cfg); err != nil {
		s.releaseBound()
		return err
	}
	s.prepared = true
	return nil
}

// Activate begins serving on the listeners Prepare bound.
func (s *Server) Activate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.prepared || s.started {
		return errors.New("server not prepared, or already started")
	}
	limits := s.gen.Load().cfg.Limits
	for _, bl := range s.listeners {
		if !bl.conf.HTTP3 {
			continue
		}
		if err := s.startH3(bl, limits); err != nil {
			s.releaseBound()
			return fmt.Errorf("listener %q: %w", bl.conf.Name, err)
		}
	}
	s.started = true
	if s.metrics != nil {
		go s.metrics.serve(s.errc)
		s.log.Info("metrics listening", "address", s.metrics.ln.Addr().String())
	}
	for _, bl := range s.listeners {
		s.startServing(bl)
	}
	s.manageCertificates(s.gen.Load().cfg)
	return nil
}

// Release closes what Prepare opened (sockets, document roots, log files), for a start that is called off before
// Activate. It does nothing once the server serves: use Shutdown then.
func (s *Server) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		s.releaseBound()
	}
}

// releaseBound closes what Start had bound when it fails. A server that failed
// to start can't be started again, so the document roots and log files that New
// opened are released too.
func (s *Server) releaseBound() {
	if s.released {
		return
	}
	s.released = true
	for _, other := range s.listeners {
		if other.ln != nil {
			other.ln.Close()
			other.ln = nil
		}
		if other.udp != nil {
			other.udp.Close()
			other.udp = nil
		}
		if other.h3 != nil {
			other.h3.stop(context.Background())
			other.h3 = nil
		}
	}
	if s.metrics != nil {
		s.metrics.ln.Close()
		s.metrics = nil
	}
	s.gen.Load().closeNow()
	s.closeCaches()
	s.audit.Close(time.Second)
}

func (s *Server) serve(bl *boundListener) {
	defer close(bl.served)
	var err error
	if bl.https {
		err = bl.srv.ServeTLS(bl.ln, "", "") // certificates come from TLSConfig.GetCertificate
	} else {
		err = bl.srv.Serve(bl.ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !bl.retired.Load() {
		s.errc <- fmt.Errorf("listener %q: %w", bl.conf.Name, err)
	}
}

// Errors delivers a listener's failure if it stops serving unexpectedly.
func (s *Server) Errors() <-chan error { return s.errc }

// Addrs returns the address each listener is bound to, by listener name.
// It is only meaningful after Start (the port may have been chosen by the OS).
func (s *Server) Addrs() map[string]net.Addr {
	out := map[string]net.Addr{}
	for _, bl := range s.listenerList() {
		if bl.ln != nil {
			out[bl.conf.Name] = bl.ln.Addr()
		}
	}
	return out
}

// DroppedRequests reports how many requests net/http rejected or saw abandoned
// before they reached a handler (malformed, too large, too slow).
func (s *Server) DroppedRequests() uint64 { return s.tracker.dropped.Load() }

// RejectedConnections reports how many connections were closed because the
// connection limit was reached.
func (s *Server) RejectedConnections() uint64 { return s.limiter.rejected.Load() }

// RejectedPerIPConnections reports how many connections were closed because
// their client address had too many open.
func (s *Server) RejectedPerIPConnections() uint64 { return s.limiter.rejectedIP.Load() }

// ShutdownAfterHandover is Shutdown for a process whose sockets a new binary has taken over (binary upgrade): no
// request that reached this process may go unanswered. net/http's own ways to wind down (Shutdown, and
// SetKeepAlivesEnabled(false), which closes idle connections at once) drop a connection whose first request has not
// fully arrived after about 5 seconds, though the header timeout may allow more; and a connection accepted just before
// the listener closed is in that state. So this process first stops accepting, makes every answer close its
// connection and closes the connections that wait idle between requests, and waits until each connection it
// accepted has had its answer (a new one for as long as the header timeout allows its first request to take), while
// the new process accepts everything new. Shutdown then finds only connections that have nothing more to send.
func (s *Server) ShutdownAfterHandover(ctx context.Context) error {
	s.BeginShutdown()
	s.handingOver.Store(true)
	list := s.listenerList()
	for _, bl := range list {
		bl.stopAccepting(true)
	}
	for _, bl := range list {
		if bl.served == nil {
			continue
		}
		select {
		case <-bl.served:
		case <-ctx.Done():
			bl.abortPending() // PROXY headers still on their way: the deadline has passed
			<-bl.served
		}
	}
	grace := max(newConnGrace, time.Duration(s.gen.Load().cfg.Limits.HeaderTimeout))
	for ctx.Err() == nil {
		s.tracker.closeIdle(grace) // also those that became idle after an answer that began before handingOver was set
		if s.tracker.busy(grace) == 0 {
			break
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	// WebSockets and other upgraded connections are not requests net/http waits for. They end when their client or
	// their backend closes them; wait for that for a long while (the new process serves everything new), then go.
	wait := s.upgradeWait
	if wait <= 0 {
		wait = upgradeWaitDefault
	}
	if n := s.upgraded.Load(); n > 0 {
		s.log.Info("binary upgrade: waiting for upgraded connections (WebSocket) to end", "open", n, "at_most", wait.String())
		deadline := time.NewTimer(wait)
		defer deadline.Stop()
	waitUpgraded:
		for s.upgraded.Load() > 0 {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-deadline.C:
				s.log.Warn("binary upgrade: upgraded connections still open, closing them", "open", s.upgraded.Load())
				break waitUpgraded
			}
		}
	}
	return s.Shutdown(ctx)
}

// upgradeWaitDefault is how long the old process of a binary upgrade waits for WebSockets (they are not cut by the
// 30-second limit of the normal shutdown). A stop or a kill (systemd's TimeoutStopSec) still ends it sooner.
const upgradeWaitDefault = 10 * time.Minute

// Shutdown stops accepting connections, lets running requests finish until ctx
// ends, then closes everything. It is safe to call more than once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.BeginShutdown()
	var wg sync.WaitGroup
	list := s.listenerList()
	errs := make(chan error, 2*len(list))
	if s.metrics != nil {
		s.metrics.stop(ctx)
	}
	for _, bl := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if bl.h3 != nil {
				if err := bl.h3.stop(ctx); err != nil {
					errs <- fmt.Errorf("listener %q (HTTP/3): %w", bl.conf.Name, err)
				}
			}
			if err := bl.srv.Shutdown(ctx); err != nil {
				bl.srv.Close() // the deadline passed: drop what is left
				errs <- fmt.Errorf("listener %q: %w", bl.conf.Name, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	s.reloadMu.Lock() // a reload in progress finishes first
	s.gen.Load().closeNow()
	// The audit log takes the operator records that still come (the stop itself, a request finishing) for a moment,
	// then closes; the owner of the process closes it at once with Audit().Close when it is done.
	s.audit.SetFile(nil)
	s.closeACME()
	s.closeCaches()
	s.reloadMu.Unlock()
	return errors.Join(drain(errs)...)
}

func drain(c <-chan error) []error {
	var out []error
	for e := range c {
		out = append(out, e)
	}
	return out
}

// Audit is the security audit log. It records nothing while the configuration names no audit_log.
func (s *Server) Audit() *audit.Log { return s.audit }
