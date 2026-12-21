package cache

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Header names of the cache.
const statusHeader = "X-Cache"

// Serve answers a request from the cache when it can, and otherwise calls fetch
// (the proxy or the PHP script) with a writer that sees the response, passes it
// to w and keeps a copy when the rules allow.
//
// fetch must write to the writer it is given, and must use the request it is
// given (not the one passed to Serve): it may be a copy with conditional
// headers, or a copy for a refresh that outlives the client's request. It may
// write nothing at all (a failure that goes to an error page instead); then
// nothing is kept. Output that is not part of the response (an error page for a
// refresh that failed) must go to the given writer too when Background(r) is
// true.
func (s *Store) Serve(w http.ResponseWriter, r *http.Request, k Key, o Options, fetch Fetch) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		// What a client changes makes the stored reads of that URL stale
		// (RFC 9111 section 4.4), if the change went through.
		sw := &statusWriter{ResponseWriter: w}
		fetch(sw, r)
		if code := sw.code(); code >= 200 && code < 400 {
			s.Invalidate(k)
		}
		return
	default:
		fetch(w, r)
		return
	}

	if skip(r, o) {
		s.bypass.Add(1)
		s.run(w, r, k, o, "BYPASS", s.epoch.Load(), nil, nil, nil, nil, false, fetch)
		return
	}
	began := s.epoch.Load() // before the lookup: a purge after it must stop what is stored from it
	now := s.now()
	e, st := s.find(k, r.Header, now)
	if e != nil && e.bigRec != nil {
		// Kept on disk only, never revalidated or served stale: it is a hit while fresh, else a miss.
		hard := o.ClientRefresh > 0 && r.Method == http.MethodGet && r.Header.Get("Range") == "" &&
			now.Sub(e.made) >= o.ClientRefresh && wantsFresh(r.Header)
		if st == Fresh && !hard && s.sendBig(w, r, e, "HIT") {
			s.hit.Add(1)
			return
		}
		e, st = nil, Miss
	}
	var old, stale, cond *Entry
	if st == Fresh && o.ClientRefresh > 0 && r.Method == http.MethodGet && r.Header.Get("Range") == "" &&
		now.Sub(e.made) >= o.ClientRefresh && wantsFresh(r.Header) {
		// A hard refresh: ask the backend, conditionally when we can. Visitors who arrive meanwhile wait for
		// the same answer (the flight below) and a copy younger than ClientRefresh is not asked about again.
		old = e
		if hasValidator(e.header) && !clientConditional(r.Header) {
			cond = e
		}
	} else if st == Fresh {
		s.hit.Add(1)
		s.send(w, r, e, "HIT")
		return
	}
	if st == Stale {
		old = e
		u := staleUses(e, r, o, now)
		if u.updating {
			// Answer at once with the old copy and refresh it in the background.
			s.updating.Add(1)
			s.send(w, r, e, "STALE")
			s.refresh(r, k, o, e, began, fetch)
			return
		}
		if u.onError {
			stale = e
		}
		if u.validate {
			cond = e
		}
	}

	// Only whole responses to plain GETs are worth storing: a HEAD has no body
	// and a Range request gets a part.
	if r.Method != http.MethodGet || r.Header.Get("Range") != "" {
		s.miss.Add(1)
		s.run(w, r, k, o, "MISS", began, old, stale, cond, nil, false, fetch)
		return
	}
	if o.LockTimeout <= 0 {
		s.miss.Add(1)
		s.run(w, r, k, o, "MISS", began, old, stale, cond, nil, true, fetch)
		return
	}

	fl, leader := s.joinFlight(k)
	if !leader {
		// Somebody is fetching this already: wait for the result instead of
		// asking the backend again.
		timer := time.NewTimer(o.LockTimeout)
		select {
		case <-fl.done:
			timer.Stop()
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			w.WriteHeader(499) // the client is gone
			return
		}
		now = s.now()
		e, st = s.find(k, r.Header, now)
		if e != nil && e.bigRec != nil {
			if st == Fresh && s.sendBig(w, r, e, "HIT") {
				s.hit.Add(1)
				return
			}
			e, st = nil, Miss
		}
		var stale *Entry
		if st == Stale && staleUses(e, r, o, now).onError {
			stale = e
		}
		switch {
		case st == Fresh:
			s.hit.Add(1)
			s.send(w, r, e, "HIT")
			return
		case stale != nil && fl.failed.Load():
			s.stale.Add(1)
			s.send(w, r, e, "STALE")
			return
		}
		s.miss.Add(1)
		s.run(w, r, k, o, "MISS", s.epoch.Load(), nil, stale, nil, nil, false, fetch) // not stored: the leader had its chance
		return
	}
	defer fl.finish()
	s.miss.Add(1)
	s.run(w, r, k, o, "MISS", began, old, stale, cond, fl, true, fetch)
}

// Fetch gets the response from the backend: it writes it to w, using r.
type Fetch func(w http.ResponseWriter, r *http.Request)

// run calls fetch with a capturing writer and keeps what it produced. epoch is
// the store's purge count from before the lookup that led here. cond, when set,
// is a stale entry the backend is asked about with a conditional request; a 304
// gives it a new lifetime.
func (s *Store) run(w http.ResponseWriter, r *http.Request, k Key, o Options, label string, epoch uint64,
	old, stale, cond *Entry, fl *flight, store bool, fetch Fetch) {

	mk := func(cond *Entry) *capture {
		return &capture{
			w: w, r: r, s: s, k: k, o: o, label: label, hdr: http.Header{}, epoch: epoch,
			stale: stale, cond: cond, expect: old, fl: fl, storing: store && r.Method == http.MethodGet, declared: -1,
		}
	}
	c := mk(cond)
	defer func() { c.release() }()
	if cond != nil {
		cr := conditionalRequest(r, r.Context(), cond)
		if rg := r.Header.Get("Range"); rg != "" {
			cr.Header.Set("Range", rg) // a changed resource then comes back as the part the visitor asked for
		}
		fetch(c, cr)
		if c.retry {
			// The backend's 304 can't be used: ask again without conditions.
			c.release()
			c = mk(nil)
			fetch(c, r)
		}
	} else {
		fetch(c, r)
	}
	c.finish()
}

// serveEntry writes a stored response.
func serveEntry(w http.ResponseWriter, r *http.Request, e *Entry, now time.Time, label string) {
	h := w.Header()
	commitHeaders(h, e.header)
	h.Set(statusHeader, label)
	if age := int64(now.Sub(e.stored) / time.Second); age > 0 {
		h.Set("Age", strconv.FormatInt(age, 10))
	}
	if e.status == http.StatusOK {
		// ServeContent adds Content-Length and Accept-Ranges, answers Range and
		// If-Range, and turns If-None-Match / If-Modified-Since into 304.
		http.ServeContent(w, r, "", e.lastMod, bytes.NewReader(e.body))
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(e.body)))
	w.WriteHeader(e.status)
	if r.Method != http.MethodHead && e.status != http.StatusNoContent {
		_, _ = w.Write(e.body)
	}
}

// serveBody is serveEntry for a body that is read from a file: only a 200 is kept this way.
func serveBody(w http.ResponseWriter, r *http.Request, e *Entry, body io.ReadSeeker, now time.Time, label string) {
	h := w.Header()
	commitHeaders(h, e.header)
	h.Set(statusHeader, label)
	if age := int64(now.Sub(e.stored) / time.Second); age > 0 {
		h.Set("Age", strconv.FormatInt(age, 10))
	}
	http.ServeContent(w, r, "", e.lastMod, body)
}

// commitHeaders copies a response's headers into the writer's, leaving alone
// the names the server has set itself (its Server header, the security
// headers): the backend doesn't get to override those.
func commitHeaders(dst, src http.Header) {
	preset := make(map[string]bool, len(dst))
	for k := range dst {
		preset[k] = true
	}
	for k, v := range src {
		if !preset[k] {
			dst[k] = append([]string(nil), v...)
		}
	}
}

// dropped are headers that describe one transmission, not the response.
var dropped = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Connection": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Content-Length": true, "Date": true, "Age": true, statusHeader: true,
}

func isServerError(code int) bool {
	return code == http.StatusInternalServerError || code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

// capture is the writer a handler writes its response to. It passes the
// response on to the client, and keeps a copy for the cache when allowed.
type capture struct {
	w     http.ResponseWriter
	r     *http.Request
	s     *Store
	k     Key
	o     Options
	label string
	hdr   http.Header // what the handler sets; copied into w's header when the status is written

	wrote   bool
	status  int
	discard bool   // the backend's response is dropped (a stale entry was served instead)
	stale   *Entry // an entry past its lifetime that may be served if the backend fails
	cond    *Entry // the entry the request asks the backend about; a 304 renews it
	retry   bool   // the backend's 304 was not usable: the request must be made again
	bg      bool   // a background refresh: the client has its answer already
	expect  *Entry // a refresh replaces this entry only (a newer one is kept)
	fl      *flight

	storing  bool
	declared int64 // Content-Length, or -1
	snap     http.Header
	ttl      time.Duration
	noStale  bool
	vary     []string
	buf      []byte
	size     int64
	reserved int64
	failed   bool // writing to the client failed: the copy is incomplete
	madeAt   time.Time
	epoch    uint64 // the store's purge count when the fetch began

	// A response above the memory limit is received into a file (spill) of the disk tier
	// instead of buf, and is kept on disk only.
	big     bool
	spill   *os.File
	bigTier *diskTier
	bigGen  uint64 // the tier's generation when the response began
}

func (c *capture) Header() http.Header { return c.hdr }

// Unwrap lets http.ResponseController reach the real writer (deadlines).
func (c *capture) Unwrap() http.ResponseWriter { return c.w }

func (c *capture) WriteHeader(code int) {
	if c.wrote {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		c.informational(code)
		return
	}
	if code == http.StatusNotModified && c.cond != nil {
		c.notModified()
		return
	}
	c.wrote, c.status = true, code
	if c.stale != nil && isServerError(code) && c.useStale() {
		return
	}
	if c.storing {
		c.decide()
	}
	if !c.storing && c.fl != nil && !c.bg {
		c.fl.finish() // it won't be in the cache: nobody should wait for it
	}
	commitHeaders(c.w.Header(), c.hdr)
	c.w.Header().Set(statusHeader, c.label)
	c.w.WriteHeader(code)
}

// informational passes a 1xx response (such as 103 Early Hints) on.
func (c *capture) informational(code int) {
	real := c.w.Header()
	var added []string
	for k, v := range c.hdr {
		if _, ok := real[k]; !ok {
			real[k] = append([]string(nil), v...)
			added = append(added, k)
		}
	}
	c.w.WriteHeader(code)
	for _, k := range added {
		delete(real, k)
	}
}

func (c *capture) Write(p []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if c.discard {
		return len(p), nil
	}
	n, err := c.w.Write(p)
	if err != nil {
		c.failed = true
	}
	if c.storing && n > 0 {
		c.append(p[:n])
	}
	return n, err
}

// Flush sends what has been written so far. A flush alone doesn't stop the
// copy: a proxy flushes responses whose length it doesn't know after every
// write.
func (c *capture) Flush() { _ = c.FlushError() }

func (c *capture) FlushError() error {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if c.discard {
		return nil
	}
	return http.NewResponseController(c.w).Flush()
}

// ServeStale answers with the stale entry, if there is one and nothing has been
// written yet. A proxy calls it when the backend could not be reached.
func (c *capture) ServeStale() bool {
	if c.wrote || c.stale == nil {
		return false
	}
	c.wrote = true
	return c.useStale()
}

func (c *capture) useStale() bool {
	if c.stale == nil {
		return false
	}
	c.discard = true
	c.storing = false
	if c.fl != nil {
		c.fl.failed.Store(true)
		c.fl.finish()
	}
	c.s.stale.Add(1)
	c.s.send(c.w, c.r, c.stale, "STALE")
	return true
}

// decide works out, when the status is written, whether the response is kept.
func (c *capture) decide() {
	now := c.s.now()
	h := c.hdr
	ttl, noStale, ok := freshness(c.status, h, now, c.o)
	names, vok := varyOf(h)
	if !ok || !vok {
		c.storing = false
		return
	}
	if cl := strings.TrimSpace(h.Get("Content-Length")); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 || n > c.s.maxEntry.Load() && !c.beginBig(n) {
			c.storing = false
			return
		}
		c.declared = n
	}
	c.snap, c.ttl, c.noStale, c.vary, c.madeAt = h.Clone(), ttl, noStale, names, now
}

// beginBig makes room for a response of n bytes that is too large for memory, when
// the zone keeps such responses on disk: a 200 whose length is known, below the
// disk limit, when one of the few places is free.
func (c *capture) beginBig(n int64) bool {
	d := c.s.disk.Load()
	if d == nil || c.status != http.StatusOK || n > c.s.bodyLimit() || c.r.Method != http.MethodGet {
		return false
	}
	if !d.acquireBig() {
		return false
	}
	f, err := d.newSpill()
	if err != nil {
		d.releaseBig()
		return false
	}
	c.big, c.spill, c.bigTier, c.bigGen = true, f, d, d.generation()
	return true
}

// dropSpill gives up the file of a large response that was not handed over.
func (c *capture) dropSpill() {
	if c.spill == nil {
		return
	}
	name := c.spill.Name()
	_ = c.spill.Close()
	_ = os.Remove(name)
	c.spill = nil
	c.bigTier.releaseBig()
	c.big = false
}

// append copies body bytes, giving up when the response is too big or too many
// responses are being copied at once.
func (c *capture) append(p []byte) {
	n := int64(len(p))
	if c.big {
		if c.size+n > c.declared {
			c.abandon()
			return
		}
		if _, err := c.spill.Write(p); err != nil {
			c.abandon()
			return
		}
		c.size += n
		return
	}
	if c.size+n > c.s.maxEntry.Load() {
		c.abandon()
		return
	}
	if c.s.capturing.Add(n) > c.s.limit() {
		c.s.capturing.Add(-n)
		c.abandon()
		return
	}
	c.reserved += n
	c.size += n
	c.buf = append(c.buf, p...)
}

// abandon stops copying: the response is passed on but not kept.
func (c *capture) abandon() {
	c.dropSpill()
	c.storing = false
	c.buf = nil
	c.s.capturing.Add(-c.reserved)
	c.reserved = 0
	if c.fl != nil && !c.bg {
		c.fl.finish()
	}
}

func (c *capture) release() {
	c.dropSpill()
	if c.reserved > 0 {
		c.s.capturing.Add(-c.reserved)
		c.reserved = 0
	}
}

// finish runs when the handler has returned: trailers are passed on and a
// complete, cacheable response is stored.
func (c *capture) finish() {
	if c.wrote && !c.discard {
		c.relayTrailers()
	}
	if !c.wrote || !c.storing || c.failed || c.discard {
		return
	}
	if c.declared >= 0 && c.size != c.declared {
		return // the body was cut short
	}
	h := c.snap
	for name := range dropped {
		h.Del(name)
	}
	e := &Entry{
		status: c.status,
		header: h,
		body:   bytes.Clone(c.buf), // exactly the size that is counted, without the slack of append
		stored: c.madeAt, made: c.madeAt,
		fresh: c.madeAt.Add(c.ttl),
		vary:  c.vary,
		host:  c.k.Host, path: c.k.Path, variant: c.k.variant(), pk: c.k.pathKey(),
		noStale: c.noStale,
	}
	if age := seconds(strings.TrimSpace(c.hdr.Get("Age"))); age > 0 {
		e.stored = c.madeAt.Add(-age)
	}
	e.until = keepUntil(e.fresh, c.noStale, hasValidator(h), c.o)
	if lm, err := http.ParseTime(h.Get("Last-Modified")); err == nil {
		e.lastMod = lm
	}
	e.varyVal = varyValue(e.vary, c.r.Header)
	c.buf = nil
	if c.big {
		c.finishBig(e)
		return
	}
	c.s.add(e, c.epoch, c.expect) // refused when a purge or a write to the URL began while the backend was answering
}

// finishBig hands a large response to the disk tier. It is kept on disk only and
// until its lifetime ends: no revalidation, no stale copy.
func (c *capture) finishBig(e *Entry) {
	s, d := c.s, c.bigTier
	if s.disk.Load() != d || s.epoch.Load() != c.epoch {
		return // another folder, or a purge began while the backend was answering
	}
	e.until = e.fresh
	e.hash = fileName(e.pk, e.variant, e.vary, e.varyVal)
	name := c.spill.Name()
	if err := c.spill.Close(); err != nil {
		c.spill = nil
		_ = os.Remove(name)
		d.releaseBig()
		c.big = false
		return
	}
	c.spill = nil // from here the tier owns the file and the place
	c.big = false
	s.dropMemory(e.pk, e.variant, e.varyVal, e.vary) // a smaller older copy must not be served before it
	d.enqueueBig(e, c.bigGen, name, c.size)
}

// relayTrailers passes on trailers the handler set after the body.
func (c *capture) relayTrailers() {
	announced := map[string]bool{}
	for _, v := range c.hdr.Values("Trailer") {
		for _, n := range strings.Split(v, ",") {
			announced[http.CanonicalHeaderKey(strings.TrimSpace(n))] = true
		}
	}
	real := c.w.Header()
	for k, v := range c.hdr {
		if strings.HasPrefix(k, http.TrailerPrefix) || announced[k] {
			real[k] = append([]string(nil), v...)
		}
	}
}

// statusWriter remembers the status of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) code() int { return w.status }
