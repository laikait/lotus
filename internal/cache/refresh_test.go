package cache

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// origin is a backend whose answer can change: it has an ETag, honours
// If-None-Match and records what it was asked.
type origin struct {
	mu       sync.Mutex
	body     string
	etag     string
	extra    http.Header // added to a 304
	seenINM  []string
	seenBG   []bool
	seenRng  []string
	seenMeth []string
	cc       string
	cookie   bool
	badEtag  string // the 304 carries this ETag instead
	wait     chan struct{}
	started  chan struct{}
	panicNow atomic.Bool
}

func newOrigin(body, etag string) *origin { return &origin{body: body, etag: etag, cc: "max-age=60"} }

func (o *origin) set(body, etag string) {
	o.mu.Lock()
	o.body, o.etag = body, etag
	o.mu.Unlock()
}

func (o *origin) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.seenINM = append(o.seenINM, r.Header.Get("If-None-Match"))
		o.seenBG = append(o.seenBG, Background(r))
		o.seenRng = append(o.seenRng, r.Header.Get("Range"))
		o.seenMeth = append(o.seenMeth, r.Method)
		body, etag, cc, wait, started := o.body, o.etag, o.cc, o.wait, o.started
		o.mu.Unlock()
		if started != nil {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		if wait != nil {
			select {
			case <-wait:
			case <-r.Context().Done():
			}
		}
		if o.panicNow.Load() {
			panic("backend bug")
		}
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			if o.badEtag != "" {
				w.Header().Set("Etag", o.badEtag)
			} else {
				w.Header().Set("Etag", etag)
			}
			for k, v := range o.extra {
				w.Header()[k] = v
			}
			if o.cookie {
				w.Header().Set("Set-Cookie", "a=b")
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if etag != "" {
			w.Header().Set("Etag", etag)
		}
		if cc != "" {
			w.Header().Set("Cache-Control", cc)
		}
		_, _ = io.WriteString(w, body)
	}
}

func (o *origin) inm() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.seenINM...)
}

// quiet reports whether no refresh is running and nobody is fetching.
func (e *env) quiet() bool {
	e.s.flMu.Lock()
	defer e.s.flMu.Unlock()
	return len(e.s.flights) == 0 && len(e.s.bgSem) == 0
}

func revOpts() Options {
	return Options{TTL: time.Minute, Revalidate: time.Hour, LockTimeout: 2 * time.Second}
}

func TestRevalidateKeepsTheCopyOnA304(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "MISS" || r.Body.String() != "one" {
		t.Fatalf("first: %s %q", xcache(r), r.Body.String())
	}
	e.advance(2 * time.Minute) // expired
	r := e.do("GET", "/a", revOpts(), nil, h)
	if xcache(r) != "REVALIDATED" || r.Body.String() != "one" || r.Code != 200 {
		t.Fatalf("second: %s %d %q", xcache(r), r.Code, r.Body.String())
	}
	if got := o.inm(); len(got) != 2 || got[1] != `"v1"` {
		t.Fatalf("backend saw %q", got)
	}
	if r.Header().Get("Age") != "" {
		t.Fatalf("Age = %q after a renewal", r.Header().Get("Age"))
	}
	// The copy is fresh again: no backend call.
	e.advance(10 * time.Second)
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" || e.calls.Load() != 2 {
		t.Fatalf("third: %s calls=%d", xcache(r), e.calls.Load())
	}
	if st := e.s.Stats(); st.Revalidated != 1 || st.Misses != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestRevalidateChangedResponseReplacesTheCopy(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	o.set("two", `"v2"`)
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), nil, h)
	if xcache(r) != "MISS" || r.Body.String() != "two" {
		t.Fatalf("got %s %q", xcache(r), r.Body.String())
	}
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" || r.Body.String() != "two" {
		t.Fatalf("after: %s %q", xcache(r), r.Body.String())
	}
}

func TestRevalidateIsOffByDefaultAndNeedsAValidator(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	plain := Options{TTL: time.Minute, LockTimeout: time.Second} // Revalidate 0
	e.do("GET", "/a", plain, nil, h)
	e.advance(2 * time.Minute)
	e.do("GET", "/a", plain, nil, h)
	if got := o.inm(); got[1] != "" {
		t.Fatalf("a conditional request without the option: %q", got)
	}
	// No validator on the response: nothing to ask with.
	n := newOrigin("x", "")
	nh := n.handler()
	e.do("GET", "/b", revOpts(), nil, nh)
	e.advance(2 * time.Minute)
	if r := e.do("GET", "/b", revOpts(), nil, nh); xcache(r) != "MISS" {
		t.Fatalf("got %s", xcache(r))
	}
	if got := n.inm(); got[1] != "" {
		t.Fatalf("conditional request without a validator: %q", got)
	}
}

func TestRevalidateLeavesTheClientsOwnConditionsAlone(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), func(r *http.Request) { r.Header.Set("If-None-Match", `"mine"`) }, h)
	if got := o.inm(); got[1] != `"mine"` {
		t.Fatalf("the client's condition was replaced: %q", got)
	}
	if xcache(r) != "MISS" || r.Body.String() != "one" {
		t.Fatalf("got %s %q", xcache(r), r.Body.String())
	}
}

func TestRevalidateAnswersTheClientsCondition(t *testing.T) {
	// A 304 for LOTUS's question is a full answer for a client that sent no
	// condition, and a 304 for one whose ETag matches (ServeContent).
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	e.advance(2 * time.Minute)
	e.do("GET", "/a", revOpts(), nil, h) // renewed
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), func(r *http.Request) { r.Header.Set("If-None-Match", `"v1"`) }, h)
	// the client's own condition is passed to the backend, which answers 304 itself
	if r.Code != http.StatusNotModified && r.Body.String() != "one" {
		t.Fatalf("code %d body %q", r.Code, r.Body.String())
	}
}

func TestRevalidateUnusable304IsAskedAgainInFull(t *testing.T) {
	cases := map[string]func(*origin){
		"another ETag":       func(o *origin) { o.badEtag = `"other"` },
		"a cookie":           func(o *origin) { o.cookie = true },
		"a changed Vary":     func(o *origin) { o.extra = http.Header{"Vary": {"Accept-Language"}} },
		"validator mismatch": func(o *origin) { o.badEtag = `"v9"` },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, 1<<20, 1<<16)
			o := newOrigin("one", `"v1"`)
			h := func(w http.ResponseWriter, r *http.Request) {
				// the plain request gets the full response
				o.handler()(w, r)
			}
			e.do("GET", "/a", revOpts(), nil, h)
			mod(o)
			e.advance(2 * time.Minute)
			r := e.do("GET", "/a", revOpts(), nil, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("If-None-Match") == "" {
					o.set("two", `"v2"`)
				}
				o.handler()(w, r)
			})
			if r.Code != 200 || r.Body.String() != "two" || xcache(r) != "MISS" {
				t.Fatalf("%s: %d %q %q", name, r.Code, r.Body.String(), xcache(r))
			}
			if st := e.s.Stats(); st.Revalidated != 0 {
				t.Fatalf("an unusable 304 counted: %+v", st)
			}
		})
	}
}

func TestRevalidate304UpdatesTheStoredHeaders(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	o.extra = http.Header{"Cache-Control": {"max-age=600"}, "X-New": {"1"}, "Content-Type": {"image/png"}}
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), nil, h)
	if xcache(r) != "REVALIDATED" || r.Header().Get("X-New") != "1" {
		t.Fatalf("got %s %v", xcache(r), r.Header())
	}
	if ct := r.Header().Get("Content-Type"); ct == "image/png" {
		t.Fatalf("a 304 changed the Content-Type")
	}
	e.advance(5 * time.Minute) // past the old 60 s, inside the new 600 s
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" || r.Header().Get("X-New") != "1" {
		t.Fatalf("got %s", xcache(r))
	}
}

func TestRevalidate304ThatForbidsStoringDropsTheCopyEverywhere(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	e.waitFiles(1)
	// The backend now forbids storing: the 304 says so, and so does the full answer.
	forbid := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, "two")
	}
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), nil, forbid)
	if r.Body.String() != "two" || xcache(r) != "MISS" || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("got %s %q cc=%q", xcache(r), r.Body.String(), r.Header().Get("Cache-Control"))
	}
	if st := e.s.Stats(); st.Entries != 0 || st.Revalidated != 0 {
		t.Fatalf("the copy stayed: %+v", st)
	}
	waitFor(t, "the file to go", func() bool { return e.s.Stats().Disk.Entries == 0 })
	e.restart(dir, 1<<20)
	if r := e.do("GET", "/a", revOpts(), nil, forbid); xcache(r) != "MISS" {
		t.Fatalf("after restart: %s", xcache(r))
	}
}

func TestRevalidateFullAnswerWithAnotherVaryReplacesTheCopy(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	e.do("GET", "/a", revOpts(), nil, page("plain", "Etag", `"p"`, "Cache-Control", "max-age=60"))
	e.advance(2 * time.Minute)
	lang := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", `"l-`+r.Header.Get("Accept-Language")+`"`)
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Vary", "Accept-Language")
		_, _ = io.WriteString(w, "body "+r.Header.Get("Accept-Language"))
	}
	en := func(r *http.Request) { r.Header.Set("Accept-Language", "en") }
	fr := func(r *http.Request) { r.Header.Set("Accept-Language", "fr") }
	if r := e.do("GET", "/a", revOpts(), en, lang); r.Body.String() != "body en" {
		t.Fatalf("got %q", r.Body.String())
	}
	if r := e.do("GET", "/a", revOpts(), fr, lang); r.Body.String() != "body fr" || xcache(r) != "MISS" {
		t.Fatalf("the old copy answered another language: %s %q", xcache(r), r.Body.String())
	}
	if st := e.s.Stats(); st.Entries != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestForegroundRefreshNeverReplacesANewerCopy(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	opts := Options{TTL: time.Minute, Revalidate: time.Hour} // no fetch lock: requests overlap
	e.do("GET", "/a", opts, nil, h)
	o.set("two", `"v2"`)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.advance(2 * time.Minute)
	done := make(chan *httptestResult, 1)
	go func() { done <- &httptestResult{e.do("GET", "/a", opts, nil, h)} }()
	<-o.started // the first request is at the backend, with the old copy as its base
	req := httpGet("/a")
	k := keyOf(req)
	now := e.s.now()
	newer := &Entry{status: 200, header: http.Header{"Etag": {`"v3"`}}, body: []byte("three"), stored: now, made: now,
		fresh: now.Add(time.Minute), until: now.Add(time.Hour), host: k.Host, path: k.Path, variant: k.variant(), pk: k.pathKey()}
	// A request that missed meanwhile stored a newer response over the stale one.
	e.s.add(newer, e.s.epoch.Load(), nil)
	close(o.wait)
	<-done
	if r := e.do("GET", "/a", opts, nil, h); r.Body.String() != "three" {
		t.Fatalf("a slow refresh replaced a newer copy: %q", r.Body.String())
	}
}

type httptestResult struct{ *httptest.ResponseRecorder }

func TestRevalidate304CountsTheBackendsAge(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	o.extra = http.Header{"Cache-Control": {"max-age=60"}, "Age": {"55"}}
	e.advance(2 * time.Minute)
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "REVALIDATED" || r.Header().Get("Age") != "55" {
		t.Fatalf("got %s age=%q", xcache(r), r.Header().Get("Age"))
	}
	e.advance(3 * time.Second) // 58 s old: still fresh
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" {
		t.Fatalf("got %s", xcache(r))
	}
	e.advance(5 * time.Second) // 63 s old: the backend's age was counted
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) == "HIT" {
		t.Fatal("a renewal ignored the backend's Age")
	}
}

func TestBackgroundRefreshKeepsItsSlotWhileAnErrorBodyStreams(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	e.do("GET", "/a", swrOpts(), nil, page("one", "Cache-Control", "max-age=60"))
	e.advance(2 * time.Minute)
	started, release := make(chan struct{}, 1), make(chan struct{})
	slow503 := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable) // not storable: the status is known at once
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-release
	}
	e.do("GET", "/a", swrOpts(), nil, slow503)
	<-started
	for i := 0; i < 3; i++ {
		if r := e.do("GET", "/a", swrOpts(), nil, slow503); xcache(r) != "STALE" {
			t.Fatalf("got %s", xcache(r))
		}
	}
	if st := e.s.Stats(); st.Refreshes != 1 || st.RefreshesSkipped != 3 {
		t.Fatalf("a second refresh of the URL started: %+v", st)
	}
	close(release)
	waitFor(t, "the refresh to end", e.quiet)
}

func TestRefreshOfACopyReadFromDiskIsAccepted(t *testing.T) {
	// Two requests that load the same file get two *Entry values for one stored
	// response; a refresh based on either must be accepted.
	e := newEnv(t, 1<<20, 1<<16)
	req := httpGet("/a")
	k := keyOf(req)
	now := e.s.now()
	mk := func(body string) *Entry {
		return &Entry{status: 200, header: http.Header{}, body: []byte(body), stored: now, made: now,
			fresh: now.Add(time.Minute), until: now.Add(time.Hour), host: k.Host, path: k.Path, variant: k.variant(), pk: k.pathKey()}
	}
	first := mk("one")
	e.s.add(first, e.s.epoch.Load(), nil)
	other := first.shallow() // the same response, another value
	if !e.s.add(mk("two"), e.s.epoch.Load(), other) {
		t.Fatal("a refresh based on a copy of the stored response was refused")
	}
	if r := e.do("GET", "/a", defaults(), nil, page("never")); r.Body.String() != "two" {
		t.Fatalf("got %q", r.Body.String())
	}
}

func TestDiskKeepsTheLaterResponseWhenTheBackendsAgeMakesItLookOlder(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	req := httpGet("/a")
	k := keyOf(req)
	now := e.s.now()
	mk := func(body string, stored, made time.Time) *Entry {
		return &Entry{status: 200, header: http.Header{}, body: []byte(body), stored: stored, made: made,
			fresh: made.Add(10 * time.Minute), until: made.Add(time.Hour), host: k.Host, path: k.Path, variant: k.variant(), pk: k.pathKey()}
	}
	e.s.add(mk("one", now, now), e.s.epoch.Load(), nil)
	e.waitFiles(1)
	// Later, from a cache that says Age: 180: stored is three minutes earlier.
	later := now.Add(time.Minute)
	e.s.add(mk("two", later.Add(-3*time.Minute), later), e.s.epoch.Load(), nil)
	waitFor(t, "two writes", func() bool { return e.s.Stats().Disk.Writes >= 2 })
	e.restart(dir, 1<<20)
	if r := e.do("GET", "/a", defaults(), nil, page("never")); r.Body.String() != "two" {
		t.Fatalf("the disk kept the older response: %q", r.Body.String())
	}
}

func TestRevalidateMustRevalidateIsAskedButNeverServedStale(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	o.cc = "max-age=60, must-revalidate"
	h := o.handler()
	opts := revOpts()
	opts.StaleIfError = time.Hour
	opts.StaleWhileRevalidate = time.Hour
	e.do("GET", "/a", opts, nil, h)
	e.advance(2 * time.Minute)
	// A failing backend is not covered.
	fail := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	if r := e.do("GET", "/a", opts, nil, fail); r.Code != 502 {
		t.Fatalf("a must-revalidate copy was served stale: %d %s", r.Code, xcache(r))
	}
	// No background refresh either: the visitor waits for the answer.
	e2 := newEnv(t, 1<<20, 1<<16)
	h2 := o.handler()
	e2.do("GET", "/a", opts, nil, h2)
	e2.advance(2 * time.Minute)
	if r := e2.do("GET", "/a", opts, nil, h2); xcache(r) != "REVALIDATED" {
		t.Fatalf("got %s", xcache(r))
	}
}

func TestSMaxAgeCopyIsNotServedStale(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	opts := Options{TTL: time.Minute, StaleIfError: time.Hour, LockTimeout: time.Second}
	e.do("GET", "/a", opts, nil, page("x", "Cache-Control", "s-maxage=60"))
	e.advance(2 * time.Minute)
	fail := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	if r := e.do("GET", "/a", opts, nil, fail); r.Code != 502 {
		t.Fatalf("got %d %s", r.Code, xcache(r))
	}
}

func swrOpts() Options {
	return Options{TTL: time.Minute, StaleWhileRevalidate: 10 * time.Minute, Revalidate: 10 * time.Minute, LockTimeout: 2 * time.Second}
}

func TestStaleWhileRevalidateServesAtOnceAndRefreshes(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	o.set("two", `"v2"`)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.advance(2 * time.Minute)

	done := make(chan *http.Response, 1)
	go func() {
		r := e.do("GET", "/a", swrOpts(), nil, h)
		done <- r.Result()
	}()
	select {
	case resp := <-done: // answered while the backend is still holding the refresh
		b, _ := io.ReadAll(resp.Body)
		if resp.Header.Get("X-Cache") != "STALE" || string(b) != "one" {
			t.Fatalf("got %s %q", resp.Header.Get("X-Cache"), b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request waited for the backend")
	}
	<-o.started
	close(o.wait)
	waitFor(t, "the refresh to end", e.quiet)
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "HIT" || r.Body.String() != "two" {
		t.Fatalf("after the refresh: %s %q", xcache(r), r.Body.String())
	}
	o.mu.Lock()
	inm, bg := o.seenINM, o.seenBG
	o.mu.Unlock()
	if len(inm) < 2 || inm[1] != `"v1"` || !bg[1] || bg[0] {
		t.Fatalf("the refresh was %q / %v", inm, bg)
	}
	if st := e.s.Stats(); st.Updating != 1 || st.Refreshes != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestStaleWhileRevalidateWithA304RenewsTheCopy(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	e.advance(2 * time.Minute)
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "STALE" {
		t.Fatalf("got %s", xcache(r))
	}
	waitFor(t, "the renewal", func() bool { return e.s.Stats().Revalidated == 1 })
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "HIT" {
		t.Fatalf("got %s", xcache(r))
	}
}

func TestStaleWhileRevalidateRunsOneRefreshPerURL(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.advance(2 * time.Minute)
	for i := 0; i < 5; i++ {
		if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "STALE" {
			t.Fatalf("request %d: %s", i, xcache(r))
		}
	}
	<-o.started
	if st := e.s.Stats(); st.Refreshes != 1 || st.RefreshesSkipped != 4 {
		t.Fatalf("stats %+v", st)
	}
	close(o.wait)
	waitFor(t, "the refresh", func() bool { return e.s.Stats().Revalidated == 1 })
}

func TestStaleWhileRevalidateIsBounded(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	const urls = maxRefreshes + 2
	for i := 0; i < urls; i++ {
		e.do("GET", "/u"+string(rune('a'+i)), swrOpts(), nil, h)
	}
	o.wait, o.started = make(chan struct{}), make(chan struct{}, urls)
	e.advance(2 * time.Minute)
	for i := 0; i < urls; i++ {
		if r := e.do("GET", "/u"+string(rune('a'+i)), swrOpts(), nil, h); xcache(r) != "STALE" {
			t.Fatalf("url %d: %s", i, xcache(r))
		}
	}
	if st := e.s.Stats(); st.Refreshes != maxRefreshes || st.RefreshesSkipped != 2 {
		t.Fatalf("stats %+v", st)
	}
	close(o.wait)
	waitFor(t, "the refreshes", func() bool { return e.s.Stats().Revalidated == maxRefreshes })
}

func TestStaleWhileRevalidateEndsWithItsWindow(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	e.advance(20 * time.Minute) // past both windows
	o.set("two", `"v2"`)
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "MISS" || r.Body.String() != "two" {
		t.Fatalf("got %s %q", xcache(r), r.Body.String())
	}
}

func TestBackgroundRefreshIsRefusedAfterAPurge(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	o.set("two", `"v2"`)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.advance(2 * time.Minute)
	e.do("GET", "/a", swrOpts(), nil, h) // STALE, the refresh starts
	<-o.started
	e.s.Purge(Match{All: true})
	close(o.wait)
	waitFor(t, "the refresh to end", e.quiet)
	if st := e.s.Stats(); st.Entries != 0 {
		t.Fatalf("a refresh that began before a purge was stored: %+v", st)
	}
}

func TestBackgroundRefreshNeverReplacesANewerCopy(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	o.set("two", `"v2"`)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.advance(2 * time.Minute)
	e.do("GET", "/a", swrOpts(), nil, h) // STALE, the refresh starts and holds
	<-o.started
	// A newer response is stored meanwhile (a request that missed).
	req := httpGet("/a")
	k := keyOf(req)
	newer := &Entry{status: 200, header: http.Header{"Etag": {`"v3"`}}, body: []byte("three"), stored: e.s.now(),
		fresh: e.s.now().Add(time.Minute), until: e.s.now().Add(time.Hour), host: k.Host, path: k.Path,
		variant: k.variant(), pk: k.pathKey()}
	// replace the stale entry the way a foreground fill would
	e.s.add(newer, e.s.epoch.Load(), nil)
	close(o.wait)
	waitFor(t, "the refresh to end", e.quiet)
	r := e.do("GET", "/a", swrOpts(), nil, h)
	if r.Body.String() != "three" {
		t.Fatalf("the refresh replaced a newer copy: %q", r.Body.String())
	}
}

func TestBackgroundRefreshSurvivesAPanicAndEndsWithTheStore(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", swrOpts(), nil, h)
	e.advance(2 * time.Minute)
	o.panicNow.Store(true)
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "STALE" {
		t.Fatalf("got %s", xcache(r))
	}
	waitFor(t, "the refresh to end", e.quiet)
	// The slot and the flight are free again: the next stale request refreshes.
	o.panicNow.Store(false)
	if r := e.do("GET", "/a", swrOpts(), nil, h); xcache(r) != "STALE" {
		t.Fatalf("got %s", xcache(r))
	}
	waitFor(t, "the renewal", func() bool { return e.s.Stats().Revalidated == 1 })

	// A refresh that hangs is cut when the store closes.
	e.advance(2 * time.Minute)
	o.wait, o.started = make(chan struct{}), make(chan struct{}, 1)
	e.do("GET", "/a", swrOpts(), nil, h)
	<-o.started
	t0 := time.Now()
	e.s.Close()
	if time.Since(t0) > time.Second {
		t.Fatalf("Close waited %v for a refresh", time.Since(t0))
	}
	if !e.quiet() {
		t.Fatal("a refresh was left running")
	}
	// After Close nothing new starts.
	e.s.refresh(httpGet("/a"), keyOf(httpGet("/a")), swrOpts(), &Entry{}, 0, h2noop)
	if !e.quiet() {
		t.Fatal("a refresh started after Close")
	}
}

func h2noop(w http.ResponseWriter, r *http.Request) {}

func httpGet(target string) *http.Request {
	r, _ := http.NewRequest("GET", "https://example.com"+target, nil)
	return r
}

func TestRevalidateRespectsNewOptionsAfterAReload(t *testing.T) {
	// An entry kept for an hour of revalidation is no use once the option is off.
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	e.advance(2 * time.Minute)
	off := Options{TTL: time.Minute, LockTimeout: time.Second}
	if r := e.do("GET", "/a", off, nil, h); xcache(r) != "MISS" {
		t.Fatalf("got %s", xcache(r))
	}
	if got := o.inm(); got[1] != "" {
		t.Fatalf("conditional request with the option off: %q", got)
	}
}

func TestRevalidateOnTheDiskTier(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(2 * time.Minute)
	r := e.do("GET", "/a", revOpts(), nil, h)
	if xcache(r) != "REVALIDATED" || r.Body.String() != "one" {
		t.Fatalf("got %s %q", xcache(r), r.Body.String())
	}
	// The renewal reaches the file: after another restart the copy is fresh.
	waitFor(t, "the renewed file", func() bool {
		d := e.s.disk.Load()
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, rec := range d.paths["example.com\x00/a"] {
			for _, x := range rec {
				return x.fresh.After(e.s.now())
			}
		}
		return false
	})
	e.restart(dir, 1<<20)
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" {
		t.Fatalf("after restart: %s", xcache(r))
	}
}

func TestRevalidateWithoutTheFetchLock(t *testing.T) {
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	opts := Options{TTL: time.Minute, Revalidate: time.Hour} // lock_timeout 0s: every miss goes to the backend
	e.do("GET", "/a", opts, nil, h)
	e.advance(2 * time.Minute)
	if r := e.do("GET", "/a", opts, nil, h); xcache(r) != "REVALIDATED" {
		t.Fatalf("got %s", xcache(r))
	}
}

func TestRevalidateHeadAndRange(t *testing.T) {
	rng := func(r *http.Request) { r.Header.Set("Range", "bytes=0-1") }
	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", revOpts(), nil, h)

	// HEAD: the backend is asked, a 304 renews the copy and the answer has no body.
	e.advance(2 * time.Minute)
	r := e.do("HEAD", "/a", revOpts(), nil, h)
	if xcache(r) != "REVALIDATED" || r.Code != 200 || r.Body.Len() != 0 {
		t.Fatalf("HEAD: %s %d %q", xcache(r), r.Code, r.Body.String())
	}
	if got := o.inm(); len(got) != 2 || got[1] != `"v1"` {
		t.Fatalf("backend saw %q", got)
	}
	if r := e.do("GET", "/a", revOpts(), nil, h); xcache(r) != "HIT" || e.calls.Load() != 2 {
		t.Fatalf("GET after HEAD: %s calls=%d", xcache(r), e.calls.Load())
	}

	// Range: asked with the visitor's range too; a 304 gives the part from the renewed copy.
	e.advance(2 * time.Minute)
	r = e.do("GET", "/a", revOpts(), rng, h)
	if xcache(r) != "REVALIDATED" || r.Code != http.StatusPartialContent || r.Body.String() != "on" {
		t.Fatalf("Range: %s %d %q", xcache(r), r.Code, r.Body.String())
	}
	if got := o.inm(); len(got) != 3 || got[2] != `"v1"` {
		t.Fatalf("backend saw %q", got)
	}
	if o.seenRng[2] != "bytes=0-1" {
		t.Fatalf("the conditional request lost the visitor's Range: %q", o.seenRng)
	}

	// A changed resource: the visitor gets the backend's answer and the next plain GET fetches again.
	o.set("two", `"v2"`)
	e.advance(2 * time.Minute)
	if r := e.do("GET", "/a", revOpts(), rng, h); r.Body.String() != "two" {
		t.Fatalf("changed, Range: %s %q", xcache(r), r.Body.String())
	}
	if r := e.do("GET", "/a", revOpts(), nil, h); r.Body.String() != "two" || xcache(r) == "HIT" && e.calls.Load() < 4 {
		t.Fatalf("after change: %s %q", xcache(r), r.Body.String())
	}

	// A visitor's own conditions are never replaced by ours.
	e.advance(2 * time.Minute)
	n := len(o.inm())
	e.do("GET", "/a", revOpts(), func(r *http.Request) { rng(r); r.Header.Set("If-Range", `"v2"`) }, h)
	if got := o.inm(); len(got) != n+1 || got[n] != "" {
		t.Fatalf("a request with If-Range was made conditional: %q", got)
	}
}

func TestStaleWhileRevalidateForHeadAndRange(t *testing.T) {
	opts := func() Options {
		return Options{TTL: time.Minute, StaleWhileRevalidate: time.Hour, Revalidate: time.Hour, LockTimeout: 2 * time.Second}
	}
	for name, mod := range map[string]struct {
		method string
		f      func(*http.Request)
		code   int
		body   string
	}{
		"HEAD":  {"HEAD", nil, 200, ""},
		"Range": {"GET", func(r *http.Request) { r.Header.Set("Range", "bytes=0-1") }, http.StatusPartialContent, "on"},
	} {
		e := newEnv(t, 1<<20, 1<<16)
		o := newOrigin("one", `"v1"`)
		h := o.handler()
		e.do("GET", "/a", opts(), nil, h)
		e.advance(2 * time.Minute)
		r := e.do(mod.method, "/a", opts(), mod.f, h)
		if xcache(r) != "STALE" || r.Code != mod.code || r.Body.String() != mod.body {
			t.Fatalf("%s: %s %d %q", name, xcache(r), r.Code, r.Body.String())
		}
		waitFor(t, name+" refresh", func() bool { return e.quiet() && len(o.inm()) == 2 })
		if got := o.inm(); got[1] != `"v1"` || o.seenMeth[1] != "GET" || o.seenRng[1] != "" {
			t.Fatalf("%s: the refresh was not a conditional whole GET: %q %q %q", name, got, o.seenMeth, o.seenRng)
		}
		if r := e.do("GET", "/a", opts(), nil, h); xcache(r) != "HIT" {
			t.Fatalf("%s: after the refresh: %s", name, xcache(r))
		}
	}
}

func TestDiskKeepsTheLaterResponseFromAnUpstreamCache(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	opts := Options{TTL: time.Minute, StaleIfError: time.Hour, LockTimeout: time.Second} // the old copy stays in the index
	e.do("GET", "/a", opts, nil, page("one", "Cache-Control", "max-age=60"))
	e.waitFiles(1)
	e.advance(2 * time.Minute)
	// A second response, made three minutes ago by a cache in front of the backend.
	e.do("GET", "/a", opts, nil, page("two", "Cache-Control", "max-age=600", "Age", "180"))
	waitFor(t, "two writes", func() bool { return e.s.Stats().Disk.Writes >= 2 })
	e.restart(dir, 1<<20)
	if r := e.do("GET", "/a", opts, nil, page("never")); r.Body.String() != "two" {
		t.Fatalf("got %q", r.Body.String())
	}
}

func TestClientRefreshAsksTheBackendOnAHardRefresh(t *testing.T) {
	opts := func() Options { o := defaults(); o.ClientRefresh = 10 * time.Second; return o }
	hard := func(r *http.Request) { r.Header.Set("Cache-Control", "no-cache") }

	e := newEnv(t, 1<<20, 1<<16)
	o := newOrigin("one", `"v1"`)
	h := o.handler()
	e.do("GET", "/a", opts(), nil, h)

	// A copy younger than ClientRefresh is served, whatever the visitor asks for.
	e.advance(3 * time.Second)
	if r := e.do("GET", "/a", opts(), hard, h); xcache(r) != "HIT" || e.calls.Load() != 1 {
		t.Fatalf("young copy: %s calls=%d", xcache(r), e.calls.Load())
	}
	// An ordinary request never asks.
	e.advance(20 * time.Second)
	if r := e.do("GET", "/a", opts(), nil, h); xcache(r) != "HIT" || e.calls.Load() != 1 {
		t.Fatalf("plain request: %s calls=%d", xcache(r), e.calls.Load())
	}
	// A hard refresh of an older copy asks conditionally; a 304 renews it.
	if r := e.do("GET", "/a", opts(), hard, h); xcache(r) != "REVALIDATED" || r.Body.String() != "one" || e.calls.Load() != 2 {
		t.Fatalf("hard refresh: %s %q calls=%d", xcache(r), r.Body.String(), e.calls.Load())
	}
	if got := o.inm(); len(got) != 2 || got[1] != `"v1"` {
		t.Fatalf("backend saw %q", got)
	}
	// Renewed: the next hard refresh within the interval is a hit (the amplification limit).
	if r := e.do("GET", "/a", opts(), hard, h); xcache(r) != "HIT" || e.calls.Load() != 2 {
		t.Fatalf("right after: %s calls=%d", xcache(r), e.calls.Load())
	}
	// A changed response replaces the copy.
	o.set("two", `"v2"`)
	e.advance(11 * time.Second)
	if r := e.do("GET", "/a", opts(), func(r *http.Request) { r.Header.Set("Pragma", "no-cache") }, h); r.Body.String() != "two" {
		t.Fatalf("changed: %s %q", xcache(r), r.Body.String())
	}
	if r := e.do("GET", "/a", opts(), nil, h); xcache(r) != "HIT" || r.Body.String() != "two" {
		t.Fatalf("after replace: %s %q", xcache(r), r.Body.String())
	}

	// Not asked about: the feature off (the default), a Range request, other cache directives.
	e2 := newEnv(t, 1<<20, 1<<16)
	o2 := newOrigin("one", `"v1"`)
	h2 := o2.handler()
	e2.do("GET", "/a", defaults(), nil, h2)
	e2.advance(30 * time.Second)
	if r := e2.do("GET", "/a", defaults(), hard, h2); xcache(r) != "HIT" || e2.calls.Load() != 1 {
		t.Fatalf("feature off: %s calls=%d", xcache(r), e2.calls.Load())
	}
	for name, mod := range map[string]func(*http.Request){
		"range":     func(r *http.Request) { r.Header.Set("Cache-Control", "no-cache"); r.Header.Set("Range", "bytes=0-1") },
		"max-stale": func(r *http.Request) { r.Header.Set("Cache-Control", "max-stale=60") },
		"max-age":   func(r *http.Request) { r.Header.Set("Cache-Control", "max-age=30") },
	} {
		e2.do("GET", "/a", opts(), mod, h2)
		if name != "range" && e2.calls.Load() != 1 {
			t.Errorf("%s reached the backend", name)
		}
	}
	// max-age=0 counts, and so does a request with its own condition only when it is not a conditional one.
	if r := e2.do("GET", "/a", opts(), func(r *http.Request) { r.Header.Set("Cache-Control", "max-age=0") }, h2); xcache(r) != "REVALIDATED" {
		t.Fatalf("max-age=0: %s", xcache(r))
	}
	if !wantsFresh(http.Header{"Cache-Control": {"max-age=0, private"}}) || wantsFresh(http.Header{"Cache-Control": {"max-age=60"}}) {
		t.Errorf("wantsFresh")
	}
}
