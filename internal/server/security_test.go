package server

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// This file holds new tests of the named security suite (run it with `make security`: every test whose name starts
// with TestSecurity, in every package). Each one sends the attack through a real listener, with raw bytes where the
// Go client would tidy the request up.

// recordingBackend is a backend that keeps what it was sent: the path and the complete body of every request it
// read to the end, and, separately, how many body bytes every request that did NOT complete had delivered.
type recordingBackend struct {
	*httptest.Server
	mu       sync.Mutex
	paths    []string
	bodys    [][]byte
	partials []int                 // bytes of a body that was cut short (the read failed before the end)
	busy     map[net.Conn]struct{} // connections that are new or handling a request
}

// settle waits until no connection of the backend is new or handling a request (the handlers have read their bodies
// to the end or to the error), so a snapshot taken afterwards is final. A connection counts from the moment it is
// accepted, so a request that is still queued behind a handler is waited for as well.
func (b *recordingBackend) settle(t *testing.T) {
	t.Helper()
	time.Sleep(150 * time.Millisecond) // forwarded bytes that are still on their way
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		n := len(b.busy)
		b.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the backend still has %d busy connections", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newRecordingBackend(t *testing.T) *recordingBackend {
	t.Helper()
	b := &recordingBackend{busy: map[net.Conn]struct{}{}}
	b.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		b.mu.Lock()
		if err != nil {
			// A body that was cut short is not a delivery, but what arrived is kept, to check how much got through.
			b.partials = append(b.partials, len(body))
			b.mu.Unlock()
			return
		}
		b.paths = append(b.paths, r.URL.Path)
		b.bodys = append(b.bodys, body)
		b.mu.Unlock()
		_, _ = w.Write([]byte("backend ok"))
	}))
	b.Server.Config.ConnState = func(c net.Conn, st http.ConnState) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch st {
		case http.StateNew, http.StateActive:
			b.busy[c] = struct{}{}
		default: // idle, closed, hijacked
			delete(b.busy, c)
		}
	}
	b.Server.Start()
	t.Cleanup(func() {
		b.CloseClientConnections() // a handler blocked on an unfinished upload would keep Close waiting
		b.Close()
	})
	return b
}

// snapshot returns the requests seen so far, taken under the lock.
func (b *recordingBackend) snapshot() (paths []string, bodys [][]byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.paths...), append([][]byte(nil), b.bodys...)
}

// partialBytes returns the sizes of the bodies that were cut short.
func (b *recordingBackend) partialBytes() []int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int(nil), b.partials...)
}

// oneResponse parses raw as exactly one complete HTTP response and returns its status. A truncated response, a
// body that is shorter than it says, or anything after the response is an error. closed says whether the server
// closed the connection (a hang is not a response).
func oneResponse(raw string, closed bool) (int, error) {
	if !closed {
		return 0, fmt.Errorf("the connection did not close (a hang): %q", raw)
	}
	br := bufio.NewReader(strings.NewReader(raw))
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, fmt.Errorf("not a complete response: %v: %q", err, raw)
	}
	closeFramed := resp.ContentLength < 0 && len(resp.TransferEncoding) == 0
	// (ReadResponse removes the Connection header from the parsed headers, so the raw head is what says it.)
	head := raw
	if i := strings.Index(raw, "\r\n\r\n"); i >= 0 {
		head = raw[:i]
	}
	if closeFramed && !connectionHasClose(head) {
		return resp.StatusCode, fmt.Errorf("the response has no length and does not say Connection: close: %q", raw)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, fmt.Errorf("the body is cut short: %v: %q", err, raw)
	}
	if closeFramed && bytes.Contains(body, []byte("HTTP/1.")) {
		// A body that ends when the connection closes would swallow a second response, so look for one.
		return resp.StatusCode, fmt.Errorf("a second response follows the first: %q", raw)
	}
	resp.Body.Close()
	if _, err := br.ReadByte(); err != io.EOF {
		return resp.StatusCode, fmt.Errorf("more bytes follow the response: %q", raw)
	}
	return resp.StatusCode, nil
}

// rawBackend is a TCP server that does not parse HTTP: it keeps the exact bytes each connection delivered, so the
// framing LOTUS sends to a backend can be judged before any HTTP parser tidies it up. It answers every request
// once that request is complete (the head and, by Content-Length, the whole body) and then keeps reading, without
// closing, until the connection has been quiet for rawIdle or the peer closes it: whatever follows the first
// request on the connection is captured too.
type rawBackend struct {
	ln      net.Listener
	acc     sync.WaitGroup // the accept loop only (added once, before it starts)
	mu      sync.Mutex
	conn    [][]byte // the bytes received on each connection, in the order the connections finished
	live    map[net.Conn]struct{}
	running int       // capture goroutines that have not stored their result yet
	last    time.Time // the last accept or finished capture
}

const rawIdle = 500 * time.Millisecond

func newRawBackend(t *testing.T) *rawBackend {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	b := &rawBackend{ln: ln, live: map[net.Conn]struct{}{}, last: time.Now()}
	b.acc.Add(1)
	go func() {
		defer b.acc.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.live[c] = struct{}{}
			b.running++
			b.last = time.Now()
			b.mu.Unlock()
			go b.capture(c)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		b.acc.Wait() // no connection is accepted after this
		b.mu.Lock()
		for c := range b.live { // stop captures that are still waiting
			c.Close()
		}
		b.mu.Unlock()
		b.waitIdle(5*time.Second, 0)
	})
	return b
}

// waitIdle waits until no capture is running and nothing was accepted or finished for the quiet time, and says
// whether that happened before the deadline.
func (b *rawBackend) waitIdle(within, quiet time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		idle := b.running == 0 && time.Since(b.last) >= quiet
		b.mu.Unlock()
		if idle {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func (b *rawBackend) capture(c net.Conn) {
	var got bytes.Buffer
	buf := make([]byte, 4096)
	consumed := 0 // the bytes of requests that have been answered
	for {
		_ = c.SetReadDeadline(time.Now().Add(rawIdle))
		n, err := c.Read(buf)
		got.Write(buf[:n])
		// Answer every complete request, so a proxy that keeps this connection for the next request is served; all
		// bytes stay in got, also the ones that follow a request (a smuggled one would be answered as well).
		for {
			l := requestLen(got.Bytes()[consumed:])
			if l == 0 {
				break
			}
			consumed += l
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nbackend ok")
		}
		if err != nil {
			break
		}
	}
	c.Close()
	b.mu.Lock()
	delete(b.live, c)
	b.conn = append(b.conn, got.Bytes())
	b.running--
	b.last = time.Now()
	b.mu.Unlock()
}

// requestLen returns the length of the first whole request in raw (the head, and the whole body: by Content-Length,
// or up to the terminating chunk when it is chunked), or 0 when raw does not hold one yet.
func requestLen(raw []byte) int {
	end := bytes.Index(raw, []byte("\r\n\r\n"))
	if end < 0 {
		return 0
	}
	head := strings.ToLower(string(raw[:end]))
	start := end + 4
	body := raw[start:]
	if strings.Contains(head, "transfer-encoding:") && strings.Contains(head, "chunked") {
		if bytes.HasPrefix(body, []byte("0\r\n\r\n")) {
			return start + 5
		}
		if i := bytes.Index(body, []byte("\r\n0\r\n\r\n")); i >= 0 {
			return start + i + 7
		}
		return 0
	}
	want := 0
	if i := strings.Index(head, "content-length:"); i >= 0 {
		rest := strings.TrimSpace(head[i+len("content-length:"):])
		if j := strings.IndexAny(rest, "\r\n"); j >= 0 {
			rest = rest[:j]
		}
		n, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil || n < 0 {
			return 0 // not a length a request can be cut by: treated as incomplete (and checked as a head)
		}
		want = n
	}
	if want < 0 || len(body) < want {
		return 0
	}
	return start + want
}

// connectionHasClose reports whether a raw response head has a Connection header with "close" as one complete token
// ("Connection: keep-alive, close" counts, "Connection: closer" does not).
func connectionHasClose(head string) bool {
	for _, line := range strings.Split(strings.ToLower(head), "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || strings.TrimSpace(name) != "connection" {
			continue
		}
		for _, tok := range strings.Split(value, ",") {
			if strings.TrimSpace(tok) == "close" {
				return true
			}
		}
	}
	return false
}

// requestHeads returns the head of every request found in raw, one after the other (see requestLen). A request
// whose length cannot be read (an invalid Content-Length, a body that is not all there, chunk trailers) still gives
// its head, and the walk continues after that head, so a request hidden behind it is checked too; bytes with no
// blank line at all are returned as one last head.
func requestHeads(raw []byte) []string {
	var heads []string
	for len(raw) > 0 {
		l := requestLen(raw)
		end := bytes.Index(raw, []byte("\r\n\r\n"))
		switch {
		case l == 0 && end >= 0:
			l = end + 4 // unreadable length: step over the head only
		case l == 0:
			l = len(raw)
		}
		head := raw[:l]
		if end >= 0 {
			head = raw[:end]
		}
		heads = append(heads, string(head))
		raw = raw[l:]
	}
	return heads
}

// ambiguousFraming reports whether a forwarded request head could be read two ways: both Content-Length and
// Transfer-Encoding, or either of them twice.
func ambiguousFraming(head string) bool {
	cl, te := 0, 0
	for _, line := range strings.Split(strings.ToLower(head), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "content-length"):
			cl++
		case strings.HasPrefix(line, "transfer-encoding"):
			te++
			if _, v, ok := strings.Cut(line, ":"); !ok || strings.TrimSpace(v) != "chunked" {
				return true
			}
		}
	}
	return cl > 1 || te > 1 || (cl > 0 && te > 0)
}

func (b *rawBackend) addr() string { return b.ln.Addr().String() }

// received waits until every connection LOTUS opened has been read to its end (nothing accepted or finished for
// longer than rawIdle, nothing running), and returns what they delivered. It fails the test when that does not happen.
func (b *rawBackend) received(t *testing.T) [][]byte {
	t.Helper()
	if !b.waitIdle(10*time.Second, 2*rawIdle) {
		t.Fatal("the raw backend did not finish reading its connections")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([][]byte(nil), b.conn...)
}

// A request smuggling payload hides a second request behind the first. Whatever LOTUS does with the first (refuse
// it, or forward it), the hidden one must never reach the backend, not even as bytes: the backend here does not parse
// HTTP, so a framing LOTUS forwards that a backend could read as two requests would show. The server must also still
// serve a new, ordinary connection afterwards, and that request must reach the backend.
func TestSecurityRequestSmugglingNeverReachesTheProxyBackend(t *testing.T) {
	raw := newRawBackend(t)
	good := newRecordingBackend(t)
	rt := proxyRoute("/ok", model.Actions{Proxy: "good"})
	rtBad := proxyRoute("/", model.Actions{Proxy: "raw"})
	h, _ := proxyServer(t, []model.Upstream{upstreamOf("raw", "http://"+raw.addr()), upstreamOf("good", good.URL)},
		[]model.Route{rt, rtBad}, nil)
	addr := h.addr("http")

	// The harness check: an honest request reaches the raw backend, so "the hidden request never arrived" means
	// something.
	honest := "POST /honest HTTP/1.1\r\nHost: a.test\r\nContent-Length: 2\r\nConnection: close\r\n\r\nhi"
	got, closed := exchangeClosed(t, addr, honest, 3*time.Second)
	if st, err := oneResponse(got, closed); err != nil || st != 200 {
		t.Fatalf("an honest request through the raw backend: %d %v", st, err)
	}
	// A well-formed chunked request is the second control: it must arrive whole too, framing intact.
	honestChunked := "POST /chunked HTTP/1.1\r\nHost: a.test\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n2\r\nhi\r\n0\r\n\r\n"
	got, closed = exchangeClosed(t, addr, honestChunked, 3*time.Second)
	if st, err := oneResponse(got, closed); err != nil || st != 200 {
		t.Fatalf("an honest chunked request through the raw backend: %d %v", st, err)
	}
	// A proxy may keep one connection for both requests, so judge the bytes of all connections together.
	// Decode what arrived the way a backend would: both requests whole, each with the body "hi", the second chunked
	// (however the proxy split the chunks).
	seen := map[string]string{}
	for _, c := range raw.received(t) {
		br := bufio.NewReader(bytes.NewReader(c))
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				break
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("the raw backend received a broken body for %s: %v", req.URL.Path, err)
			}
			if req.URL.Path == "/chunked" && (len(req.TransferEncoding) != 1 || req.TransferEncoding[0] != "chunked") {
				t.Fatalf("the honest chunked request lost its framing: %v", req.TransferEncoding)
			}
			seen[req.URL.Path] = string(body)
		}
	}
	if seen["/honest"] != "hi" || seen["/chunked"] != "hi" {
		t.Fatalf("the raw backend did not receive both honest requests whole: %v", seen)
	}

	hidden := "GET /smuggled HTTP/1.1\r\nHost: a.test\r\nConnection: close\r\n\r\n"
	payloads := map[string]string{
		"CL.TE": "POST /first HTTP/1.1\r\nHost: a.test\r\nContent-Length: 6\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n" + hidden,
		"TE.CL": "POST /first HTTP/1.1\r\nHost: a.test\r\nTransfer-Encoding: chunked\r\nContent-Length: 4\r\n\r\n0\r\n\r\n" + hidden,
		"TE.TE (obfuscated)": "POST /first HTTP/1.1\r\nHost: a.test\r\nTransfer-Encoding: chunked\r\n" +
			"Transfer-Encoding: x\r\n\r\n0\r\n\r\n" + hidden,
		"TE with a tab": "POST /first HTTP/1.1\r\nHost: a.test\r\nTransfer-Encoding:\tchunked\r\nContent-Length: 4\r\n\r\n0\r\n\r\n" + hidden,
		// Bare LF in the request line and headers only: the chunk body is well formed, so a refusal can only
		// come from the framing of the head.
		"bare LF head": "POST /first HTTP/1.1\nHost: a.test\nContent-Length: 4\nTransfer-Encoding: chunked\n\n0\r\n\r\n" + hidden,
	}
	for name, payload := range payloads {
		got, closed := exchangeClosed(t, addr, payload, 3*time.Second)
		if !closed {
			t.Errorf("%s: the connection stayed open:\n%s", name, got)
		}
		if n := len(statuses(got)); n > 1 {
			t.Errorf("%s: %d responses on one smuggling connection:\n%s", name, n, got)
		}
	}
	for i, c := range raw.received(t) {
		if bytes.Contains(c, []byte("smuggled")) {
			t.Errorf("the backend received the hidden request (connection %d):\n%q", i, c)
		}
		// Whatever LOTUS forwarded of an attack must not be ambiguous: not both Content-Length and
		// Transfer-Encoding, and neither twice, so no backend can read it as two requests.
		for _, head := range requestHeads(c) {
			if ambiguousFraming(head) {
				t.Errorf("LOTUS forwarded a request with ambiguous framing (connection %d):\n%q", i, c)
			}
		}
	}
	// The server is still fine for the next client, and its request is delivered.
	resp, body := do(t, "GET", "http://"+addr+"/ok", nil, "")
	if resp.StatusCode != 200 || body != "backend ok" {
		t.Errorf("after the attacks an ordinary request got %d %q", resp.StatusCode, body)
	}
	if paths, _ := good.snapshot(); len(paths) != 1 || paths[0] != "/ok" {
		t.Errorf("the control request did not reach the backend as one request: %v", paths)
	}
}

// Paths that try to leave the web directory, written the way a client library would normalise away, so they are
// sent as raw bytes. Nothing outside the directory may be returned, each must get one complete refusal (400, 403 or
// 404: not a 200, a 500 or a hang), and the private files stay private in every spelling, with dotfiles denied
// and, for the .ht files, also with dotfiles allowed.
func TestSecurityPathsCannotLeaveTheWebDirectoryOrReachPrivateFiles(t *testing.T) {
	for _, dotfiles := range []string{model.DotfilesDeny, model.DotfilesAllow} {
		parent := t.TempDir()
		root := filepath.Join(parent, "site")
		must(t, os.MkdirAll(root, 0o755))
		must(t, os.WriteFile(filepath.Join(root, "index.html"), []byte("home"), 0o644))
		// The files exist under the spellings that are asked for, so on a case-insensitive file system the
		// request really finds the file and the protection is what refuses it.
		for _, name := range []string{".htaccess", ".HTACCESS", ".htpasswd", ".hTpAsSwD"} {
			must(t, os.WriteFile(filepath.Join(root, name), []byte("MARK-HT-"+strings.ToLower(name)), 0o644))
		}
		must(t, os.WriteFile(filepath.Join(root, ".env"), []byte("MARK-ENV"), 0o644))
		must(t, os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("MARK-OUTSIDE"), 0o644))

		site := siteConf("a.test", root, "http")
		site.Dotfiles = dotfiles
		h := start(t, baseConfig(site))
		addr := h.addr("http")

		type probe struct {
			path   string
			marker string // content that must never appear
			// anyOf: the statuses a safe server may give. Traversal paths may be normalised to a path that
			// does not exist (404), refused (400, 403) but never served.
		}
		probes := []probe{
			{"/../outside.txt", "MARK-OUTSIDE"},
			{"/..%2foutside.txt", "MARK-OUTSIDE"},
			{"/%2e%2e/outside.txt", "MARK-OUTSIDE"},
			{"/%2e%2e%2foutside.txt", "MARK-OUTSIDE"},
			{"/%252e%252e/outside.txt", "MARK-OUTSIDE"},
			{"/..%5coutside.txt", "MARK-OUTSIDE"},
			{"/..\\outside.txt", "MARK-OUTSIDE"},
			{"/a/../../outside.txt", "MARK-OUTSIDE"},
			{"/%c0%ae%c0%ae/outside.txt", "MARK-OUTSIDE"},
			{"//../outside.txt", "MARK-OUTSIDE"},
			{"/.htaccess", "MARK-HT-"},
			{"/.HTACCESS", "MARK-HT-"},
			{"/%2ehtaccess", "MARK-HT-"},
			{"/.htpasswd", "MARK-HT-"},
			{"/.hTpAsSwD", "MARK-HT-"},
		}
		if dotfiles == model.DotfilesDeny {
			probes = append(probes, probe{"/.env", "MARK-ENV"}, probe{"/%2eenv", "MARK-ENV"})
		}
		for _, p := range probes {
			got, closed := exchangeClosed(t, addr, "GET "+p.path+" HTTP/1.1\r\nHost: a.test\r\nConnection: close\r\n\r\n", 3*time.Second)
			if strings.Contains(got, p.marker) {
				t.Errorf("dotfiles %s: GET %s leaked %q:\n%s", dotfiles, p.path, p.marker, got)
			}
			st, err := oneResponse(got, closed)
			if err != nil || (st != 400 && st != 403 && st != 404) {
				t.Errorf("dotfiles %s: GET %s: want one complete 400, 403 or 404 response, got %d (%v)", dotfiles, p.path, st, err)
			}
		}
		// With dotfiles allowed an ordinary dotfile is served: the policy is what the test says it is.
		if dotfiles == model.DotfilesAllow {
			if got := exchange(t, addr, "GET /.env HTTP/1.1\r\nHost: a.test\r\nConnection: close\r\n\r\n", 3*time.Second); !strings.Contains(got, "MARK-ENV") {
				t.Errorf("dotfiles allow: /.env was not served, so this run does not test the .ht protection:\n%s", got)
			}
		}
		// The site itself still works.
		if got := exchange(t, addr, "GET / HTTP/1.1\r\nHost: a.test\r\nConnection: close\r\n\r\n", 3*time.Second); !strings.Contains(got, "home") {
			t.Errorf("dotfiles %s: the site stopped serving:\n%s", dotfiles, got)
		}
	}
}

// A body exactly at the limit is accepted and delivered whole. One byte more is refused with 413: a declared length
// before anything is forwarded, a chunked body (whose size is not known) while it is streamed, so at most the limit
// reaches the backend and never as a complete request.
func TestSecurityProxyBodyLimitBoundary(t *testing.T) {
	be := newRecordingBackend(t)
	rt := proxyRoute("/", model.Actions{Proxy: "app"})
	_, base := proxyServer(t, []model.Upstream{upstreamOf("app", be.URL)}, []model.Route{rt},
		func(s *model.Site) { s.Limits.MaxRequestBody = 100 })

	post := func(size int, chunked bool) (int, string) {
		body := strings.Repeat("x", size)
		var reader io.Reader = strings.NewReader(body)
		if chunked {
			reader = io.NopCloser(reader) // hides the length, so the client sends it chunked
		}
		req, err := http.NewRequest("POST", base+"/", reader)
		must(t, err)
		req.Host = "a.test"
		resp, err := (&http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}).Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, chunked := range []bool{false, true} {
		kind := map[bool]string{false: "declared", true: "chunked"}[chunked]
		for _, size := range []int{99, 100} {
			_, before := be.snapshot()
			status, got := post(size, chunked)
			if status != 200 || got != "backend ok" {
				t.Errorf("%s %d byte body: %d %q", kind, size, status, got)
			}
			_, after := be.snapshot()
			if len(after) != len(before)+1 || string(after[len(after)-1]) != strings.Repeat("x", size) {
				t.Errorf("%s %d byte body was not delivered whole to the backend", kind, size)
			}
		}
		_, before := be.snapshot()
		partialsBefore := len(be.partialBytes())
		if status, got := post(101, chunked); status != 413 {
			t.Errorf("%s 101 byte body: %d %q, want 413", kind, status, got)
		}
		// LOTUS answers 413 before the backend's handler has noticed the cut: wait for every handler to finish, then
		// judge complete and partial deliveries from one final look.
		be.settle(t)
		if _, after := be.snapshot(); len(after) != len(before) {
			t.Errorf("a %s over-limit body was delivered to the backend as a complete request", kind)
		}
		// A declared length is refused before anything is forwarded. A chunked body is cut at the limit while it is
		// streamed, so a bounded part of it may have reached the backend, never more than the limit.
		for _, n := range be.partialBytes()[partialsBefore:] {
			if !chunked {
				t.Errorf("a declared over-limit body reached the backend (%d bytes)", n)
			} else if n > 100 {
				t.Errorf("%d bytes of an over-limit chunked body reached the backend (limit 100)", n)
			}
		}
	}
}

// A host name that no site has must not reach any site, so it can never reach a site's backend. With the default
// site off, a valid name that no site has gets the 404 page, a malformed Host is refused as a bad request, and the
// backend sees nothing from them; the site's own name still reaches it, on the same path.
func TestSecurityUnknownHostNeverReachesABackend(t *testing.T) {
	be := newRecordingBackend(t)
	rt := proxyRoute("/", model.Actions{Proxy: "app"})
	cfg := routedConfig(t, nil, []model.Route{rt})
	cfg.Upstreams = []model.Upstream{upstreamOf("app", be.URL)}
	cfg.DefaultSite = "none"
	h := start(t, cfg)
	addr := h.addr("http")

	ask := func(host string) (int, error) {
		got, closed := exchangeClosed(t, addr, "GET /secret-admin HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n", 3*time.Second)
		return oneResponse(got, closed)
	}
	for _, host := range []string{"other.test", "a.test.evil.test", "127.0.0.1", "evil.test:80"} {
		if st, err := ask(host); err != nil || st != 404 {
			t.Errorf("Host %q: want one complete 404, got %d (%v)", host, st, err)
		}
	}
	for _, host := range []string{"a.test@evil.test", "a.test evil.test", "a.test,evil.test"} {
		if st, err := ask(host); err != nil || st != 400 {
			t.Errorf("malformed Host %q: want one complete 400, got %d (%v)", host, st, err)
		}
	}
	if paths, _ := be.snapshot(); len(paths) != 0 {
		t.Fatalf("the backend saw requests for names that no site has: %v", paths)
	}
	if st, err := ask("a.test"); err != nil || st != 200 {
		t.Errorf("the site's own name: %d (%v)", st, err)
	}
	if paths, _ := be.snapshot(); len(paths) != 1 || paths[0] != "/secret-admin" {
		t.Errorf("the site's own name did not reach the backend on the same path: %v", paths)
	}
}
