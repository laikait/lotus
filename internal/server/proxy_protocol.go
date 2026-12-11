package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/proxyproto"
)

// A listener with proxy_protocol on takes connections only from the load balancers in proxy_protocol_from, and each
// must start with a PROXY header; the client address in it replaces the load balancer's for everything that follows.
// The header is read before TLS, outside the accept loop: a slow or silent connection holds one of a bounded number
// of pending slots for at most proxyHeaderTimeout and never delays the others.

// Variables only so that tests can make them small.
var (
	// proxyHeaderTimeout is how long a connection has, from its accept, to send the whole header.
	proxyHeaderTimeout = 3 * time.Second
	// maxPendingProxyHeaders bounds the connections whose header is still being read, over all listeners.
	maxPendingProxyHeaders = 128
)

// proxyStats counts what happened to PROXY protocol connections, over all listeners.
type proxyStats struct {
	pending      chan struct{} // one entry per connection whose header is being read
	untrusted    atomic.Uint64 // the peer is not in proxy_protocol_from
	invalid      atomic.Uint64 // no header, a malformed one, or the connection ended before it was complete
	timeout      atomic.Uint64 // the header did not arrive in time
	pendingLimit atomic.Uint64 // too many headers being read already
	log          logLimiter
	logq         chan proxyWarning // see warn
	logging      atomic.Bool       // a writeLog goroutine runs
	audit        *audit.Log        // the Server's audit log; nil in tests
}

func newProxyStats() *proxyStats {
	return &proxyStats{pending: make(chan struct{}, maxPendingProxyHeaders), log: logLimiter{burst: 10, every: 200 * time.Millisecond},
		logq: make(chan proxyWarning, 32)}
}

// proxyListener is the net.Listener that http.Server serves for a listener with proxy_protocol on. It owns every
// connection until Accept has returned it.
type proxyListener struct {
	raw   net.Listener
	from  []netip.Prefix
	lim   *connLimiter
	stats *proxyStats
	log   *slog.Logger
	name  string

	start  sync.Once
	ready  chan net.Conn // connections whose header was read, handed to Accept
	done   chan struct{} // closed when no connection can come any more (the accept loop and every reader ended)
	err    error         // why the accept loop ended; read after done
	closed atomic.Bool
	stop   chan struct{} // closed with closed: ends a pause of the accept loop

	// Aborting closes the connections whose header is being read and hands none over any more.
	abortOnce sync.Once
	aborted   chan struct{}
	mu        sync.Mutex
	pending   map[net.Conn]struct{}
}

func newProxyListener(raw net.Listener, from []netip.Prefix, lim *connLimiter, stats *proxyStats, log *slog.Logger, name string) *proxyListener {
	return &proxyListener{raw: raw, from: from, lim: lim, stats: stats, log: log, name: name,
		ready: make(chan net.Conn), done: make(chan struct{}), aborted: make(chan struct{}), pending: map[net.Conn]struct{}{}, stop: make(chan struct{})}
}

// Accept returns the next connection whose header was read. The accept loop starts on the first call, so a socket
// that is bound but not served yet (a binary upgrade that prepares) takes no connection.
func (l *proxyListener) Accept() (net.Conn, error) {
	l.start.Do(func() { go l.run() })
	for {
		var c net.Conn
		select {
		case <-l.aborted:
			// The readers end by themselves; don't wait for them (one may be stuck writing a log line).
			return nil, net.ErrClosed
		case c = <-l.ready:
		case <-l.done:
			// A reader may have handed over a connection just before the last one ended.
			select {
			case c = <-l.ready:
			default:
				return nil, l.err
			}
		}
		if l.isAborted() {
			c.Close()
			continue
		}
		return c, nil
	}
}

// Close stops taking connections and closes the ones whose header is still being read: a reload that replaced this
// listener (its allow list may have changed), a stop. http.Server calls it.
func (l *proxyListener) Close() error {
	err := l.stopAccepting()
	l.abort()
	return err
}

// stopAccepting closes the socket but lets the connections whose header is being read finish (within
// proxyHeaderTimeout); Accept returns them, and fails once they are all done. A binary upgrade uses it: the load
// balancer handed those connections to this process, and the new one will never see them. abort ends the wait.
func (l *proxyListener) stopAccepting() error {
	if l.closed.Swap(true) {
		return nil
	}
	close(l.stop)
	err := l.raw.Close()
	l.start.Do(func() { // never served: nothing is pending
		l.err = net.ErrClosed
		close(l.done)
	})
	return err
}

// abort closes every connection whose header is being read; none is handed over any more.
func (l *proxyListener) abort() {
	l.abortOnce.Do(func() {
		close(l.aborted)
		l.mu.Lock()
		for c := range l.pending {
			c.Close()
		}
		l.mu.Unlock()
	})
}

func (l *proxyListener) isAborted() bool {
	select {
	case <-l.aborted:
		return true
	default:
		return false
	}
}

func (l *proxyListener) Addr() net.Addr { return l.raw.Addr() }

// run accepts connections until the socket is closed and starts a reader for each.
func (l *proxyListener) run() {
	var readers sync.WaitGroup
	defer func() {
		readers.Wait()
		close(l.done)
	}()
	var delay time.Duration
	for {
		conn, err := l.raw.Accept()
		if err != nil {
			if l.closed.Load() {
				l.err = net.ErrClosed // stopped on purpose, whatever the socket said
				return
			}
			var ne net.Error
			//lint:ignore SA1019 net/http's Serve retries the same errors (such as too many open files)
			if errors.As(err, &ne) && ne.Temporary() {
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				select {
				case <-time.After(delay):
				case <-l.stop:
				}
				continue
			}
			l.err = err
			return
		}
		delay = 0
		accepted := time.Now()
		peer := tcpAddrPort(conn.RemoteAddr())
		if !l.allowed(peer.Addr()) {
			conn.Close()
			l.audit(peer.Addr(), "untrusted_peer") // before the count: a test that sees the count finds the record
			l.stats.untrusted.Add(1)
			l.warn("a connection from an address not in proxy_protocol_from was refused", peer.Addr())
			continue
		}
		release, ok := l.lim.acquireGlobal()
		if !ok {
			conn.Close()
			continue
		}
		select {
		case l.stats.pending <- struct{}{}:
		default:
			release()
			conn.Close()
			l.stats.pendingLimit.Add(1)
			l.warn("too many PROXY protocol headers are being read at once; a connection was refused", peer.Addr())
			continue
		}
		l.mu.Lock()
		l.pending[conn] = struct{}{}
		l.mu.Unlock()
		if l.isAborted() { // abort ran before the connection was in the list
			conn.Close()
		}
		readers.Add(1)
		go func() {
			defer readers.Done()
			l.read(conn, peer, accepted, release)
		}()
	}
}

// read reads the header of one connection and hands the connection to Accept, or closes it.
func (l *proxyListener) read(conn net.Conn, peer netip.AddrPort, accepted time.Time, release func()) {
	_ = conn.SetReadDeadline(accepted.Add(proxyHeaderTimeout))
	br := bufio.NewReaderSize(conn, proxyproto.MinBufferSize)
	h, err := proxyproto.Read(br)
	<-l.stats.pending
	l.mu.Lock()
	delete(l.pending, conn)
	l.mu.Unlock()
	fail := func() {
		conn.Close()
		release()
	}
	if l.isAborted() {
		fail()
		return
	}
	if err != nil {
		fail() // the socket and its slot go before anything is logged
		if errors.Is(err, os.ErrDeadlineExceeded) {
			l.stats.timeout.Add(1)
			l.warn("a connection did not send its PROXY protocol header in time", peer.Addr())
		} else {
			l.audit(peer.Addr(), "invalid_header")
			l.stats.invalid.Add(1)
			l.warn("a connection had no valid PROXY protocol header: "+err.Error(), peer.Addr())
		}
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		fail()
		return
	}
	client := peer
	if !h.Local {
		client = netip.AddrPortFrom(h.Source.Addr().Unmap(), h.Source.Port())
	}
	free, ok := l.lim.acquirePerIP(client.Addr())
	if !ok {
		fail()
		return
	}
	pc := &proxyConn{Conn: conn, peer: peer, remote: net.TCPAddrFromAddrPort(client)}
	if br.Buffered() > 0 {
		pc.br = br // bytes that came with the header (a TLS ClientHello, a request) are read first
	}
	lc := &limitConn{Conn: pc, release: func() { free(); release() }}
	select {
	case l.ready <- lc:
	case <-l.aborted:
		lc.Close()
	}
}

func (l *proxyListener) allowed(a netip.Addr) bool { return prefixesContain(l.from, a) }

func prefixesContain(list []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// proxyPeerKey is the context key of the load balancer's address of a request on a PROXY protocol listener.
type proxyPeerKey struct{}

// proxyConnOf finds the proxyConn under a connection that http.Server serves (through TLS and the limiter).
func proxyConnOf(c net.Conn) *proxyConn {
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	if lc, ok := c.(*limitConn); ok {
		c = lc.Conn
	}
	pc, _ := c.(*proxyConn)
	return pc
}

// admits reports whether a request on a connection of the listener named listener may use the configuration of g.
// The connection was admitted under the configuration current when it arrived; a reload since then may have changed
// the listener. A connection that came with a PROXY header (ctx holds its load balancer's address) needs g's listener
// of that name to read PROXY headers from that balancer; a direct connection needs g's listener not to read them (its
// address would be the balancer's, believed as the client's). A listener that g no longer has keeps direct
// connections (they find no site) and refuses PROXY ones.
func (g *generation) admits(ctx context.Context, listener string) bool {
	peer, proxied := ctx.Value(proxyPeerKey{}).(netip.AddrPort)
	for i := range g.cfg.Listeners {
		l := &g.cfg.Listeners[i]
		if l.Name != listener {
			continue
		}
		if !proxied {
			return !l.ProxyProtocol
		}
		return l.ProxyProtocol && prefixesContain(l.ProxyFrom, peer.Addr())
	}
	return !proxied
}

// audit records a refused connection in the audit log (timeouts and a full pending table are only counted: they
// say nothing about who may connect). peer is the connection's own address; what a header claimed is not trusted.
func (l *proxyListener) audit(peer netip.Addr, reason string) {
	l.stats.audit.Record(audit.Record{Event: "http.proxy_protocol_denied", Channel: audit.ChannelHTTP,
		SourceIP: audit.IP(peer), Listener: l.name, Outcome: audit.Denied, Reason: reason})
}

// proxyWarning is a log line waiting in proxyStats.logq.
type proxyWarning struct {
	log   *slog.Logger
	msg   string
	attrs []any
}

// warn logs a refused connection without ever waiting: the line goes to a small queue that one goroutine writes
// out, and is dropped when the queue is full (the counters still have it). A blocked log output must not stop the
// accept loop or keep reader goroutines alive.
func (l *proxyListener) warn(msg string, peer netip.Addr) {
	ok, suppressed := l.stats.log.allow()
	if !ok {
		return
	}
	attrs := []any{"listener", l.name, "peer", peer.String()}
	if suppressed > 0 {
		attrs = append(attrs, "similar_events_not_logged", suppressed)
	}
	select {
	case l.stats.logq <- proxyWarning{log: l.log, msg: msg, attrs: attrs}:
	default:
		return
	}
	if l.stats.logging.CompareAndSwap(false, true) {
		go l.stats.writeLog()
	}
}

// writeLog writes the queued warnings and ends when the queue is empty (no goroutine is left behind once
// connections stop being refused, or after a shutdown).
func (s *proxyStats) writeLog() {
	for {
		select {
		case w := <-s.logq:
			w.log.Warn(w.msg, w.attrs...)
			continue
		default:
		}
		s.logging.Store(false)
		// A warning queued between the empty check and the Store found logging still true and started nothing.
		if len(s.logq) == 0 || !s.logging.CompareAndSwap(false, true) {
			return
		}
	}
}

// tcpAddrPort is the address of a TCP peer, with an IPv4-mapped IPv6 address in IPv4 form.
func tcpAddrPort(a net.Addr) netip.AddrPort {
	if t, ok := a.(*net.TCPAddr); ok {
		ap := t.AddrPort()
		return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	return netip.AddrPort{}
}

// proxyConn is a connection whose header was read: RemoteAddr is the client the header named (or the load balancer
// for a header without an address), and the bytes that were read past the header come first.
type proxyConn struct {
	net.Conn
	peer   netip.AddrPort // the load balancer
	remote *net.TCPAddr
	br     *bufio.Reader // nil once its bytes are used
}

func (c *proxyConn) RemoteAddr() net.Addr { return c.remote }

func (c *proxyConn) Read(p []byte) (int, error) {
	if c.br != nil {
		if c.br.Buffered() > 0 {
			return c.br.Read(p)
		}
		c.br = nil
	}
	return c.Conn.Read(p)
}
