package server

import (
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/laikait/lotus/internal/cache"
	"github.com/laikait/lotus/internal/clientip"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/fastcgi"
	"github.com/laikait/lotus/internal/logging"
	"github.com/laikait/lotus/internal/phpproc"
	"github.com/laikait/lotus/internal/proxy"
	"github.com/laikait/lotus/internal/vhost"
)

// generation is everything a configuration needs at request time: the sites,
// the virtual host table of each listener, the client IP rules, and the files
// and log handles they hold. A generation never changes after it is built.
// Reload builds a new one beside the old and swaps it in atomically, so a
// request sees one consistent configuration from start to finish.
type generation struct {
	number   uint64 // 1 for the first configuration, +1 for each reload
	logFiles int    // log files this generation opened
	cfg      *model.Config
	tables   map[string]*vhost.Table[*siteRuntime] // by listener name
	clients  *clientip.Resolver
	fallback *logging.Access       // access log for requests that reach no site
	php      map[string]phpBackend // the PHP backends, by name
	upstream map[string]*proxy.Upstream
	caches   map[string]*cache.Store // the response cache zones, by name (owned by the Server)
	// cachePlans are the changes to the cache zones that publishing this generation applies (see cachePlan).
	cachePlans []*cachePlan
	sites      map[string]*siteRuntime // by site name

	mu      sync.Mutex
	refs    int  // requests using this generation
	retired bool // replaced by a newer one; closes when the last request is done
	closed  bool
	closers []io.Closer // document roots and log files

	// auditFile is the audit log this configuration names, opened by buildGeneration. publish hands it to the
	// Server's audit.Log, which owns it from then on; a generation that is never published closes it.
	auditFile  *os.File
	auditID    os.FileInfo // its identity, from Stat when opened
	auditOwned bool
	// siteLogs are the site log files this generation opened (also in closers); a published generation is listed in
	// the Server's siteLogs until it closes, and forget takes it out.
	siteLogs []os.FileInfo // identities, from Stat when opened
	forget   func()
}

// acquire registers a request. It fails only for a generation whose resources
// are already closed, in which case the caller loads the current one again.
func (g *generation) acquire() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.refs++
	return true
}

// release ends a request's use of g.
func (g *generation) release() {
	g.mu.Lock()
	g.refs--
	closeNow := g.retired && g.refs == 0 && !g.closed
	if closeNow {
		g.closed = true
	}
	g.mu.Unlock()
	if closeNow {
		g.closeAll()
	}
}

// retire marks g as replaced. Its files and logs are closed once no request
// uses it any more (at once if none does).
func (g *generation) retire() {
	g.mu.Lock()
	g.retired = true
	closeNow := g.refs == 0 && !g.closed
	if closeNow {
		g.closed = true
	}
	g.mu.Unlock()
	if closeNow {
		g.closeAll()
	}
}

// closeNow closes the resources regardless of running requests (shutdown).
func (g *generation) closeNow() {
	g.mu.Lock()
	already := g.closed
	g.closed = true
	g.mu.Unlock()
	if !already {
		g.closeAll()
	}
}

func (g *generation) closeAll() {
	for _, c := range g.closers {
		c.Close()
	}
	g.closers = nil
	if g.forget != nil {
		g.forget()
	}
	if g.auditOwned && g.auditFile != nil {
		g.auditFile.Close()
		g.auditOwned = false
	}
}

// poolCloser closes a FastCGI connection pool with the generation.
type poolCloser struct{ c *fastcgi.Client }

func (p poolCloser) Close() error {
	p.c.Close()
	return nil
}

// sharedPool is a php-cgi process pool and the generations using it.
type sharedPool struct {
	pool *phpproc.Pool
	refs int
	name string // the first backend that asked for it
	spec phpproc.Spec
}

// PHPPoolInfo describes one managed php-cgi pool.
type PHPPoolInfo struct {
	Name      string
	Command   string
	Processes int // wanted
	Alive     int // running now
	Restarts  int64
}

// PHPPools lists the managed php-cgi pools in use, sorted by name.
func (s *Server) PHPPools() []PHPPoolInfo {
	s.poolMu.Lock()
	defer s.poolMu.Unlock()
	out := make([]PHPPoolInfo, 0, len(s.pools))
	for _, sp := range s.pools {
		out = append(out, PHPPoolInfo{Name: sp.name, Command: sp.spec.Command, Processes: sp.spec.Processes, Alive: sp.pool.Alive(), Restarts: sp.pool.Restarts()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// restartWait is how long RestartPHPPool waits for the new processes. A process busy with a long request is replaced
// when that request ends, which can be later.
const restartWait = 10 * time.Second

// RestartPHPPool replaces the processes of the managed pool with this backend name, gently (see phpproc.Pool.RecycleAll),
// and waits until they run again (up to restartWait). It returns false if no pool of that name runs.
func (s *Server) RestartPHPPool(name string) bool {
	s.poolMu.Lock()
	var recycled []*phpproc.Pool
	for _, sp := range s.pools {
		if sp.name == name {
			sp.pool.RecycleAll()
			recycled = append(recycled, sp.pool)
		}
	}
	s.poolMu.Unlock()
	for _, p := range recycled { // the lock is not held while waiting: reloads must not be blocked by this
		p.WaitReplaced(restartWait)
	}
	return len(recycled) > 0
}

// managedPool returns the process pool for a backend with `command`, starting
// it if no generation uses one with the same settings yet. The closer gives the
// generation's hold on it back; the last one stops the processes.
func (s *Server) managedPool(b model.PHPBackend) (phpBackend, io.Closer, error) {
	spec := phpproc.Spec{
		Command:     b.Command,
		Processes:   b.Processes,
		MaxRequests: b.MaxRequests,
		PHPIni:      b.PHPIni,
		Timeout:     time.Duration(b.Timeout),
	}
	key := spec.Key()

	s.poolMu.Lock()
	defer s.poolMu.Unlock()
	sp := s.pools[key]
	if sp == nil {
		pool, err := phpproc.Start(spec, s.log.With("php_backend", b.Name))
		if err != nil {
			return nil, nil, err
		}
		sp = &sharedPool{pool: pool, name: b.Name, spec: spec}
		if s.pools == nil {
			s.pools = map[string]*sharedPool{}
		}
		s.pools[key] = sp
	}
	sp.refs++
	return sp.pool, poolRelease(func() error {
		s.poolMu.Lock()
		defer s.poolMu.Unlock()
		if sp.refs--; sp.refs == 0 {
			delete(s.pools, key)
			sp.pool.Close()
		}
		return nil
	}), nil
}

type poolRelease func() error

func (f poolRelease) Close() error { return f() }
