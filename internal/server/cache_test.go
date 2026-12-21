package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/cache"
	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/fastcgi/fcgitest"
	"github.com/laikait/lotus/internal/metrics"
)

// ---- helpers ----

// countedBackend is an HTTP backend that counts the requests that reach it.
type countedBackend struct {
	srv *httptest.Server
	n   atomic.Int32
}

func newCounted(t *testing.T, h http.HandlerFunc) *countedBackend {
	t.Helper()
	cb := &countedBackend{}
	cb.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cb.n.Add(1)
		h(w, r)
	}))
	t.Cleanup(cb.srv.Close)
	return cb
}

func (c *countedBackend) count() int { return int(c.n.Load()) }

func cacheRoute(rc model.RouteCache) model.Route {
	r := proxyRoute("/app/", model.Actions{Proxy: "app"})
	r.Cache = &rc
	return r
}

func defaultRouteCache() model.RouteCache {
	return model.RouteCache{Zone: "pages", TTL: model.Duration(time.Minute), LockTimeout: model.Duration(2 * time.Second), Cookies: model.CookiesBypassAny}
}

func testZone() model.CacheZone {
	return model.CacheZone{Name: "pages", MaxSize: 8 << 20, MaxEntrySize: 1 << 20}
}

// cachedConfig is a site whose /app/ route proxies to be and caches.
func cachedConfig(t *testing.T, be string, rc model.RouteCache, zone model.CacheZone) *model.Config {
	t.Helper()
	cfg := routedConfig(t, func(s *model.Site) {
		s.SecurityHeaders = []model.Header{{Name: "X-Frame-Options", Value: "DENY"}}
	}, []model.Route{cacheRoute(rc)})
	cfg.Upstreams = []model.Upstream{upstreamOf("app", be)}
	cfg.Caches = []model.CacheZone{zone}
	return cfg
}

func startCached(t *testing.T, be string, rc model.RouteCache) (*harness, string) {
	t.Helper()
	h := start(t, cachedConfig(t, be, rc, testZone()))
	return h, "http://" + h.addr("http")
}

func xc(resp *http.Response) string { return resp.Header.Get("X-Cache") }

// fakeClock is a clock tests move by hand.
type fakeClock struct{ ns atomic.Int64 }

func newClock() *fakeClock {
	c := &fakeClock{}
	c.ns.Store(time.Now().UnixNano())
	return c
}
func (c *fakeClock) now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *fakeClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

func zoneStore(h *harness, name string) *cache.Store {
	h.srv.cacheMu.Lock()
	defer h.srv.cacheMu.Unlock()
	return h.srv.caches[name]
}

func page200(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }
}

// tls0 stands for a TLS connection state in requests of tests.
var tls0 tls.ConnectionState

// ---- tests ----

func TestCacheAnswersRepeatedRequests(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Apache/2.4 (leaky)")
		w.Header().Set("X-Frame-Options", "ALLOWALL")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "page %s", r.URL.RequestURI())
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())

	first, body1 := do(t, "GET", base+"/app/x?y=1", nil, "")
	if xc(first) != "MISS" || body1 != "page /app/x?y=1" {
		t.Fatalf("first: %s %q", xc(first), body1)
	}
	second, body2 := do(t, "GET", base+"/app/x?y=1", nil, "")
	if xc(second) != "HIT" || body2 != body1 {
		t.Fatalf("second: %s %q", xc(second), body2)
	}
	if be.count() != 1 {
		t.Fatalf("backend saw %d requests, want 1", be.count())
	}
	for i, r := range []*http.Response{first, second} {
		if got := r.Header.Values("Server"); len(got) != 1 || got[0] != serverHeader {
			t.Errorf("response %d: Server = %v", i, got)
		}
		if got := r.Header.Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
			t.Errorf("response %d: X-Frame-Options = %v; the backend must not override the site's headers", i, got)
		}
		if r.Header.Get("Content-Type") != "text/plain" {
			t.Errorf("response %d: Content-Type = %q", i, r.Header.Get("Content-Type"))
		}
	}
	// Another query string is another page.
	if other, _ := do(t, "GET", base+"/app/x?y=2", nil, ""); xc(other) != "MISS" {
		t.Fatalf("another query: %s", xc(other))
	}
	// HEAD is answered from the stored GET, without a body.
	head, hb := do(t, "HEAD", base+"/app/x?y=1", nil, "")
	if xc(head) != "HIT" || hb != "" || head.Header.Get("Content-Length") != fmt.Sprint(len(body1)) {
		t.Fatalf("HEAD: %s %q cl=%s", xc(head), hb, head.Header.Get("Content-Length"))
	}
	if be.count() != 2 {
		t.Fatalf("backend saw %d requests, want 2", be.count())
	}
}

func TestCacheKeepsSitesApart(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "for "+r.Host) })
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), testZone())
	b := cfg.Sites[0]
	b.Name = "b.test"
	cfg.Sites = append(cfg.Sites, b)
	h := start(t, cfg)
	base := "http://" + h.addr("http")

	_, a1 := getHost(t, base+"/app/p", "a.test")
	_, b1 := getHost(t, base+"/app/p", "b.test")
	ra, a2 := getHost(t, base+"/app/p", "a.test")
	rb, b2 := getHost(t, base+"/app/p", "b.test")
	if a1 != "for a.test" || b1 != "for b.test" || a2 != a1 || b2 != b1 {
		t.Fatalf("sites share entries: %q %q %q %q", a1, b1, a2, b2)
	}
	if xc(ra) != "HIT" || xc(rb) != "HIT" || be.count() != 2 {
		t.Fatalf("%s %s backend=%d", xc(ra), xc(rb), be.count())
	}
}

func TestCacheNeverStoresWhatItMustNot(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/private":
			w.Header().Set("Cache-Control", "private, max-age=600")
		case "/app/nostore":
			w.Header().Set("Cache-Control", "no-store")
		case "/app/cookie":
			w.Header().Set("Set-Cookie", "session=abc; HttpOnly")
		case "/app/vary":
			w.Header().Set("Vary", "*")
		case "/app/error":
			w.WriteHeader(500)
		case "/app/redirect":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(302)
		}
		io.WriteString(w, "body")
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	for _, p := range []string{"private", "nostore", "cookie", "vary", "error", "redirect"} {
		before := be.count()
		for i := 0; i < 3; i++ {
			resp, _ := do(t, "GET", base+"/app/"+p, nil, "")
			if xc(resp) == "HIT" {
				t.Fatalf("/app/%s was served from the cache", p)
			}
		}
		if got := be.count() - before; got != 3 {
			t.Errorf("/app/%s: backend saw %d of 3 requests", p, got)
		}
	}
}

func TestCacheBypassesRequestsWithCredentials(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "user="+r.Header.Get("Cookie")) })
	_, base := startCached(t, be.srv.URL, defaultRouteCache())

	// A logged-in visitor's page must not be shared, and not stored.
	for _, hdr := range []map[string]string{{"Cookie": "session=alice"}, {"Authorization": "Bearer t"}} {
		resp, body := do(t, "GET", base+"/app/me", hdr, "")
		if xc(resp) != "BYPASS" {
			t.Fatalf("%v: X-Cache = %s", hdr, xc(resp))
		}
		if hdr["Cookie"] != "" && body != "user=session=alice" {
			t.Fatalf("body %q", body)
		}
	}
	anon, body := do(t, "GET", base+"/app/me", nil, "")
	if xc(anon) != "MISS" || body != "user=" {
		t.Fatalf("an anonymous visitor got %s %q", xc(anon), body)
	}
	if again, _ := do(t, "GET", base+"/app/me", nil, ""); xc(again) != "HIT" {
		t.Fatalf("anonymous page not cached: %s", xc(again))
	}
	// A request with a cookie still doesn't take the anonymous copy.
	if resp, body := do(t, "GET", base+"/app/me", map[string]string{"Cookie": "session=bob"}, ""); xc(resp) != "BYPASS" || body != "user=session=bob" {
		t.Fatalf("bob got %s %q", xc(resp), body)
	}
}

func TestCacheCookiePolicies(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*model.RouteCache)
		cookie  string
		wantHit bool
	}{
		{"ignore all", func(rc *model.RouteCache) { rc.Cookies = model.CookiesBypassNone }, "a=1", true},
		{"named, other cookie", func(rc *model.RouteCache) {
			rc.Cookies, rc.BypassCookies = model.CookiesBypassNamed, []string{"wordpress_logged_in_*"}
		}, "theme=dark", true},
		{"named, listed cookie", func(rc *model.RouteCache) {
			rc.Cookies, rc.BypassCookies = model.CookiesBypassNamed, []string{"wordpress_logged_in_*"}
		}, "wordpress_logged_in_x=1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			be := newCounted(t, page200("x"))
			rc := defaultRouteCache()
			c.mutate(&rc)
			_, base := startCached(t, be.srv.URL, rc)
			do(t, "GET", base+"/app/k", nil, "")
			resp, _ := do(t, "GET", base+"/app/k", map[string]string{"Cookie": c.cookie}, "")
			if (xc(resp) == "HIT") != c.wantHit {
				t.Fatalf("X-Cache = %s", xc(resp))
			}
		})
	}
}

func TestCacheWritesInvalidate(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			version.Add(1)
			w.WriteHeader(201)
			return
		}
		fmt.Fprintf(w, "v%d", version.Load())
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	if _, body := do(t, "GET", base+"/app/items", nil, ""); body != "v1" {
		t.Fatal(body)
	}
	if _, body := do(t, "GET", base+"/app/items?page=2", nil, ""); body != "v1" {
		t.Fatal(body)
	}
	if resp, _ := do(t, "POST", base+"/app/items", nil, "new"); resp.StatusCode != 201 {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
	for _, u := range []string{"/app/items", "/app/items?page=2"} {
		resp, body := do(t, "GET", base+u, nil, "")
		if body != "v2" || xc(resp) != "MISS" {
			t.Fatalf("%s after a POST: %s %q; the stored copy is stale", u, xc(resp), body)
		}
	}
}

func TestCacheExpiresAndServesStaleOnBackendErrors(t *testing.T) {
	var mode atomic.Int32 // 0 ok, 1 error 503
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 1 {
			w.WriteHeader(503)
			io.WriteString(w, "maintenance")
			return
		}
		io.WriteString(w, "fresh content")
	})
	rc := defaultRouteCache()
	rc.TTL = model.Duration(10 * time.Second)
	rc.StaleIfError = model.Duration(time.Hour)
	h, base := startCached(t, be.srv.URL, rc)
	clock := newClock()
	zoneStore(h, "pages").SetClock(clock.now)

	do(t, "GET", base+"/app/s", nil, "")
	clock.advance(5 * time.Second)
	if resp, _ := do(t, "GET", base+"/app/s", nil, ""); xc(resp) != "HIT" {
		t.Fatalf("within the lifetime: %s", xc(resp))
	}
	clock.advance(10 * time.Second) // past the lifetime
	mode.Store(1)
	resp, body := do(t, "GET", base+"/app/s", nil, "")
	if resp.StatusCode != 200 || body != "fresh content" || xc(resp) != "STALE" {
		t.Fatalf("a 503 from the backend: %d %q %s", resp.StatusCode, body, xc(resp))
	}
	// The backend disappears altogether: the proxy can't connect.
	be.srv.Close()
	resp, body = do(t, "GET", base+"/app/s", nil, "")
	if resp.StatusCode != 200 || body != "fresh content" || xc(resp) != "STALE" {
		t.Fatalf("backend down: %d %q %s", resp.StatusCode, body, xc(resp))
	}
	if !strings.Contains(h.stderr.String(), "served a stale cached response") {
		t.Errorf("serving stale was not logged:\n%s", h.stderr.String())
	}
	// Past the stale window the error is the answer.
	clock.advance(2 * time.Hour)
	if resp, _ := do(t, "GET", base+"/app/s", nil, ""); resp.StatusCode != 502 && resp.StatusCode != 503 {
		t.Fatalf("after the stale window: %d", resp.StatusCode)
	}
	// A page that was never cached gets the proxy's own error.
	if resp, _ := do(t, "GET", base+"/app/never", nil, ""); resp.StatusCode != 502 && resp.StatusCode != 503 {
		t.Fatalf("uncached page, backend down: %d", resp.StatusCode)
	}
}

func TestCacheIsHitEvenWhenTheBackendIsDown(t *testing.T) {
	be := newCounted(t, page200("hello"))
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	do(t, "GET", base+"/app/up", nil, "")
	be.srv.Close()
	resp, body := do(t, "GET", base+"/app/up", nil, "")
	if resp.StatusCode != 200 || body != "hello" || xc(resp) != "HIT" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, xc(resp))
	}
}

func TestCacheCoalescesSimultaneousMisses(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		io.WriteString(w, "slow page")
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	const n = 12
	var wg sync.WaitGroup
	var bad atomic.Int32
	var hits atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, body := do(t, "GET", base+"/app/herd", nil, "")
			if resp.StatusCode != 200 || body != "slow page" {
				bad.Add(1)
			}
			if xc(resp) == "HIT" {
				hits.Add(1)
			}
		}()
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d bad responses", bad.Load())
	}
	if be.count() != 1 {
		t.Fatalf("backend saw %d requests for %d simultaneous ones", be.count(), n)
	}
	if hits.Load() != n-1 {
		t.Fatalf("%d hits, want %d", hits.Load(), n-1)
	}
}

func TestCacheLargeResponsesPassThrough(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 160<<10) // 2.5 MiB, over max_entry_size
	be := newCounted(t, page200(big))
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	for i := 0; i < 2; i++ {
		resp, body := do(t, "GET", base+"/app/big", nil, "")
		if body != big || xc(resp) != "MISS" {
			t.Fatalf("round %d: %s, %d bytes", i, xc(resp), len(body))
		}
	}
	if be.count() != 2 {
		t.Fatalf("backend saw %d requests", be.count())
	}
}

func TestCacheRangeAndConditionalRequestsOnAHit(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		io.WriteString(w, "0123456789")
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	do(t, "GET", base+"/app/r", nil, "")
	resp, body := do(t, "GET", base+"/app/r", map[string]string{"Range": "bytes=3-5"}, "")
	if resp.StatusCode != 206 || body != "345" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	resp, body = do(t, "GET", base+"/app/r", map[string]string{"If-None-Match": `"abc"`}, "")
	if resp.StatusCode != 304 || body != "" {
		t.Fatalf("conditional: %d %q", resp.StatusCode, body)
	}
	if be.count() != 1 {
		t.Fatalf("backend saw %d requests", be.count())
	}
}

func TestCacheVaryOnAcceptEncoding(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Accept-Language")
		fmt.Fprint(w, "lang="+r.Header.Get("Accept-Language"))
	})
	_, base := startCached(t, be.srv.URL, defaultRouteCache())
	get := func(lang string) (*http.Response, string) {
		return do(t, "GET", base+"/app/v", map[string]string{"Accept-Language": lang}, "")
	}
	if _, b := get("de"); b != "lang=de" {
		t.Fatal(b)
	}
	if r, b := get("fr"); b != "lang=fr" || xc(r) != "MISS" {
		t.Fatalf("a different language got %s %q", xc(r), b)
	}
	if r, b := get("de"); b != "lang=de" || xc(r) != "HIT" {
		t.Fatalf("first variant lost: %s %q", xc(r), b)
	}
}

func TestCacheEntriesSurviveAReload(t *testing.T) {
	be := newCounted(t, page200("kept"))
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), testZone())
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	do(t, "GET", base+"/app/a", nil, "")
	do(t, "GET", base+"/app/b", nil, "")

	reload := func(rc model.RouteCache, zone model.CacheZone) {
		t.Helper()
		next := cachedConfig(t, be.srv.URL, rc, zone)
		next.Sites[0].Root = cfg.Sites[0].Root
		next.Listeners = cfg.Listeners
		if err := h.srv.Reload(next); err != nil {
			t.Fatal(err)
		}
	}
	reload(defaultRouteCache(), testZone())
	if resp, _ := do(t, "GET", base+"/app/a", nil, ""); xc(resp) != "HIT" {
		t.Fatalf("after a reload: %s", xc(resp))
	}

	// Shrinking the zone drops entries at once.
	small := testZone()
	small.MaxSize = 1 << 20
	for i := 0; i < 40; i++ {
		do(t, "GET", base+fmt.Sprintf("/app/fill%d", i), nil, "")
	}
	before, _ := h.srv.Caches("pages")
	tiny := small
	tiny.MaxSize, tiny.MaxEntrySize = 3000, 1000
	reload(defaultRouteCache(), tiny)
	after, _ := h.srv.Caches("pages")
	if after[0].Bytes > 3000 || after[0].Entries >= before[0].Entries || after[0].MaxBytes != 3000 {
		t.Fatalf("before %+v, after %+v", before[0], after[0])
	}

	// A zone that is gone from the configuration is gone.
	plain := routedConfig(t, nil, []model.Route{proxyRoute("/app/", model.Actions{Proxy: "app"})})
	plain.Upstreams = []model.Upstream{upstreamOf("app", be.srv.URL)}
	plain.Sites[0].Root = cfg.Sites[0].Root
	plain.Listeners = cfg.Listeners
	if err := h.srv.Reload(plain); err != nil {
		t.Fatal(err)
	}
	if infos, _ := h.srv.Caches(""); len(infos) != 0 {
		t.Fatalf("zones left: %+v", infos)
	}
	if resp, _ := do(t, "GET", base+"/app/a", nil, ""); xc(resp) != "" {
		t.Fatalf("route without cache sets X-Cache: %q", xc(resp))
	}
}

func TestCacheStatusAndPurge(t *testing.T) {
	be := newCounted(t, page200("x"))
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), testZone())
	b := cfg.Sites[0]
	b.Name = "b.test"
	cfg.Sites = append(cfg.Sites, b)
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	fill := func() {
		for _, host := range []string{"a.test", "b.test"} {
			for _, p := range []string{"/app/news/1", "/app/news/2", "/app/other"} {
				getHost(t, base+p, host)
			}
		}
	}
	fill()
	infos, err := h.srv.Caches("")
	if err != nil || len(infos) != 1 || infos[0].Zone != "pages" || infos[0].Entries != 6 || infos[0].Misses != 6 {
		t.Fatalf("%+v %v", infos, err)
	}
	getHost(t, base+"/app/other", "a.test")
	infos, _ = h.srv.Caches("pages")
	if infos[0].Hits != 1 {
		t.Fatalf("hits = %d", infos[0].Hits)
	}
	if _, err := h.srv.Caches("nope"); err == nil {
		t.Fatal("unknown zone accepted")
	}

	steps := []struct {
		m    cache.Match
		want int
	}{
		{cache.Match{Host: "a.test", Path: "/app/other"}, 1},
		{cache.Match{Prefix: "/app/news/"}, 4},
		{cache.Match{All: true}, 1},
	}
	for _, s := range steps {
		if got, err := h.srv.PurgeCache("pages", s.m); err != nil || got != s.want {
			t.Fatalf("purge %+v: %d %v, want %d", s.m, got, err, s.want)
		}
	}
	fill()
	for name, m := range map[string]cache.Match{
		"nothing":       {},
		"all and path":  {All: true, Path: "/app/x"},
		"path+prefix":   {Path: "/a", Prefix: "/b"},
		"relative path": {Path: "app/x"},
		"host only":     {Host: "a.test"},
	} {
		if _, err := h.srv.PurgeCache("pages", m); err == nil {
			t.Errorf("%s: the purge was accepted", name)
		}
	}
	if got, _ := h.srv.Caches("pages"); got[0].Entries != 6 {
		t.Fatalf("a rejected purge removed entries: %+v", got[0])
	}
	if _, err := h.srv.PurgeCache("nope", cache.Match{All: true}); err == nil {
		t.Fatal("unknown zone accepted")
	}
	// After a purge the page is fetched again.
	h.srv.PurgeCache("pages", cache.Match{All: true})
	before := be.count()
	if resp, _ := do(t, "GET", base+"/app/news/1", nil, ""); xc(resp) != "MISS" || be.count() != before+1 {
		t.Fatalf("after a purge: %s", xc(resp))
	}
}

func TestCacheMetrics(t *testing.T) {
	be := newCounted(t, page200("m"))
	cfg := withMetrics(cachedConfig(t, be.srv.URL, defaultRouteCache(), testZone()))
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	do(t, "GET", base+"/app/m", nil, "")                                // miss
	do(t, "GET", base+"/app/m", nil, "")                                // hit
	do(t, "GET", base+"/app/m", nil, "")                                // hit
	do(t, "GET", base+"/app/m", map[string]string{"Cookie": "s=1"}, "") // bypass
	do(t, "GET", base+"/app/m2", nil, "")                               // miss

	fams, _ := scrape(t, h, nil)
	for _, c := range []struct {
		result string
		want   float64
	}{{"hit", 2}, {"miss", 2}, {"bypass", 1}, {"stale", 0}} {
		if v, ok := fams.value(t, "lotus_cache_requests_total", map[string]string{"zone": "pages", "result": c.result}); !ok || v != c.want {
			t.Errorf("lotus_cache_requests_total{result=%q} = %v (found %v), want %v", c.result, v, ok, c.want)
		}
	}
	if v, ok := fams.value(t, "lotus_cache_entries", map[string]string{"zone": "pages"}); !ok || v != 2 {
		t.Errorf("entries = %v", v)
	}
	if v, ok := fams.value(t, "lotus_cache_size_bytes", map[string]string{"zone": "pages"}); !ok || v <= 0 {
		t.Errorf("size = %v", v)
	}
	if v, ok := fams.value(t, "lotus_cache_max_size_bytes", map[string]string{"zone": "pages"}); !ok || v != float64(8<<20) {
		t.Errorf("max size = %v", v)
	}
	if v, ok := fams.value(t, "lotus_cache_stored_total", map[string]string{"zone": "pages"}); !ok || v != 2 {
		t.Errorf("stored = %v", v)
	}
}

func TestCacheHidesNothingFromErrorPagesAndStatus(t *testing.T) {
	// A cached 404 from the backend is the backend's page, as without a cache.
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=30")
		w.WriteHeader(404)
		io.WriteString(w, "backend 404 page")
	})
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), testZone())
	cfg.Sites[0].Routes[0].ErrorPages = map[int]string{404: "/404.html"}
	cfg.Sites[0].ErrorPages = map[int]string{404: "/404.html"}
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	for i, want := range []string{"MISS", "HIT"} {
		resp, body := do(t, "GET", base+"/app/gone", nil, "")
		if resp.StatusCode != 404 || body != "backend 404 page" || xc(resp) != want {
			t.Fatalf("round %d: %d %q %s", i, resp.StatusCode, body, xc(resp))
		}
	}
}

func TestCacheKeyFollowsTheRequestedURL(t *testing.T) {
	store := cache.New(1<<20, 1<<10)
	rt := &siteRuntime{caches: map[string]*cache.Store{"pages": store}}
	route := &model.Route{Cache: &model.RouteCache{Zone: "pages", Cookies: model.CookiesBypassAny}}
	mk := func(rawurl, host string, tls bool) *http.Request {
		r := httptest.NewRequest("GET", rawurl, nil)
		r.Host = host
		if tls {
			r.TLS = &tls0
		}
		return r
	}
	cases := []struct {
		name string
		r    *http.Request
		want cache.Key
	}{
		{"plain", mk("/a/b?x=1", "Example.COM", false), cache.Key{Host: "example.com", Path: "/a/b", Query: "x=1", Scheme: "http"}},
		{"port and dot are not part of the host", mk("/a", "example.com.:8080", false), cache.Key{Host: "example.com", Path: "/a", Scheme: "http"}},
		{"tls", mk("/a", "example.com", true), cache.Key{Host: "example.com", Path: "/a", Scheme: "https"}},
		{"escaped path stays escaped", mk("/a%20b/c%2Fd", "example.com", false), cache.Key{Host: "example.com", Path: "/a%20b/c%2Fd", Scheme: "http"}},
		{"query is raw", mk("/a?b=%41&c", "example.com", false), cache.Key{Host: "example.com", Path: "/a", Query: "b=%41&c", Scheme: "http"}},
	}
	for _, c := range cases {
		scheme := "http"
		if c.r.TLS != nil {
			scheme = "https"
		}
		cc := rt.cacheFor(route, c.r, scheme)
		if cc == nil || cc.key != c.want || cc.store != store {
			t.Errorf("%s: %+v, want %+v", c.name, cc, c.want)
		}
	}
	if cc := rt.cacheFor(&model.Route{}, mk("/", "example.com", false), "http"); cc != nil {
		t.Error("a route without a cache got one")
	}
	if cc := rt.cacheFor(nil, mk("/", "example.com", false), "http"); cc != nil {
		t.Error("no route, a cache")
	}
	if cc := rt.cacheFor(&model.Route{Cache: &model.RouteCache{Zone: "gone"}}, mk("/", "example.com", false), "http"); cc != nil {
		t.Error("a zone that doesn't exist must not panic or cache")
	}
	if cc := rt.cacheFor(route, mk("/", "bad host", false), "http"); cc != nil {
		t.Error("an invalid host must not be cached under")
	}
}

func TestCacheOptionsFromTheConfiguration(t *testing.T) {
	o := cacheOptions(&model.RouteCache{
		TTL: model.Duration(time.Minute), NegativeTTL: model.Duration(3 * time.Second),
		StaleIfError: model.Duration(time.Hour), LockTimeout: model.Duration(7 * time.Second), Cookies: model.CookiesBypassAny,
	})
	if o.TTL != time.Minute || o.NegativeTTL != 3*time.Second || o.StaleIfError != time.Hour || o.LockTimeout != 7*time.Second || o.Cookies != cache.CookiesAny {
		t.Fatalf("%+v", o)
	}
	if o := cacheOptions(&model.RouteCache{Cookies: model.CookiesBypassNone}); o.Cookies != cache.CookiesIgnore {
		t.Fatalf("%+v", o)
	}
	o = cacheOptions(&model.RouteCache{Cookies: model.CookiesBypassNamed, BypassCookies: []string{"a", "b*"}})
	if o.Cookies != cache.CookiesNamed || len(o.CookieNames) != 2 || o.CookieNames[1] != "b*" {
		t.Fatalf("%+v", o)
	}
}

// ---- PHP ----

// startCachedPHP is startPHP with a cache zone and a cache on the script route.
func startCachedPHP(t *testing.T, handler func(*fcgitest.Req), rc model.RouteCache) *phpTest {
	t.Helper()
	pt := &phpTest{calls: &calls{}}
	pt.be = fcgitest.New(t, func(r *fcgitest.Req) {
		pt.calls.add(r.Params, nil)
		handler(r)
	})
	re := `\.php(/|$)`
	routes := []model.Route{
		{Kind: model.RouteRegex, Path: re, Regexp: mustRe(re), Actions: model.Actions{PHP: "app"}, Cache: &rc},
		{Kind: model.RoutePrefix, Path: "/", Actions: model.Actions{TryFiles: []string{"{uri}", "{uri}/", "/index.php?{query}"}}},
	}
	cfg := routedConfig(t, func(s *model.Site) {
		s.Index = []string{"index.php", "index.html"}
		writePHPFiles(t, s.Root)
	}, routes)
	cfg.PHPBackends = []model.PHPBackend{{Name: "app", Network: "tcp", Address: pt.be.Addr(), Timeout: model.Duration(3 * time.Second)}}
	cfg.Caches = []model.CacheZone{testZone()}
	pt.cfg, pt.root = cfg, cfg.Sites[0].Root
	pt.h = start(t, cfg)
	pt.base = "http://" + pt.h.addr("http")
	return pt
}

func TestCacheForPHPKeysOnTheRequestedURL(t *testing.T) {
	p := startCachedPHP(t, func(r *fcgitest.Req) {
		r.Respond("Content-Type: text/html", "page for "+r.Params["REQUEST_URI"])
	}, defaultRouteCache())

	first, b1 := p.get(t, "/pretty/url?x=1")
	if first.StatusCode != 200 || b1 != "page for /pretty/url?x=1" || xc(first) != "MISS" {
		t.Fatalf("%d %q %s", first.StatusCode, b1, xc(first))
	}
	second, b2 := p.get(t, "/pretty/url?x=1")
	if b2 != b1 || xc(second) != "HIT" || p.calls.count() != 1 {
		t.Fatalf("%q %s calls=%d", b2, xc(second), p.calls.count())
	}
	// Both of these run /index.php?x=1 after routing, and must not share a page:
	// the key is the URL the client asked for.
	if other, body := p.get(t, "/pretty/other?x=1"); body != "page for /pretty/other?x=1" || xc(other) != "MISS" {
		t.Fatalf("%q %s", body, xc(other))
	}
	if p.calls.count() != 2 {
		t.Fatalf("PHP ran %d times", p.calls.count())
	}
	// Static files on the same site are not cached.
	if resp, body := p.get(t, "/style.css"); body != "body{}" || xc(resp) != "" {
		t.Fatalf("static file: %q X-Cache=%q", body, xc(resp))
	}
}

func TestCacheForPHPSkipsSessionsAndCookies(t *testing.T) {
	p := startCachedPHP(t, func(r *fcgitest.Req) {
		switch r.Params["QUERY_STRING"] {
		case "session":
			r.Respond("Content-Type: text/html\r\nSet-Cookie: PHPSESSID=abc; path=/\r\nCache-Control: no-store, no-cache, must-revalidate\r\nExpires: Thu, 19 Nov 1981 08:52:00 GMT", "private page")
		default:
			r.Respond("Content-Type: text/html", "public page "+r.Params["HTTP_COOKIE"])
		}
	}, defaultRouteCache())

	for i := 0; i < 3; i++ {
		if resp, _ := p.get(t, "/app.php?session"); xc(resp) == "HIT" {
			t.Fatal("a response that starts a session was served from the cache")
		}
	}
	if p.calls.count() != 3 {
		t.Fatalf("PHP ran %d times for 3 session requests", p.calls.count())
	}
	p.get(t, "/app.php?public")
	if resp, body := do(t, "GET", p.base+"/app.php?public", map[string]string{"Cookie": "PHPSESSID=zzz"}, ""); xc(resp) != "BYPASS" || body != "public page PHPSESSID=zzz" {
		t.Fatalf("%s %q", xc(resp), body)
	}
}

func TestCacheForPHPDoesNotStoreFailures(t *testing.T) {
	var fail atomic.Bool
	p := startCachedPHP(t, func(r *fcgitest.Req) {
		if fail.Load() {
			r.Respond("Status: 500 Internal Server Error\r\nContent-Type: text/html", "broken")
			return
		}
		r.Respond("Content-Type: text/html", "fine")
	}, defaultRouteCache())
	fail.Store(true)
	for i := 0; i < 2; i++ {
		if resp, body := p.get(t, "/app.php"); resp.StatusCode != 500 || body != "broken" || xc(resp) == "HIT" {
			t.Fatalf("%d %q %s", resp.StatusCode, body, xc(resp))
		}
	}
	fail.Store(false)
	if resp, body := p.get(t, "/app.php"); resp.StatusCode != 200 || body != "fine" || xc(resp) != "MISS" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, xc(resp))
	}
	if resp, _ := p.get(t, "/app.php"); xc(resp) != "HIT" {
		t.Fatalf("%s", xc(resp))
	}
}

// ---- the disk tier ----

func diskZone(t *testing.T) model.CacheZone {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "cache")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	z := testZone()
	z.Path, z.DiskMaxSize = dir, 64<<20
	return z
}

func waitDiskFiles(t *testing.T, h *harness, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		infos, _ := h.srv.Caches("pages")
		if len(infos) == 1 && !infos[0].Disk.Scanning && infos[0].Disk.Entries >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the disk tier did not reach %d files: %+v", n, infos)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCacheDiskTierSurvivesARestart(t *testing.T) {
	be := newCounted(t, page200("from disk"))
	zone := diskZone(t)
	h1 := start(t, cachedConfig(t, be.srv.URL, defaultRouteCache(), zone))
	base1 := "http://" + h1.addr("http")
	if resp, _ := do(t, "GET", base1+"/app/a?x=1", nil, ""); xc(resp) != "MISS" {
		t.Fatalf("first: %s", xc(resp))
	}
	waitDiskFiles(t, h1, 1)
	h1.srv.Shutdown(context.Background())

	// A new server on the same folder, as after a restart.
	h2 := start(t, cachedConfig(t, be.srv.URL, defaultRouteCache(), zone))
	base2 := "http://" + h2.addr("http")
	waitDiskFiles(t, h2, 1) // the scan finds the file
	resp, body := do(t, "GET", base2+"/app/a?x=1", nil, "")
	if xc(resp) != "HIT" || body != "from disk" {
		t.Fatalf("after a restart: %s %q", xc(resp), body)
	}
	if be.count() != 1 {
		t.Fatalf("the backend ran %d times, want 1", be.count())
	}
	infos, _ := h2.srv.Caches("pages")
	if infos[0].Disk.Hits != 1 || !infos[0].Disk.On {
		t.Fatalf("%+v", infos[0].Disk)
	}

	// Purging removes the file as well.
	if n, err := h2.srv.PurgeCache("pages", cache.Match{All: true}); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if resp, _ := do(t, "GET", base2+"/app/a?x=1", nil, ""); xc(resp) != "MISS" {
		t.Fatalf("after a purge: %s", xc(resp))
	}

	var sb strings.Builder
	w := metrics.NewWriter(&sb)
	h2.srv.writeCacheMetrics(w)
	for _, want := range []string{"lotus_cache_disk_entries", "lotus_cache_disk_hits_total", "lotus_cache_disk_dropped_total"} {
		if !strings.Contains(sb.String(), want) {
			t.Errorf("metric %s missing", want)
		}
	}
}

func TestCacheDiskTierKeepsLargeResponsesOnDiskOnly(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 64<<10) // 1 MiB, the limit of a memory entry
	big += big                                        // 2 MiB: above it
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(big)))
		io.WriteString(w, big)
	})
	zone := diskZone(t)
	zone.DiskMaxEntry = 8 << 20
	h1 := start(t, cachedConfig(t, be.srv.URL, defaultRouteCache(), zone))
	base1 := "http://" + h1.addr("http")
	if resp, body := do(t, "GET", base1+"/app/big", nil, ""); xc(resp) != "MISS" || body != big {
		t.Fatalf("first: %s, %d bytes", xc(resp), len(body))
	}
	waitDiskFiles(t, h1, 1)
	if infos, _ := h1.srv.Caches("pages"); infos[0].Entries != 0 {
		t.Fatalf("memory holds %d entries", infos[0].Entries)
	}
	h1.srv.Shutdown(context.Background())

	h2 := start(t, cachedConfig(t, be.srv.URL, defaultRouteCache(), zone))
	base2 := "http://" + h2.addr("http")
	waitDiskFiles(t, h2, 1)
	if resp, body := do(t, "GET", base2+"/app/big", nil, ""); xc(resp) != "HIT" || body != big {
		t.Fatalf("after a restart: %s, %d bytes", xc(resp), len(body))
	}
	if be.count() != 1 {
		t.Fatalf("the backend ran %d times, want 1", be.count())
	}

	// Without the setting the same response is passed on and not kept.
	zone2 := diskZone(t)
	h3 := start(t, cachedConfig(t, be.srv.URL, defaultRouteCache(), zone2))
	base3 := "http://" + h3.addr("http")
	do(t, "GET", base3+"/app/big", nil, "")
	if resp, _ := do(t, "GET", base3+"/app/big", nil, ""); xc(resp) == "HIT" {
		t.Fatal("a response above max_entry_size was kept without disk_max_entry_size")
	}
}

func TestCacheDiskTierReloadRules(t *testing.T) {
	be := newCounted(t, page200("x"))
	zone := diskZone(t)
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), zone)
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	do(t, "GET", base+"/app/a", nil, "")
	waitDiskFiles(t, h, 1)

	reload := func(z model.CacheZone) error {
		next := cachedConfig(t, be.srv.URL, defaultRouteCache(), z)
		next.Sites[0].Root = cfg.Sites[0].Root
		next.Listeners = cfg.Listeners
		return h.srv.Reload(next)
	}
	// A folder that can't be used fails the reload; the server keeps answering.
	bad := zone
	bad.Path = filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(bad.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reload(bad); err == nil {
		t.Fatal("a file as the cache folder was accepted")
	}
	if resp, _ := do(t, "GET", base+"/app/a", nil, ""); xc(resp) != "HIT" {
		t.Fatalf("after a failed reload: %s", xc(resp))
	}
	// The same folder with a smaller budget is applied in place.
	small := zone
	small.DiskMaxSize = 2 << 20
	if err := reload(small); err != nil {
		t.Fatal(err)
	}
	if infos, _ := h.srv.Caches("pages"); infos[0].Disk.Max != 2<<20 || infos[0].Disk.Entries != 1 {
		t.Fatalf("%+v", infos[0].Disk)
	}
	// Taking the folder out of the configuration turns the tier off.
	if err := reload(testZone()); err != nil {
		t.Fatal(err)
	}
	if infos, _ := h.srv.Caches("pages"); infos[0].Disk.On {
		t.Fatalf("still on: %+v", infos[0].Disk)
	}
	if resp, _ := do(t, "GET", base+"/app/a", nil, ""); xc(resp) != "HIT" {
		t.Fatalf("memory copy lost: %s", xc(resp))
	}
}

// A reload that fails after one zone's folder was prepared changes nothing: no
// zone is added, no folder is switched, no writer is left running.
func TestCacheFailedReloadChangesNoZone(t *testing.T) {
	be := newCounted(t, page200("x"))
	zone := diskZone(t)
	cfg := cachedConfig(t, be.srv.URL, defaultRouteCache(), zone)
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	do(t, "GET", base+"/app/a", nil, "")
	waitDiskFiles(t, h, 1)

	moved := zone
	moved.Path = filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(moved.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	extra := model.CacheZone{Name: "extra", MaxSize: 4 << 20, MaxEntrySize: 1 << 20, Path: filepath.Join(t.TempDir(), "extra"), DiskMaxSize: 8 << 20}
	if err := os.Mkdir(extra.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	broken := model.CacheZone{Name: "zzz", MaxSize: 4 << 20, MaxEntrySize: 1 << 20, Path: filepath.Join(t.TempDir(), "file"), DiskMaxSize: 8 << 20}
	if err := os.WriteFile(broken.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	next := cachedConfig(t, be.srv.URL, defaultRouteCache(), moved)
	next.Sites[0].Root = cfg.Sites[0].Root
	next.Listeners = cfg.Listeners
	next.Caches = []model.CacheZone{moved, extra, broken} // the last one fails
	before := runtime.NumGoroutine()
	if err := h.srv.Reload(next); err == nil {
		t.Fatal("the reload with a broken zone succeeded")
	}
	infos, _ := h.srv.Caches("")
	if len(infos) != 1 || infos[0].Zone != "pages" || infos[0].Disk.Entries != 1 {
		t.Fatalf("zones after a failed reload: %+v", infos)
	}
	if resp, _ := do(t, "GET", base+"/app/a", nil, ""); xc(resp) != "HIT" {
		t.Fatalf("the old folder's entry is gone: %s", xc(resp))
	}
	// The folders that were prepared are free again.
	for _, dir := range []string{moved.Path, extra.Path} {
		s := cache.New(1<<20, 1<<16)
		if err := s.SetDisk(dir, 2<<20); err != nil {
			t.Fatalf("%s was left in use: %v", dir, err)
		}
		s.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > before+2 {
		t.Fatalf("goroutines grew from %d to %d after a failed reload", before, g)
	}
}

// A server that is made and released without starting gives its folders back.
func TestCacheReleasedServerFreesItsFolders(t *testing.T) {
	be := newCounted(t, page200("x"))
	zone := diskZone(t)
	srv, err := New(cachedConfig(t, be.srv.URL, defaultRouteCache(), zone), Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv.Release()
	s := cache.New(1<<20, 1<<16)
	if err := s.SetDisk(zone.Path, 2<<20); err != nil {
		t.Fatalf("the folder was left in use: %v", err)
	}
	s.Close()
}

// ---- revalidation and stale-while-revalidate ----

// etagBackend answers 304 to a matching If-None-Match, and otherwise sends body.
func etagBackend(t *testing.T, body *atomic.Value, seen *atomic.Value) *countedBackend {
	t.Helper()
	return newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("If-None-Match"))
		b := body.Load().(string)
		tag := fmt.Sprintf("%q", "e-"+b)
		w.Header().Set("Etag", tag)
		w.Header().Set("Cache-Control", "max-age=10")
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, b)
	})
}

func TestCacheRevalidatesWithTheBackend(t *testing.T) {
	var body, seen atomic.Value
	body.Store("v1")
	seen.Store("")
	be := etagBackend(t, &body, &seen)
	rc := defaultRouteCache()
	rc.Revalidate = model.Duration(time.Hour)
	h, base := startCached(t, be.srv.URL, rc)
	clock := newClock()
	zoneStore(h, "pages").SetClock(clock.now)

	if resp, b := do(t, "GET", base+"/app/r", nil, ""); xc(resp) != "MISS" || b != "v1" {
		t.Fatalf("first: %s %q", xc(resp), b)
	}
	clock.advance(30 * time.Second)
	resp, b := do(t, "GET", base+"/app/r", nil, "")
	if xc(resp) != "REVALIDATED" || b != "v1" || resp.StatusCode != 200 {
		t.Fatalf("expired: %d %s %q", resp.StatusCode, xc(resp), b)
	}
	if seen.Load() != `"e-v1"` {
		t.Fatalf("the backend was asked with %q", seen.Load())
	}
	if got := resp.Header.Values("Server"); len(got) != 1 || got[0] != serverHeader {
		t.Errorf("Server = %v", got)
	}
	if resp, _ := do(t, "GET", base+"/app/r", nil, ""); xc(resp) != "HIT" || be.count() != 2 {
		t.Fatalf("after: %s backend=%d", xc(resp), be.count())
	}
	// A changed page replaces the copy.
	body.Store("v2")
	clock.advance(30 * time.Second)
	if resp, b := do(t, "GET", base+"/app/r", nil, ""); xc(resp) != "MISS" || b != "v2" {
		t.Fatalf("changed: %s %q", xc(resp), b)
	}
	// A visitor with an ETag of their own gets the backend's judgement.
	clock.advance(30 * time.Second)
	resp, _ = do(t, "GET", base+"/app/r", map[string]string{"If-None-Match": `"e-v2"`}, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("a visitor's own If-None-Match: %d", resp.StatusCode)
	}
	if st := zoneStore(h, "pages").Stats(); st.Revalidated != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestCacheServesStaleWhileItRefreshes(t *testing.T) {
	var body, seen atomic.Value
	body.Store("v1")
	seen.Store("")
	gate := make(chan struct{})
	var hold atomic.Bool
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		if hold.Load() {
			select {
			case <-gate:
			case <-r.Context().Done():
			}
		}
		b := body.Load().(string)
		w.Header().Set("Cache-Control", "max-age=10")
		io.WriteString(w, b)
	})
	rc := defaultRouteCache()
	rc.StaleWhileRevalidate = model.Duration(time.Hour)
	h, base := startCached(t, be.srv.URL, rc)
	clock := newClock()
	st := zoneStore(h, "pages")
	st.SetClock(clock.now)

	do(t, "GET", base+"/app/w", nil, "")
	body.Store("v2")
	clock.advance(30 * time.Second)
	hold.Store(true)
	start := time.Now()
	resp, b := do(t, "GET", base+"/app/w", nil, "")
	if xc(resp) != "STALE" || b != "v1" || time.Since(start) > 3*time.Second {
		t.Fatalf("got %s %q after %v", xc(resp), b, time.Since(start))
	}
	close(gate)
	waitFor(t, "the refresh to be stored", func() bool {
		s := st.Stats()
		return s.Refreshes == 1 && s.Stored == 2
	})
	if resp, b := do(t, "GET", base+"/app/w", nil, ""); xc(resp) != "HIT" || b != "v2" {
		t.Fatalf("after the refresh: %s %q", xc(resp), b)
	}
}

// A refresh that fails writes its error page nowhere: the visitor has the old
// copy already, and the connection may be gone.
func TestCacheFailedRefreshChangesNothing(t *testing.T) {
	be := newCounted(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=10")
		io.WriteString(w, "v1")
	})
	rc := defaultRouteCache()
	rc.StaleWhileRevalidate = model.Duration(time.Hour)
	h, base := startCached(t, be.srv.URL, rc)
	clock := newClock()
	st := zoneStore(h, "pages")
	st.SetClock(clock.now)

	do(t, "GET", base+"/app/f", nil, "")
	clock.advance(30 * time.Second)
	be.srv.Close()
	for i := 0; i < 3; i++ {
		resp, b := do(t, "GET", base+"/app/f", nil, "")
		if xc(resp) != "STALE" || b != "v1" || resp.StatusCode != 200 {
			t.Fatalf("request %d: %d %s %q", i, resp.StatusCode, xc(resp), b)
		}
		waitFor(t, "the refresh to end", func() bool { return st.Stats().Refreshes == uint64(i+1) })
		time.Sleep(20 * time.Millisecond)
	}
	if s := st.Stats(); s.Entries != 1 {
		t.Fatalf("stats %+v", s)
	}
}

func TestCacheForPHPRevalidatesAndRefreshes(t *testing.T) {
	var cond atomic.Value
	cond.Store("")
	rc := defaultRouteCache()
	rc.Revalidate = model.Duration(time.Hour)
	rc.StaleWhileRevalidate = model.Duration(time.Hour)
	p := startCachedPHP(t, func(r *fcgitest.Req) {
		cond.Store(r.Params["HTTP_IF_NONE_MATCH"])
		if r.Params["HTTP_IF_NONE_MATCH"] == `"p1"` {
			r.Respond("Status: 304 Not Modified\r\nEtag: \"p1\"\r\nCache-Control: max-age=10", "")
			return
		}
		r.Respond("Content-Type: text/html\r\nEtag: \"p1\"\r\nCache-Control: max-age=10", "page")
	}, rc)
	clock := newClock()
	st := zoneStore(p.h, "pages")
	st.SetClock(clock.now)

	if resp, b := p.get(t, "/app.php"); xc(resp) != "MISS" || b != "page" {
		t.Fatalf("first: %s %q", xc(resp), b)
	}
	clock.advance(30 * time.Second)
	if resp, b := p.get(t, "/app.php"); xc(resp) != "STALE" || b != "page" {
		t.Fatalf("stale: %s %q", xc(resp), b)
	}
	waitFor(t, "the PHP refresh", func() bool { return st.Stats().Revalidated == 1 })
	if cond.Load() != `"p1"` {
		t.Fatalf("PHP saw If-None-Match %q", cond.Load())
	}
	if resp, _ := p.get(t, "/app.php"); xc(resp) != "HIT" {
		t.Fatalf("after: %s", xc(resp))
	}
}

func TestCacheRefreshMetrics(t *testing.T) {
	var body, seen atomic.Value
	body.Store("v1")
	seen.Store("")
	be := etagBackend(t, &body, &seen)
	rc := defaultRouteCache()
	rc.Revalidate = model.Duration(time.Hour)
	rc.StaleWhileRevalidate = model.Duration(time.Hour)
	h := start(t, withMetrics(cachedConfig(t, be.srv.URL, rc, testZone())))
	base := "http://" + h.addr("http")
	clock := newClock()
	st := zoneStore(h, "pages")
	st.SetClock(clock.now)
	do(t, "GET", base+"/app/m", nil, "")
	clock.advance(30 * time.Second)
	do(t, "GET", base+"/app/m", nil, "")
	waitFor(t, "the refresh", func() bool { return st.Stats().Revalidated == 1 })
	fams, _ := scrape(t, h, nil)
	for _, c := range []struct {
		name   string
		labels map[string]string
	}{
		{"lotus_cache_requests_total", map[string]string{"zone": "pages", "result": "updating"}},
		{"lotus_cache_revalidated_total", map[string]string{"zone": "pages"}},
		{"lotus_cache_background_refreshes_total", map[string]string{"zone": "pages", "result": "started"}},
	} {
		if v, ok := fams.value(t, c.name, c.labels); !ok || v != 1 {
			t.Errorf("%s%v = %v (found %v), want 1", c.name, c.labels, v, ok)
		}
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
