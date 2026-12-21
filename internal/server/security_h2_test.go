package server

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/laikait/lotus/internal/config/model"
)

// HTTP/2 flood tests (docs/security-tests.md). The server uses net/http's own HTTP/2, so what is tested is what a
// client on the network can observe: the connection is closed or the abuse is refused, an honest client on another
// connection is still served, nothing stays behind (goroutines, heap) once the attacker is gone, and none of it takes
// unbounded time. A test that only saw its own client time out would prove nothing, so every test also checks that
// the server answered the control request and that HTTP/2 really was negotiated.

// h2Target is a server with one HTTPS site: "/" serves a small page, /big.bin is 8 MiB, /up/ is proxied to a backend
// that reads the whole request body before it answers.
type h2Target struct {
	srv    *Server
	addr   string
	client func() *http.Client
}

func newH2Target(t *testing.T, tweak ...func(*model.Config)) *h2Target {
	t.Helper()
	cert := validCert(t, "h2.test")
	site := manualSite(t, "h2.test", "hello", cert)
	must(t, os.WriteFile(filepath.Join(site.Root, "big.bin"), bytes.Repeat([]byte("0123456789abcdef"), 512<<10), 0o644))
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "read")
	}))
	t.Cleanup(be.Close)
	site.Routes = []model.Route{proxyRoute("/up/", model.Actions{Proxy: "app"})}
	cfg := tlsConfig(t, "1.2", site)
	cfg.Upstreams = []model.Upstream{upstreamOf("app", be.URL)}
	for _, f := range tweak {
		f(cfg)
	}
	h := start(t, cfg)
	return &h2Target{srv: h.srv, addr: h.addr("https"), client: func() *http.Client { return httpsClient(t, "h2.test", cert) }}
}

// requests is how many requests the site has answered so far, by the server's own counters.
func (g *h2Target) requests() uint64 {
	for _, s := range g.srv.Traffic().Sites {
		if s.Name == "h2.test" {
			return s.Requests
		}
	}
	return 0
}

// probe is the honest client: a new connection, one request, HTTP/2, a 200 with the page.
func (g *h2Target) probe(t *testing.T) {
	t.Helper()
	c := g.client()
	defer c.CloseIdleConnections()
	resp, err := c.Get("https://" + g.addr + "/")
	if err != nil {
		t.Fatalf("an honest client cannot be served: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "hello" || resp.ProtoMajor != 2 {
		t.Fatalf("honest client got %s %d %q", resp.Proto, resp.StatusCode, body)
	}
}

// ---- resources ----

type resources struct {
	goroutines int
	heap       uint64
}

func snapshot() resources {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return resources{runtime.NumGoroutine(), m.HeapInuse}
}

// heapPeak samples the heap while an attack runs.
type heapPeak struct {
	stop chan struct{}
	done chan struct{}
	once sync.Once
	peak atomic.Uint64
}

func heapInUse() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

// watchHeap starts sampling; the watcher is stopped when the test ends even if the test fails before finish.
func watchHeap(t *testing.T) *heapPeak {
	p := &heapPeak{stop: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { p.finish() })
	go func() {
		defer close(p.done)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-tick.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapInuse > p.peak.Load() {
					p.peak.Store(m.HeapInuse)
				}
			}
		}
	}()
	return p
}

// finish stops the sampling and returns the highest heap seen, counting one last look.
func (p *heapPeak) finish() uint64 {
	p.once.Do(func() { close(p.stop); <-p.done })
	if h := heapInUse(); h > p.peak.Load() {
		p.peak.Store(h)
	}
	return p.peak.Load()
}

const (
	maxHeapGrowth     = 192 << 20 // peak above the start, during an attack
	maxHeapLeftBehind = 48 << 20  // still in use after the attacker has gone
	goroutineSlack    = 40
)

// recovered waits until the goroutines and the heap are back near where they were. The attacker's connections must
// already be closed.
func recovered(t *testing.T, base resources) { t.Helper(); recoveredWithin(t, base, goroutineSlack) }

// recoveredWithin is recovered with its own tolerance for goroutines, for a test that makes few of them.
func recoveredWithin(t *testing.T, base resources, slack int) {
	t.Helper()
	var now resources
	for deadline := time.Now().Add(20 * time.Second); ; {
		now = snapshot()
		if now.goroutines <= base.goroutines+slack && now.heap <= base.heap+maxHeapLeftBehind {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not recover: goroutines %d (was %d), heap %d MiB (was %d MiB)",
				now.goroutines, base.goroutines, now.heap>>20, base.heap>>20)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ---- a raw HTTP/2 client ----

type h2Raw struct {
	t    *testing.T
	conn *tls.Conn
	mu   sync.Mutex // the writes
	bw   *bufio.Writer
	fr   *http2.Framer

	hpackDec *hpack.Decoder
	events   chan struct{} // closed when the read side ends
	ended    atomic.Bool
	goaway   atomic.Uint32 // error code + 1 of the first GOAWAY, 0 = none
	maxConc  atomic.Uint32 // SETTINGS_MAX_CONCURRENT_STREAMS the server announced (0 = not announced)
	statuses sync.Map      // stream id -> status string
	resets   sync.Map      // stream id -> error code
	dataIn   atomic.Int64  // DATA bytes received
	ready    chan struct{}
}

// dialH2 connects, checks that HTTP/2 was negotiated, and reads and answers the server's settings. With read false
// the client stops reading after that: an attacker that never reads what it is sent.
func dialH2(t *testing.T, addr string, read bool, settings ...http2.Setting) *h2Raw {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", addr, &tls.Config{InsecureSkipVerify: true, ServerName: "h2.test", NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second)) // the first writes; attacks set their own
	if conn.ConnectionState().NegotiatedProtocol != "h2" {
		conn.Close()
		t.Fatalf("HTTP/2 was not negotiated (%q): the test would attack nothing", conn.ConnectionState().NegotiatedProtocol)
	}
	c := &h2Raw{t: t, conn: conn, events: make(chan struct{}), ready: make(chan struct{}), hpackDec: hpack.NewDecoder(4096, nil)}
	c.bw = bufio.NewWriterSize(conn, 64<<10)
	c.fr = http2.NewFramer(c.bw, conn)
	c.fr.AllowIllegalWrites = true
	c.fr.SetMaxReadFrameSize(1 << 20)
	t.Cleanup(func() {
		conn.Close()
		if read { // the reader may still report a parse error: wait for it, so it never calls t after the test
			select {
			case <-c.events:
			case <-time.After(5 * time.Second):
			}
		}
	})
	if _, err := io.WriteString(c.bw, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	must(t, c.fr.WriteSettings(settings...))
	must(t, c.bw.Flush())
	_ = conn.SetWriteDeadline(time.Time{})
	if read {
		go c.readLoop()
		select {
		case <-c.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("the server sent no SETTINGS")
		}
		return c
	}
	// Read only until the server's SETTINGS, answer them, and never read again.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		f, err := c.fr.ReadFrame()
		if err != nil {
			t.Fatalf("no SETTINGS from the server: %v", err)
		}
		if sf, ok := f.(*http2.SettingsFrame); ok && !sf.IsAck() {
			c.noteSettings(sf)
			must(t, c.fr.WriteSettingsAck())
			must(t, c.bw.Flush())
			break
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	return c
}

func (c *h2Raw) noteSettings(sf *http2.SettingsFrame) {
	if v, ok := sf.Value(http2.SettingMaxConcurrentStreams); ok {
		c.maxConc.Store(v)
	}
}

func (c *h2Raw) readLoop() {
	defer close(c.events)
	defer c.ended.Store(true)
	first := true
	for {
		f, err := c.fr.ReadFrame()
		if err != nil {
			// The server closing the connection is what the tests look for; a frame that this client cannot
			// parse is a fault of the test (or of a server that sends garbage) and must not pass as a close.
			var ce http2.ConnectionError
			if errors.As(err, &ce) || errors.Is(err, http2.ErrFrameTooLarge) {
				c.t.Errorf("the client could not parse a frame from the server: %v", err)
			}
			return
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				c.noteSettings(f)
				c.mu.Lock()
				_ = c.fr.WriteSettingsAck()
				_ = c.bw.Flush()
				c.mu.Unlock()
				if first {
					first = false
					close(c.ready)
				}
			}
		case *http2.PingFrame:
			if !f.IsAck() {
				c.mu.Lock()
				_ = c.fr.WritePing(true, f.Data)
				_ = c.bw.Flush()
				c.mu.Unlock()
			}
		case *http2.GoAwayFrame:
			c.goaway.CompareAndSwap(0, uint32(f.ErrCode)+1)
		case *http2.RSTStreamFrame:
			c.resets.Store(f.StreamID, uint32(f.ErrCode))
		case *http2.DataFrame:
			c.dataIn.Add(int64(len(f.Data())))
		case *http2.HeadersFrame:
			if fields, err := c.hpackDec.DecodeFull(f.HeaderBlockFragment()); err == nil {
				for _, hf := range fields {
					if hf.Name == ":status" {
						c.statuses.Store(f.StreamID, hf.Value)
					}
				}
			}
		}
	}
}

// do runs writes under the lock. They are buffered; flush sends them.
func (c *h2Raw) do(f func(fr *http2.Framer) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return f(c.fr)
}

func (c *h2Raw) flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bw.Flush()
}

// waitEnded waits until the server has closed the connection (or the attacker's reads fail for any reason).
func (c *h2Raw) waitEnded(d time.Duration) bool {
	select {
	case <-c.events:
		return true
	case <-time.After(d):
		return false
	}
}

func (c *h2Raw) status(id uint32) string {
	v, _ := c.statuses.Load(id)
	s, _ := v.(string)
	return s
}

// requestBlock is the header block of GET (or POST) / on "h2.test" without any indexing: the same bytes can be sent
// over and over on one connection.
func requestBlock(method, path string, extra ...hpack.HeaderField) []byte {
	var b bytes.Buffer
	enc := hpack.NewEncoder(&b)
	enc.SetMaxDynamicTableSize(0)
	for _, f := range append([]hpack.HeaderField{
		{Name: ":method", Value: method}, {Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "h2.test"}, {Name: ":path", Value: path},
	}, extra...) {
		_ = enc.WriteField(f)
	}
	return b.Bytes()
}

func (c *h2Raw) headers(id uint32, block []byte, endStream, endHeaders bool) error {
	return c.do(func(fr *http2.Framer) error {
		return fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block, EndStream: endStream, EndHeaders: endHeaders})
	})
}

// A write that fails, or a connection the server closed, ends an attack loop.
func (c *h2Raw) alive() bool { return !c.ended.Load() }

// bounded runs the attack and fails the test if it does not end within d: an attack that the server absorbs for
// ever is a finding too.
// On a timeout the connection is closed, which ends the attack's writes, and the worker is waited for.
func bounded(t *testing.T, d time.Duration, what string, closeConn func() error, attack func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); attack() }()
	select {
	case <-done:
	case <-time.After(d):
		_ = closeConn()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

// ---- the tests ----

// Rapid Reset (CVE-2023-44487): a stream is opened and cancelled at once, over and over, so that the server pays for
// the request and the client never holds a stream open.
func TestSecurityHTTP2RapidReset(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()
	peak := watchHeap(t)

	c := dialH2(t, g.addr, true)
	block := requestBlock("GET", "/big.bin")
	sent := 0
	bounded(t, 60*time.Second, "the reset flood", c.conn.Close, func() {
		start := time.Now()
		for id := uint32(1); sent < 40000 && c.alive() && time.Since(start) < 15*time.Second; id += 2 {
			if c.headers(id, block, true, true) != nil || c.do(func(fr *http2.Framer) error { return fr.WriteRSTStream(id, http2.ErrCodeCancel) }) != nil {
				break
			}
			sent++
			if sent%500 == 0 && c.flush() != nil {
				break
			}
		}
		_ = c.flush()
	})
	time.Sleep(500 * time.Millisecond)
	t.Logf("%d streams opened and reset; the server answered %d requests; connection ended by the server: %v (GOAWAY code %d)", sent, g.requests(), c.ended.Load(), int(c.goaway.Load())-1)
	if sent < 100 {
		t.Fatalf("only %d streams could be sent: the test did not attack", sent)
	}
	g.probe(t) // while the attacker is still connected
	c.conn.Close()
	if got := peak.finish(); got > base.heap+maxHeapGrowth {
		t.Errorf("the heap reached %d MiB (%d MiB before)", got>>20, base.heap>>20)
	}
	recovered(t, base)
	g.probe(t)
}

// CONTINUATION flood (CVE-2024-27316 and relatives): a header block that never ends, in frames that are each valid.
// The server must stop reading it at its header limit instead of collecting it until memory is gone.
func TestSecurityHTTP2ContinuationFlood(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()
	peak := watchHeap(t)

	c := dialH2(t, g.addr, true)
	must(t, c.headers(1, requestBlock("GET", "/"), true, false)) // no END_HEADERS
	fill := bytes.Repeat([]byte{0x90}, 16384)                    // "accept-encoding: gzip, deflate" again and again: valid HPACK, nothing malformed that would end it early
	var sentBytes int
	const cap = 32 << 20
	bounded(t, 60*time.Second, "the CONTINUATION flood", c.conn.Close, func() {
		for sentBytes < cap && c.alive() {
			if c.do(func(fr *http2.Framer) error { return fr.WriteContinuation(1, false, fill) }) != nil {
				break
			}
			sentBytes += len(fill)
			if sentBytes%(1<<20) == 0 && c.flush() != nil {
				break
			}
		}
		_ = c.flush()
	})
	t.Logf("sent %d KiB of CONTINUATION; GOAWAY code %d", sentBytes>>10, int(c.goaway.Load())-1)
	if !c.waitEnded(10 * time.Second) {
		t.Fatalf("the server still reads a header block of %d MiB", sentBytes>>20)
	}
	// It may take the bytes already in flight, but not a block many times its limit (64 KiB of headers). Go stops it by its own limit (a protocol-error GOAWAY after a few MiB), whatever the LOTUS header limit is.
	if limit := 8 << 20; sentBytes > limit {
		t.Errorf("the server took %d MiB of one header block before it stopped (limit expected near %d KiB)", sentBytes>>20, model.DefaultMaxHeaderBytes>>10)
	}
	g.probe(t)
	c.conn.Close()
	if got := peak.finish(); got > base.heap+maxHeapGrowth {
		t.Errorf("the heap reached %d MiB (%d MiB before)", got>>20, base.heap>>20)
	}
	recovered(t, base)
}

// An HPACK bomb: a 4 KiB table entry referenced thousands of times, so that a few KiB on the wire expand to many MiB
// of header fields. And the plain version: one header bigger than the limit.
func TestSecurityHTTP2HeaderBombs(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()

	// literal with incremental indexing: new name "x-bomb", a value of 4000 bytes
	bomb := requestBlock("GET", "/")
	entry := []byte{0x40, 6}
	entry = append(entry, "x-bomb"...)
	entry = append(entry, hpackInt(7, 4000)...)
	entry = append(entry, bytes.Repeat([]byte("a"), 4000)...)
	bomb = append(bomb, entry...)
	bomb = append(bomb, bytes.Repeat([]byte{0x80 | 62}, 3000)...) // index 62 = the entry just added: 12 MB of fields

	huge := requestBlock("GET", "/", hpack.HeaderField{Name: "x-big", Value: string(bytes.Repeat([]byte("b"), 3*model.DefaultMaxHeaderBytes))})

	for name, block := range map[string][]byte{"expanding references": bomb, "one header over the limit": huge} {
		c := dialH2(t, g.addr, true)
		peak := watchHeap(t)
		// The block is cut in frames of at most 16 KiB.
		const frame = 16384
		first, rest := block, []byte(nil)
		if len(block) > frame {
			first, rest = block[:frame], block[frame:]
		}
		must(t, c.headers(1, first, true, len(rest) == 0))
		for len(rest) > 0 {
			n := min(len(rest), frame)
			chunk := rest[:n]
			rest = rest[n:]
			must(t, c.do(func(fr *http2.Framer) error { return fr.WriteContinuation(1, len(rest) == 0, chunk) }))
		}
		must(t, c.flush())
		deadline := time.Now().Add(10 * time.Second)
		for c.status(1) == "" && !c.ended.Load() && time.Now().Before(deadline) {
			if _, ok := c.resets.Load(uint32(1)); ok {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if st := c.status(1); st == "200" {
			t.Errorf("%s: the request was served (200)", name)
		} else if _, reset := c.resets.Load(uint32(1)); st == "" && !reset && !c.ended.Load() {
			t.Errorf("%s: no refusal within 10 s", name)
		}
		c.conn.Close()
		if got := peak.finish(); got > base.heap+maxHeapGrowth {
			t.Errorf("%s: the heap reached %d MiB (%d MiB before)", name, got>>20, base.heap>>20)
		}
	}
	g.probe(t)
	recovered(t, base)
}

// hpackInt encodes an integer with an n-bit prefix (RFC 7541, 5.1) for a string length without Huffman coding.
func hpackInt(prefixBits uint, v int) []byte {
	max := 1<<prefixBits - 1
	if v < max {
		return []byte{byte(v)}
	}
	out := []byte{byte(max)}
	v -= max
	for v >= 128 {
		out = append(out, byte(v%128)|0x80)
		v /= 128
	}
	return append(out, byte(v))
}

// PING and SETTINGS floods whose answers the attacker never reads: the server must not queue the answers without
// bound.
func TestSecurityHTTP2ControlFrameFloodsWithoutReading(t *testing.T) {
	for _, kind := range []string{"ping", "settings"} {
		t.Run(kind, func(t *testing.T) {
			g := newH2Target(t)
			g.probe(t)
			base := snapshot()
			peak := watchHeap(t)
			c := dialH2(t, g.addr, false)
			sent := 0
			bounded(t, 90*time.Second, "the "+kind+" flood", c.conn.Close, func() {
				start := time.Now()
				for sent < 400000 && time.Since(start) < 20*time.Second {
					_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
					var err error
					if kind == "ping" {
						err = c.do(func(fr *http2.Framer) error { return fr.WritePing(false, [8]byte{1, 2, 3, 4, 5, 6, 7, 8}) })
					} else {
						err = c.do(func(fr *http2.Framer) error { return fr.WriteSettings() })
					}
					if err != nil {
						break
					}
					sent++
					if sent%200 == 0 && c.flush() != nil {
						break
					}
				}
				_ = c.flush()
			})
			t.Logf("%d frames sent", sent)
			if sent < 1000 {
				t.Fatalf("only %d frames could be sent: the test did not attack", sent)
			}
			g.probe(t)
			c.conn.Close()
			if got := peak.finish(); got > base.heap+maxHeapGrowth {
				t.Errorf("the heap reached %d MiB (%d MiB before)", got>>20, base.heap>>20)
			}
			recovered(t, base)
		})
	}
}

// Empty DATA frames: a request body that arrives as endless frames of nothing, while the handler waits for it.
func TestSecurityHTTP2EmptyDataFlood(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()
	peak := watchHeap(t)

	c := dialH2(t, g.addr, true)
	must(t, c.headers(1, requestBlock("POST", "/up/x", hpack.HeaderField{Name: "content-length", Value: "10"}), false, true))
	sent := 0
	bounded(t, 90*time.Second, "the empty DATA flood", c.conn.Close, func() {
		start := time.Now()
		for sent < 300000 && c.alive() && time.Since(start) < 20*time.Second {
			if c.do(func(fr *http2.Framer) error { return fr.WriteData(1, false, nil) }) != nil {
				break
			}
			sent++
			if sent%500 == 0 && c.flush() != nil {
				break
			}
		}
		_ = c.flush()
	})
	t.Logf("%d empty DATA frames; connection ended by the server: %v", sent, c.ended.Load())
	if sent < 1000 {
		t.Fatalf("only %d frames could be sent: the test did not attack", sent)
	}
	g.probe(t)
	c.conn.Close()
	if got := peak.finish(); got > base.heap+maxHeapGrowth {
		t.Errorf("the heap reached %d MiB (%d MiB before)", got>>20, base.heap>>20)
	}
	recovered(t, base) // the handler waiting for the body must be gone with the connection
}

// More streams than the server allows at once: the excess must be refused, and what the server announced must be a
// sane number.
func TestSecurityHTTP2StreamLimit(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()

	c := dialH2(t, g.addr, true)
	limit := c.maxConc.Load()
	if limit != h2MaxConcurrentStreams {
		t.Fatalf("the server announced SETTINGS_MAX_CONCURRENT_STREAMS %d, want LOTUS's limit of %d", limit, h2MaxConcurrentStreams)
	}
	// Streams that stay open: a POST whose body never ends, to the proxied route.
	post := requestBlock("POST", "/up/x", hpack.HeaderField{Name: "content-length", Value: "10"})
	total := int(limit) + 100
	for i := 0; i < total; i++ {
		must(t, c.headers(uint32(2*i+1), post, false, true))
	}
	must(t, c.flush())

	// The streams above the limit are refused (RST_STREAM), or the whole connection is closed.
	deadline := time.Now().Add(10 * time.Second)
	refused := 0
	for time.Now().Before(deadline) {
		refused = 0
		for i := int(limit); i < total; i++ {
			if _, ok := c.resets.Load(uint32(2*i + 1)); ok {
				refused++
			}
		}
		if refused > 0 || c.ended.Load() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if refused == 0 && !c.ended.Load() {
		t.Fatalf("%d streams were opened with a limit of %d and none was refused", total, limit)
	}
	t.Logf("limit %d, %d streams opened, %d refused", limit, total, refused)
	c.conn.Close()
	recovered(t, base)
	g.probe(t)
}

// Illegal flow-control frames: a window that is not increased, one that overflows, and a flood of tiny increases.
func TestSecurityHTTP2WindowUpdateAbuse(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()

	cases := map[string]func(c *h2Raw){
		"zero increment on the connection": func(c *h2Raw) {
			must(t, c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(0, 0) }))
		},
		"overflow of the connection window": func(c *h2Raw) {
			must(t, c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(0, 1<<31-1) }))
			must(t, c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(0, 1<<31-1) }))
		},
		"window update on a stream that was never opened": func(c *h2Raw) {
			must(t, c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(99, 1) }))
		},
	}
	for name, attack := range cases {
		c := dialH2(t, g.addr, true)
		attack(c)
		must(t, c.flush())
		if !c.waitEnded(10 * time.Second) {
			t.Errorf("%s: the connection was not closed", name)
		}
		c.conn.Close()
	}

	// Thousands of one-byte increases for a stream that is being served: legal, and must stay cheap.
	c := dialH2(t, g.addr, true, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1})
	peak := watchHeap(t)
	must(t, c.headers(1, requestBlock("GET", "/big.bin"), true, true))
	sent := 0
	bounded(t, 60*time.Second, "the window update flood", c.conn.Close, func() {
		start := time.Now()
		for sent < 100000 && c.alive() && time.Since(start) < 10*time.Second {
			if c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(1, 1) }) != nil {
				break
			}
			sent++
			if sent%500 == 0 && c.flush() != nil {
				break
			}
		}
		_ = c.flush()
	})
	g.probe(t)
	c.conn.Close()
	if got := peak.finish(); got > base.heap+maxHeapGrowth {
		t.Errorf("the heap reached %d MiB (%d MiB before)", got>>20, base.heap>>20)
	}
	recovered(t, base)
}

// Slow readers: many downloads of a big file whose window the client never opens. The server must give up on them
// (the write timeout) instead of keeping a goroutine and the open file for each of them for ever.
func TestSecuritySlowHTTP2ReadersAreCutOff(t *testing.T) {
	g := newH2Target(t, func(cfg *model.Config) {
		withLimits(cfg, func(l *model.Limits) { l.WriteTimeout = model.Duration(2 * time.Second) })
	})
	g.probe(t)
	base := snapshot()

	const streams = 20
	c := dialH2(t, g.addr, true, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0})
	for i := 0; i < streams; i++ {
		must(t, c.headers(uint32(2*i+1), requestBlock("GET", "/big.bin"), true, true))
	}
	must(t, c.flush())
	g.probe(t) // served while the slow readers hold their streams

	// Within a few write timeouts every stream is over: reset, or the connection closed.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && !c.ended.Load() {
		n := 0
		for i := 0; i < streams; i++ {
			if _, ok := c.resets.Load(uint32(2*i + 1)); ok {
				n++
			}
		}
		if n == streams {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !c.ended.Load() {
		for i := 0; i < streams; i++ {
			if _, ok := c.resets.Load(uint32(2*i + 1)); !ok {
				t.Errorf("stream %d of a client that never reads is still open after 20 s (write timeout 2 s)", 2*i+1)
				break
			}
		}
	}
	if got := c.dataIn.Load(); got > streams*(1<<20) {
		t.Errorf("%d bytes arrived although the client's window was 0", got)
	}
	c.conn.Close()
	recoveredWithin(t, base, 8) // 20 streams: one handler left behind for each would show
}

// The write-progress limit: with a write timeout of ten minutes, a client that opens its HTTP/2 windows wide but
// never reads from the socket is still cut off, because a write of the response is stuck for longer than
// h2WriteByteTimeout. (A client that keeps its window at zero writes nothing, so this limit is not what ends
// that one; the write timeout does, see TestSecuritySlowHTTP2ReadersAreCutOff.)
func TestSecurityHTTP2StalledWriteIsCutOff(t *testing.T) {
	old := h2WriteByteTimeout
	h2WriteByteTimeout = time.Second
	t.Cleanup(func() { h2WriteByteTimeout = old })
	g := newH2Target(t, func(cfg *model.Config) {
		withLimits(cfg, func(l *model.Limits) { l.WriteTimeout = model.Duration(10 * time.Minute) })
	})
	g.probe(t)

	const streams, size = 6, 8 << 20 // 48 MiB: more than the socket buffers on both sides can hold
	c := dialH2(t, g.addr, false, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1 << 30})
	must(t, c.do(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(0, 1<<30) }))
	for i := 0; i < streams; i++ {
		must(t, c.headers(uint32(2*i+1), requestBlock("GET", "/big.bin"), true, true))
	}
	must(t, c.flush())

	// Do not read for a while: the server's writes block, and after the limit it closes the connection.
	time.Sleep(4 * time.Second)
	_ = c.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	got, err := io.Copy(io.Discard, c.conn)
	c.conn.Close()
	if got >= int64(streams*size) {
		t.Errorf("all %d bytes arrived (%v): the connection of a client that did not read for 4 s was not cut off", got, err)
	}
	g.probe(t)
}

// A client that connects and never speaks HTTP/2, or speaks nonsense, is dropped.
func TestSecurityHTTP2PrefaceAbuse(t *testing.T) {
	g := newH2Target(t)
	g.probe(t)
	base := snapshot()
	cases := map[string][]byte{
		"a wrong preface":          []byte("PRI * HTTP/2.0\r\n\r\nXX\r\n\r\n"),
		"an HTTP/1 request on h2":  []byte("GET / HTTP/1.1\r\nHost: h2.test\r\n\r\n"),
		"the preface and garbage":  append([]byte(http2.ClientPreface), bytes.Repeat([]byte{0xff}, 4096)...),
		"a frame bigger than 16 K": append([]byte(http2.ClientPreface), 0x7f, 0xff, 0xff, 0x00, 0x00, 0, 0, 0, 0), // a 8 MiB DATA frame header on stream 0
	}
	for name, raw := range cases {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", g.addr, &tls.Config{InsecureSkipVerify: true, ServerName: "h2.test", NextProtos: []string{"h2"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, _ = conn.Write(raw)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, err = io.Copy(io.Discard, conn)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("%s: the connection was still open after 10 s", name)
		}
		conn.Close()
	}
	g.probe(t)
	recovered(t, base)
}
