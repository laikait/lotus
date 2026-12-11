package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// proxySite starts a server with one listener that has proxy_protocol on, allowing the networks in from; its only
// route echoes the client IP and blocks 198.51.100.0/24 (like clientIPSite). 127.0.0.0/8 is a trusted proxy, so
// that the tests can show that forwarding headers are not read on such a listener.
func proxySite(t *testing.T, from []string, mutate ...func(*model.Config)) (*harness, string) {
	t.Helper()
	s := siteConf("a.test", docroot(t, "x"), "http")
	s.Routes = []model.Route{{
		Kind: model.RoutePrefix, Path: "/", Root: s.Root, Index: s.Index, MaxRequestBody: s.Limits.MaxRequestBody,
		Actions: ret(200, "ip={remote_ip}"),
		Matches: []model.Match{{
			ClientIP: &model.ClientIPCond{Networks: []netipPrefix{mustPrefix("198.51.100.0/24")}},
			Actions:  ret(403, "blocked"),
		}},
	}}
	cfg := baseConfig(s)
	cfg.TrustedProxies = []netip.Prefix{mustPrefix("127.0.0.0/8")}
	cfg.Listeners[0].ProxyProtocol = true
	for _, f := range from {
		cfg.Listeners[0].ProxyFrom = append(cfg.Listeners[0].ProxyFrom, mustPrefix(f))
	}
	for _, m := range mutate {
		m(cfg)
	}
	h := start(t, cfg)
	return h, h.addr("http")
}

func v1Header(src string, port int) []byte {
	return fmt.Appendf(nil, "PROXY TCP4 %s 10.0.0.1 %d 80\r\n", src, port)
}

func v2Header(src netip.Addr, port uint16) []byte {
	b := []byte("\r\n\r\n\x00\r\nQUIT\n\x21")
	var body []byte
	if src.Is4() {
		b = append(b, 0x11)
		body = append(src.AsSlice(), 10, 0, 0, 1)
	} else {
		b = append(b, 0x21)
		body = append(src.AsSlice(), netip.MustParseAddr("2001:db8::1").AsSlice()...)
	}
	body = binary.BigEndian.AppendUint16(body, port)
	body = binary.BigEndian.AppendUint16(body, 80)
	body = append(body, 0x04, 0, 2, 0, 0) // a NOOP TLV
	b = binary.BigEndian.AppendUint16(b, uint16(len(body)))
	return append(b, body...)
}

// proxyClient is a client whose every connection starts with the header that hdr gives.
func proxyClient(hdr func() []byte, tlsConf *tls.Config) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			ForceAttemptHTTP2: tlsConf != nil,
			TLSClientConfig:   tlsConf,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				if _, err := c.Write(hdr()); err != nil {
					c.Close()
					return nil, err
				}
				return c, nil
			},
		},
	}
}

func getWith(t *testing.T, c *http.Client, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Host = "a.test"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, strings.TrimSpace(string(b))
}

func TestProxyProtocolGivesTheClientAddress(t *testing.T) {
	h, addr := proxySite(t, []string{"127.0.0.1/32", "::1/128"})
	for _, c := range []struct {
		name string
		hdr  []byte
		want string
	}{
		{"v1", v1Header("203.0.113.7", 41000), "203.0.113.7"},
		{"v2 ipv4", v2Header(netip.MustParseAddr("203.0.113.8"), 41001), "203.0.113.8"},
		{"v2 ipv6", v2Header(netip.MustParseAddr("2001:db8::77"), 41002), "2001:db8::77"},
		{"v1 unknown", []byte("PROXY UNKNOWN\r\n"), "127.0.0.1"},
		{"v2 local", []byte("\r\n\r\n\x00\r\nQUIT\n\x20\x00\x00\x00"), "127.0.0.1"},
	} {
		hdr := c.hdr
		cl := proxyClient(func() []byte { return hdr }, nil)
		// The forwarding headers are not read on this listener, though loopback is in trusted_proxies.
		resp, body := getWith(t, cl, "http://"+addr+"/", map[string]string{"X-Forwarded-For": "192.0.2.99", "Forwarded": "for=192.0.2.98"})
		if resp.StatusCode != 200 || body != "ip="+c.want {
			t.Errorf("%s: %d %q, want ip=%s", c.name, resp.StatusCode, body, c.want)
		}
	}
	// match client_ip uses the address of the header.
	cl := proxyClient(func() []byte { return v1Header("198.51.100.9", 1) }, nil)
	if resp, body := getWith(t, cl, "http://"+addr+"/", nil); resp.StatusCode != 403 {
		t.Errorf("client_ip match: %d %q", resp.StatusCode, body)
	}
	if log := waitForLog(h, "203.0.113.7 - -"); !strings.Contains(log, "203.0.113.7 - -") || strings.Contains(log, "192.0.2.99") {
		t.Errorf("the access log must record the header's client:\n%s", log)
	}
}

func TestProxyProtocolOverTLSAndHTTP2(t *testing.T) {
	cert := validCert(t, "a.test")
	_, addr := proxySite(t, []string{"127.0.0.1/32"}, func(cfg *model.Config) {
		cfg.Listeners[0].HTTPS = true
		s := &cfg.Sites[0]
		s.TLS, s.Certificate, s.CertificateKey = model.TLSManual, cert.certPath, cert.keyPath
	})
	pool := x509.NewCertPool()
	pool.AddCert(cert.cert)
	for _, hdr := range [][]byte{v1Header("203.0.113.20", 5000), v2Header(netip.MustParseAddr("203.0.113.21"), 5001)} {
		cl := proxyClient(func() []byte { return hdr }, &tls.Config{RootCAs: pool, ServerName: "a.test"})
		resp, body := getWith(t, cl, "https://"+addr+"/", nil)
		if resp.ProtoMajor != 2 {
			t.Errorf("HTTP/%d, want HTTP/2", resp.ProtoMajor)
		}
		if !strings.HasPrefix(body, "ip=203.0.113.2") {
			t.Errorf("body %q", body)
		}
	}
}

// expectClosed reports whether the server closes c without sending anything.
func expectClosed(t *testing.T, c net.Conn, within time.Duration) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(within))
	b := make([]byte, 64)
	n, err := c.Read(b)
	if n > 0 {
		t.Errorf("the server answered %q", b[:n])
		return
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Errorf("the connection was not closed within %v", within)
	}
}

func TestSecurityProxyProtocolRejectsUntrustedPeer(t *testing.T) {
	h, addr := proxySite(t, []string{"192.0.2.1/32"}) // not the test's loopback address
	c, err := net.Dial("tcp", addr)
	must(t, err)
	defer c.Close()
	c.Write(append(v1Header("203.0.113.7", 1), "GET / HTTP/1.1\r\nHost: a.test\r\n\r\n"...))
	expectClosed(t, c, 3*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for h.srv.proxy.untrusted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.srv.proxy.untrusted.Load(); got != 1 {
		t.Errorf("untrusted = %d", got)
	}
}

func TestSecurityProxyProtocolRejectsMalformedOrMissingHeader(t *testing.T) {
	h, addr := proxySite(t, []string{"127.0.0.1/32"})
	for _, in := range []string{
		"GET / HTTP/1.1\r\nHost: a.test\r\n\r\n",                                      // no header
		"PROXY TCP4 203.0.113.7 10.0.0.1 1\r\nGET / HTTP/1.1\r\nHost: a.test\r\n\r\n", // a field missing
		"PROXY TCP4 2001:db8::1 10.0.0.1 1 2\r\nGET / HTTP/1.1\r\n\r\n",               // wrong family
		"\x16\x03\x01\x00\x05hello",                                                   // a TLS ClientHello without a header
	} {
		c, err := net.Dial("tcp", addr)
		must(t, err)
		c.Write([]byte(in))
		expectClosed(t, c, 3*time.Second)
		c.Close()
	}
	// A header that stops short, then the client goes away.
	c, err := net.Dial("tcp", addr)
	must(t, err)
	c.Write([]byte("PROXY TCP4 203.0"))
	c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for h.srv.proxy.invalid.Load() < 5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.srv.proxy.invalid.Load(); got != 5 {
		t.Errorf("invalid = %d, want 5", got)
	}
	waitIdle(t, h)
}

// waitIdle waits until no connection holds a slot of max_connections or a pending header slot.
func waitIdle(t *testing.T, h *harness) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for (len(h.srv.limiter.slots) > 0 || len(h.srv.proxy.pending) > 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n, p := len(h.srv.limiter.slots), len(h.srv.proxy.pending); n > 0 || p > 0 {
		t.Errorf("%d connection slots and %d pending slots still taken", n, p)
	}
}

func shortProxyTimeouts(t *testing.T, timeout time.Duration, pending int) {
	oldT, oldP := proxyHeaderTimeout, maxPendingProxyHeaders
	proxyHeaderTimeout, maxPendingProxyHeaders = timeout, pending
	t.Cleanup(func() { proxyHeaderTimeout, maxPendingProxyHeaders = oldT, oldP })
}

func TestSecurityProxyProtocolSlowHeaderDoesNotBlockAccept(t *testing.T) {
	shortProxyTimeouts(t, 700*time.Millisecond, 128)
	h, addr := proxySite(t, []string{"127.0.0.1/32"})
	// Silent connections, and one that sends a byte now and then: neither holds up the others, and each is closed
	// at the deadline counted from its accept.
	var slow []net.Conn
	for i := 0; i < 5; i++ {
		c, err := net.Dial("tcp", addr)
		must(t, err)
		slow = append(slow, c)
	}
	trickle, err := net.Dial("tcp", addr)
	must(t, err)
	stop := make(chan struct{})
	go func() {
		for _, b := range []byte("PROXY TCP4 203.0.113.7 10.0.0.1 1 2") {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := trickle.Write([]byte{b}); err != nil {
				return
			}
		}
	}()
	defer close(stop)
	cl := proxyClient(func() []byte { return v1Header("203.0.113.30", 1) }, nil)
	began := time.Now()
	if resp, body := getWith(t, cl, "http://"+addr+"/", nil); resp.StatusCode != 200 || body != "ip=203.0.113.30" {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
	if d := time.Since(began); d > 500*time.Millisecond {
		t.Errorf("a good connection waited %v behind the slow ones", d)
	}
	for _, c := range append(slow, trickle) {
		expectClosed(t, c, 2*time.Second)
		c.Close()
	}
	// The socket is closed before the counter goes up.
	if !eventually(func() bool { return h.srv.proxy.timeout.Load() == 6 }) {
		t.Errorf("timeout = %d, want 6", h.srv.proxy.timeout.Load())
	}
	waitIdle(t, h)
}

func TestSecurityProxyProtocolPendingLimit(t *testing.T) {
	shortProxyTimeouts(t, time.Second, 2)
	h, addr := proxySite(t, []string{"127.0.0.1/32"})
	var silent []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", addr)
		must(t, err)
		silent = append(silent, c)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(h.srv.proxy.pending) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	c, err := net.Dial("tcp", addr)
	must(t, err)
	c.Write(v1Header("203.0.113.7", 1))
	expectClosed(t, c, 2*time.Second)
	c.Close()
	if !eventually(func() bool { return h.srv.proxy.pendingLimit.Load() == 1 }) {
		t.Errorf("pending_limit = %d", h.srv.proxy.pendingLimit.Load())
	}
	// Once the silent ones time out, connections are taken again.
	for _, s := range silent {
		expectClosed(t, s, 3*time.Second)
		s.Close()
	}
	cl := proxyClient(func() []byte { return v1Header("203.0.113.31", 1) }, nil)
	if resp, body := getWith(t, cl, "http://"+addr+"/", nil); resp.StatusCode != 200 || body != "ip=203.0.113.31" {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
	waitIdle(t, h)
}

// openWith opens a connection with a header and a request whose answer has not been read yet: it holds its slots.
func openWith(t *testing.T, addr string, hdr []byte) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	must(t, err)
	c.Write(append(hdr, "GET / HTTP/1.1\r\nHost: a.test\r\n\r\n"...))
	br := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	return c, br
}

func TestSecurityProxyProtocolPerIPLimitUsesTheClient(t *testing.T) {
	_, addr := proxySite(t, []string{"127.0.0.1/32"}, func(cfg *model.Config) {
		cfg.Limits.MaxConnectionsPerIP = 1
		cfg.Sites[0].Limits.MaxConnectionsPerIP = 1
	})
	// Two clients behind the one load balancer each get their own allowance (no trusted_proxies exemption is
	// needed, nor given: it would let every client open unlimited connections).
	a, abr := openWith(t, addr, v1Header("203.0.113.40", 1))
	defer a.Close()
	b, bbr := openWith(t, addr, v1Header("203.0.113.41", 1))
	defer b.Close()
	for _, br := range []*bufio.Reader{abr, bbr} {
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", resp, err)
		}
	}
	// A second connection claiming the first client's address is over its limit.
	c, _ := openWith(t, addr, v1Header("203.0.113.40", 2))
	defer c.Close()
	expectClosed(t, c, 3*time.Second)
	// IPv6 clients are counted by /64.
	d, dbr := openWith(t, addr, v2Header(netip.MustParseAddr("2001:db8:1:2::1"), 1))
	defer d.Close()
	if resp, err := http.ReadResponse(dbr, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	e, _ := openWith(t, addr, v2Header(netip.MustParseAddr("2001:db8:1:2::ffff"), 1))
	defer e.Close()
	expectClosed(t, e, 3*time.Second)
}

// In a binary upgrade the old process stops accepting while a header is being read: it still hands that connection
// over, because the load balancer gave it to this process and the new one will never see it.
func TestProxyListenerStopAcceptingFinishesPendingHeaders(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	lim := newConnLimiter(10, 0)
	pl := newProxyListener(raw, []netip.Prefix{mustPrefix("127.0.0.1/32")}, lim, newProxyStats(), discardLogger(), "t")
	got := make(chan net.Conn, 1)
	errc := make(chan error, 1)
	go func() {
		for {
			c, err := pl.Accept()
			if err != nil {
				errc <- err
				return
			}
			got <- c
		}
	}()
	c, err := net.Dial("tcp", raw.Addr().String())
	must(t, err)
	defer c.Close()
	c.Write([]byte("PROXY TCP4 203.0.113.50 10.0.0.1 7 80"))
	deadline := time.Now().Add(2 * time.Second)
	for len(lim.slots) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	pl.stopAccepting()
	if reachable(raw.Addr().String()) {
		t.Error("the socket still accepts after stopAccepting")
	}
	c.Write([]byte("\r\nhello"))
	select {
	case sc := <-got:
		if sc.RemoteAddr().String() != "203.0.113.50:7" {
			t.Errorf("RemoteAddr %v", sc.RemoteAddr())
		}
		b := make([]byte, 5)
		sc.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(sc, b); err != nil || string(b) != "hello" {
			t.Errorf("read %q %v", b, err)
		}
		sc.Close()
	case err := <-errc:
		t.Fatalf("Accept failed before the pending connection was handed over: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("the pending connection was not handed over")
	}
	select {
	case err := <-errc:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("Accept: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Accept did not fail after the last pending connection")
	}
	if len(lim.slots) != 0 {
		t.Errorf("%d slots still taken", len(lim.slots))
	}
}

func TestProxyListenerClosedBeforeServing(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	pl := newProxyListener(raw, nil, newConnLimiter(1, 0), newProxyStats(), discardLogger(), "t")
	pl.Close()
	if _, err := pl.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept: %v", err)
	}
}

func TestReloadTurnsProxyProtocolOnAndOff(t *testing.T) {
	root := docroot(t, "x")
	addr := freeAddr(t)
	cfg := listenersConfig(root, "http")
	cfg.Listeners[0].Address = addr
	h := start(t, cfg)
	on := listenersConfig(root, "http")
	on.Listeners[0].Address = addr
	on.Listeners[0].ProxyProtocol = true
	on.Listeners[0].ProxyFrom = []netip.Prefix{mustPrefix("127.0.0.1/32")}
	must(t, h.srv.Reload(on))
	cl := proxyClient(func() []byte { return v1Header("203.0.113.60", 1) }, nil)
	if resp, body := getWith(t, cl, "http://"+addr+"/", nil); resp.StatusCode != 200 || body != "x" {
		t.Errorf("with the header: %d %q", resp.StatusCode, body)
	}
	if log := waitForLog(h, "203.0.113.60 - -"); !strings.Contains(log, "203.0.113.60 - -") {
		t.Errorf("access log:\n%s", log)
	}
	// Reordering or repeating nothing: the same list keeps the running listener.
	same := listenersConfig(root, "http")
	same.Listeners[0] = on.Listeners[0]
	before := h.srv.listenerList()[0]
	must(t, h.srv.Reload(same))
	if h.srv.listenerList()[0] != before {
		t.Error("an unchanged listener was replaced")
	}
	off := listenersConfig(root, "http")
	off.Listeners[0].Address = addr
	must(t, h.srv.Reload(off))
	if got := bodyOf(t, "http://"+addr, "a.test"); got != "x" {
		t.Errorf("without the header: %q", got)
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Close (a reload that replaced the listener, a stop) closes the connections whose header is being read, at once:
// the allow list they were checked against may be gone, and a stop must not wait for them.
func TestProxyListenerCloseAbortsPendingHeaders(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	lim := newConnLimiter(10, 0)
	pl := newProxyListener(raw, []netip.Prefix{mustPrefix("127.0.0.1/32")}, lim, newProxyStats(), discardLogger(), "t")
	errc := make(chan error, 1)
	go func() {
		for {
			c, err := pl.Accept()
			if err != nil {
				errc <- err
				return
			}
			t.Errorf("a connection was handed over: %v", c.RemoteAddr())
			c.Close()
		}
	}()
	c, err := net.Dial("tcp", raw.Addr().String())
	must(t, err)
	defer c.Close()
	c.Write([]byte("PROXY TCP4 203.0.113.50 10.0.0.1 7 80"))
	deadline := time.Now().Add(2 * time.Second)
	for len(lim.slots) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	began := time.Now()
	pl.Close()
	c.Write([]byte("\r\nhello")) // too late
	select {
	case <-errc:
	case <-time.After(2 * time.Second):
		t.Fatal("Accept did not fail after Close")
	}
	if d := time.Since(began); d > time.Second {
		t.Errorf("Close waited %v for the pending header", d)
	}
	expectClosed(t, c, 2*time.Second)
	<-pl.done // the reader releases its slot after closing the socket
	if len(lim.slots) != 0 {
		t.Errorf("%d slots still taken", len(lim.slots))
	}
}

func TestShutdownDoesNotWaitForPendingHeaders(t *testing.T) {
	h, addr := proxySite(t, []string{"127.0.0.1/32"})
	c, err := net.Dial("tcp", addr)
	must(t, err)
	defer c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for len(h.srv.proxy.pending) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	began := time.Now()
	h.srv.Shutdown(ctx)
	if d := time.Since(began); d > time.Second {
		t.Errorf("Shutdown took %v with a silent connection", d)
	}
	expectClosed(t, c, 2*time.Second)
}

func TestReloadDropsHeadersPendingOnAReplacedListener(t *testing.T) {
	for _, newPort := range []bool{false, true} {
		t.Run(fmt.Sprintf("new port %v", newPort), func(t *testing.T) {
			root := docroot(t, "x")
			addr := freeAddr(t)
			cfg := listenersConfig(root, "http")
			cfg.Listeners[0].Address = addr
			cfg.Listeners[0].ProxyProtocol = true
			cfg.Listeners[0].ProxyFrom = []netip.Prefix{mustPrefix("127.0.0.1/32")}
			h := start(t, cfg)
			c, err := net.Dial("tcp", addr)
			must(t, err)
			defer c.Close()
			c.Write([]byte("PROXY TCP4 203.0.113.70 10.0.0.1 7 80"))
			deadline := time.Now().Add(2 * time.Second)
			for len(h.srv.proxy.pending) == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			// The balancer at 127.0.0.1 is taken off the list (and, in one case, the listener moves to another port).
			next := listenersConfig(root, "http")
			next.Listeners[0] = cfg.Listeners[0]
			next.Listeners[0].ProxyFrom = []netip.Prefix{mustPrefix("192.0.2.1/32")}
			if newPort {
				next.Listeners[0].Address = freeAddr(t)
			}
			must(t, h.srv.Reload(next))
			expectClosed(t, c, time.Second) // at once, not at the header deadline
			c.Write([]byte("\r\nGET / HTTP/1.1\r\nHost: a.test\r\n\r\n"))
			if log := h.stdout.String(); strings.Contains(log, "203.0.113.70") {
				t.Errorf("the pending connection was served after its balancer was removed:\n%s", log)
			}
		})
	}
}

// A binary upgrade finishes the headers the old process is reading, and serves them.
func TestHandoverServesHeadersPendingAtTheSwitch(t *testing.T) {
	h, addr := proxySite(t, []string{"127.0.0.1/32"})
	c, err := net.Dial("tcp", addr)
	must(t, err)
	defer c.Close()
	c.Write([]byte("PROXY TCP4 203.0.113.80 10.0.0.1 7 80"))
	deadline := time.Now().Add(2 * time.Second)
	for len(h.srv.proxy.pending) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done <- h.srv.ShutdownAfterHandover(ctx)
	}()
	time.Sleep(100 * time.Millisecond)
	if reachable(addr) {
		t.Error("the old process still accepts")
	}
	c.Write([]byte("\r\nGET / HTTP/1.1\r\nHost: a.test\r\n\r\n"))
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("the pending connection got no answer: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.TrimSpace(string(b)) != "ip=203.0.113.80" {
		t.Errorf("%d %q", resp.StatusCode, b)
	}
	if err := <-done; err != nil {
		t.Errorf("ShutdownAfterHandover: %v", err)
	}
}

// serveOn runs one request through a handler of the listener named "http" as it was configured by conf (the handler
// of a connection accepted before a reload), as if the connection came from balancer (none: a direct connection).
// It reports whether the request was aborted.
func serveOn(t *testing.T, srv *Server, conf model.Listener, balancer string) (aborted bool, code int) {
	t.Helper()
	lh := &listenerHandler{srv: srv, listener: conf.Name, bl: &boundListener{conf: conf}}
	r := httptest.NewRequest("GET", "http://a.test/", nil)
	if balancer != "" {
		r = r.WithContext(context.WithValue(r.Context(), proxyPeerKey{}, netip.MustParseAddrPort(balancer)))
	}
	w := httptest.NewRecorder()
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				panic(v)
			}
			aborted = true
		}
	}()
	lh.ServeHTTP(w, r)
	return false, w.Code
}

// A request that starts after a reload uses the new configuration, so it is checked against that configuration's
// listener: whatever reloads came in between, and whether the listener was replaced or not.
func TestReloadedListenerPolicyAppliesToOldConnections(t *testing.T) {
	root := docroot(t, "x")
	proxied := func(from ...string) *model.Config {
		c := listenersConfig(root, "http")
		c.Listeners[0].Address = freeAddr(t)
		c.Listeners[0].ProxyProtocol = true
		for _, f := range from {
			c.Listeners[0].ProxyFrom = append(c.Listeners[0].ProxyFrom, mustPrefix(f))
		}
		return c
	}
	direct := func() *model.Config {
		c := listenersConfig(root, "http")
		c.Listeners[0].Address = freeAddr(t)
		return c
	}

	t.Run("balancer kept", func(t *testing.T) {
		first := proxied("127.0.0.1/32")
		h := start(t, first)
		must(t, h.srv.Reload(proxied("127.0.0.1/32", "192.0.2.1/32")))
		if aborted, code := serveOn(t, h.srv, first.Listeners[0], "127.0.0.1:4000"); aborted || code != 200 {
			t.Errorf("a balancer the new configuration keeps: aborted %v, status %d", aborted, code)
		}
	})
	t.Run("balancer removed", func(t *testing.T) {
		first := proxied("127.0.0.1/32")
		h := start(t, first)
		must(t, h.srv.Reload(proxied("192.0.2.1/32")))
		if aborted, _ := serveOn(t, h.srv, first.Listeners[0], "127.0.0.1:4000"); !aborted {
			t.Error("a removed balancer's connection was served")
		}
	})
	t.Run("balancer removed by a second reload", func(t *testing.T) {
		first := proxied("127.0.0.1/32")
		h := start(t, first)
		must(t, h.srv.Reload(proxied("127.0.0.1/32"))) // replaced (new port), the balancer kept
		must(t, h.srv.Reload(proxied("192.0.2.1/32")))
		if aborted, _ := serveOn(t, h.srv, first.Listeners[0], "127.0.0.1:4000"); !aborted {
			t.Error("a balancer removed by a later reload kept its trust")
		}
	})
	t.Run("PROXY protocol turned on", func(t *testing.T) {
		first := direct()
		h := start(t, first)
		must(t, h.srv.Reload(proxied("127.0.0.1/32")))
		if aborted, _ := serveOn(t, h.srv, first.Listeners[0], ""); !aborted {
			t.Error("a direct connection reached a listener that now reads PROXY headers")
		}
	})
	t.Run("PROXY protocol turned off", func(t *testing.T) {
		first := proxied("127.0.0.1/32")
		h := start(t, first)
		must(t, h.srv.Reload(direct()))
		if aborted, _ := serveOn(t, h.srv, first.Listeners[0], "127.0.0.1:4000"); !aborted {
			t.Error("a PROXY header's address was kept after PROXY protocol was turned off")
		}
	})
	t.Run("nothing changed", func(t *testing.T) {
		first := direct()
		h := start(t, first)
		if aborted, code := serveOn(t, h.srv, first.Listeners[0], ""); aborted || code != 200 {
			t.Errorf("a direct connection: aborted %v, status %d", aborted, code)
		}
	})
}

func TestGenerationAdmits(t *testing.T) {
	g := &generation{cfg: &model.Config{Listeners: []model.Listener{
		{Name: "lb", ProxyProtocol: true, ProxyFrom: []netip.Prefix{mustPrefix("10.0.0.0/24")}},
		{Name: "web"},
	}}}
	direct := context.Background()
	from := func(s string) context.Context {
		return context.WithValue(direct, proxyPeerKey{}, netip.MustParseAddrPort(s))
	}
	for _, c := range []struct {
		listener string
		ctx      context.Context
		want     bool
	}{
		{"lb", from("10.0.0.5:4000"), true},
		{"lb", from("[::ffff:10.0.0.5]:4000"), true},
		{"lb", from("10.0.1.5:4000"), false},
		{"lb", direct, false},
		{"web", direct, true},
		{"web", from("10.0.0.5:4000"), false},
		{"gone", direct, true},
		{"gone", from("10.0.0.5:4000"), false},
	} {
		if got := g.admits(c.ctx, c.listener); got != c.want {
			t.Errorf("%s, peer %v: admits = %v, want %v", c.listener, c.ctx.Value(proxyPeerKey{}), got, c.want)
		}
	}
}

// A blocked log output must not hold the accept loop: refused connections keep being counted and closed.
func TestSecurityProxyProtocolBlockedLogDoesNotStopAccept(t *testing.T) {
	pr, pw := io.Pipe() // nobody reads: every write blocks
	defer pr.Close()
	defer pw.Close()
	stats := newProxyStats()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	l := newProxyListener(raw, []netip.Prefix{mustPrefix("192.0.2.1/32")}, newConnLimiter(0, 0), stats,
		slog.New(slog.NewTextHandler(pw, nil)), "http")
	defer l.Close()
	go l.Accept()
	const n = 100 // more than the log queue and the rate limiter's burst
	for i := 0; i < n; i++ {
		c, err := net.Dial("tcp", raw.Addr().String())
		must(t, err)
		c.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for stats.untrusted.Load() < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := stats.untrusted.Load(); got != n {
		t.Fatalf("%d of %d refused connections were handled while the log was blocked", got, n)
	}
}

// eventually reports whether cond became true within 2 seconds.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// The goroutine that writes the warnings ends once they are written.
func TestProxyWarningWriterEnds(t *testing.T) {
	stats := newProxyStats()
	l := &proxyListener{stats: stats, log: discardLogger(), name: "http"}
	for i := 0; i < 5; i++ {
		l.warn("refused", netip.MustParseAddr("192.0.2.1"))
	}
	if !eventually(func() bool { return !stats.logging.Load() && len(stats.logq) == 0 }) {
		t.Fatalf("writer still running (%d queued)", len(stats.logq))
	}
	l.warn("refused", netip.MustParseAddr("192.0.2.1")) // a later warning starts it again
	if !eventually(func() bool { return !stats.logging.Load() && len(stats.logq) == 0 }) {
		t.Fatalf("a later warning was not written (%d queued)", len(stats.logq))
	}
}
