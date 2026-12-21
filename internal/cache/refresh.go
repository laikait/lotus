package cache

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Revalidation and background refresh (docs/architecture/cache.md).
//
// An entry past its lifetime that has an ETag or a Last-Modified can be asked
// about: the backend gets a conditional request and answers 304 when nothing
// changed, and the stored copy gets a new lifetime without the body being sent
// again. With stale_while_revalidate the old copy is sent at once and the
// question is asked in the background.

const (
	// maxRefreshes is how many background refreshes run at the same time in one
	// zone. More are not started: the old copy is served until a slot is free.
	maxRefreshes = 8
	// refreshTimeout ends a background refresh that does not finish.
	refreshTimeout = time.Minute
)

type bgKey struct{}

// Background reports whether a request is a background refresh: nobody is
// waiting for its answer, and whatever it writes (an error page too) must go to
// the writer it was given.
func Background(r *http.Request) bool {
	return r.Context().Value(bgKey{}) != nil
}

// stripConditions removes the headers that make a request conditional or partial.
func stripConditions(h http.Header) {
	for _, n := range conditionalNames {
		h.Del(n)
	}
	h.Del("Range")
}

// plainRequest is a copy of r that carries no conditions, to run under ctx.
func plainRequest(r *http.Request, ctx context.Context) *http.Request {
	r2 := r.Clone(ctx)
	stripConditions(r2.Header)
	r2.Body, r2.ContentLength, r2.TransferEncoding = http.NoBody, 0, nil
	return r2
}

// conditionalRequest is a copy of r that asks whether e is still current.
func conditionalRequest(r *http.Request, ctx context.Context, e *Entry) *http.Request {
	r2 := plainRequest(r, ctx)
	if et := e.header.Get("Etag"); et != "" {
		r2.Header.Set("If-None-Match", et)
	}
	if lm := e.header.Get("Last-Modified"); lm != "" {
		r2.Header.Set("If-Modified-Since", lm)
	}
	return r2
}

// discard is the writer of a background refresh: nobody reads what it gets.
type discard struct{ h http.Header }

func (d *discard) Header() http.Header         { return d.h }
func (d *discard) Write(p []byte) (int, error) { return len(p), nil }
func (d *discard) WriteHeader(int)             {}
func (d *discard) Flush()                      {}

// refresh starts a background refresh of a stale entry that has been served. It
// does nothing when the request that is refreshing it already is running, when too
// many refreshes run, or when the store is closed. epoch is the purge count from
// before the lookup.
func (s *Store) refresh(r *http.Request, k Key, o Options, e *Entry, epoch uint64, fetch Fetch) {
	fl, leader := s.joinFlight(k)
	if !leader {
		s.refreshSkipped.Add(1)
		return
	}
	select {
	case s.bgSem <- struct{}{}:
	default:
		fl.finish()
		s.refreshSkipped.Add(1)
		return
	}
	s.bgMu.Lock()
	if s.bgClosed {
		s.bgMu.Unlock()
		<-s.bgSem
		fl.finish()
		return
	}
	s.bgWG.Add(1)
	s.bgMu.Unlock()
	s.refreshes.Add(1)

	// The request belongs to the client, who may be gone before this ends.
	ctx, cancel := context.WithTimeout(context.WithValue(context.WithoutCancel(r.Context()), bgKey{}, true), refreshTimeout)
	stop := context.AfterFunc(s.bgCtx, cancel) // the store's end ends it too
	plain := plainRequest(r, ctx)
	plain.Method = http.MethodGet // a HEAD or Range visitor was served; the copy is refreshed whole
	var cond *Entry
	if hasValidator(e.header) && s.now().Sub(e.fresh) < o.Revalidate {
		cond = e
	}

	go func() {
		defer s.bgWG.Done()
		defer func() { <-s.bgSem }()
		defer fl.finish()
		defer stop()
		defer cancel()
		defer func() { _ = recover() }() // a panic (or an aborted handler) in the backend code ends only this refresh

		mk := func(cond *Entry) *capture {
			return &capture{
				w: &discard{h: http.Header{}}, r: plain, s: s, k: k, o: o, label: "REFRESH", hdr: http.Header{},
				epoch: epoch, cond: cond, fl: fl, storing: true, declared: -1, bg: true, expect: e,
			}
		}
		c := mk(cond)
		defer func() { c.release() }()
		if cond != nil {
			fetch(c, conditionalRequest(plain, ctx, cond))
			if c.retry {
				c.release()
				c = mk(nil)
				fetch(c, plain)
			}
		} else {
			fetch(c, plain)
		}
		c.finish()
	}()
}

// notModified handles the backend's 304 to a conditional request.
func (c *capture) notModified() {
	c.wrote, c.discard, c.storing = true, true, false
	old := c.cond
	ne, ok := c.renew(old)
	if !ok {
		c.retry = true
		return
	}
	if ne == nil {
		// The 304 says the response may not be kept (and its headers are not what
		// the stored copy would send): forget it and ask again in full.
		c.s.drop(old)
		c.retry = true
		return
	}
	c.s.revalidated.Add(1)
	c.s.add(ne, c.epoch, old)
	show := ne
	if c.fl != nil {
		c.fl.finish()
	}
	if !c.bg {
		c.s.send(c.w, c.r, show, "REVALIDATED")
	}
}

// noUpdate are the headers a 304 does not change in the stored response: they
// describe the body, which the 304 does not carry.
var noUpdate = map[string]bool{
	"Content-Type": true, "Content-Encoding": true, "Content-Range": true, "Content-Language": true,
	"Vary": true, "Set-Cookie": true, "Set-Cookie2": true,
}

// renew builds the stored response a 304 gives. The entry is nil when the 304
// says the response must no longer be kept. ok is false when the 304 does not
// match the stored response: it is not used.
func (c *capture) renew(old *Entry) (ne *Entry, ok bool) {
	h := c.hdr
	if len(h.Values("Set-Cookie")) > 0 || len(h.Values("Set-Cookie2")) > 0 {
		return nil, false
	}
	if et := h.Get("Etag"); et != "" {
		if st := old.header.Get("Etag"); st == "" || strings.TrimPrefix(et, "W/") != strings.TrimPrefix(st, "W/") {
			return nil, false // another representation
		}
	}
	if len(h.Values("Vary")) > 0 {
		names, vok := varyOf(h)
		if !vok || !slices.Equal(names, old.vary) {
			return nil, false
		}
	}
	merged := old.header.Clone()
	hop := map[string]bool{}
	for _, v := range h.Values("Connection") {
		for _, n := range strings.Split(v, ",") {
			hop[http.CanonicalHeaderKey(strings.TrimSpace(n))] = true
		}
	}
	for k, v := range h {
		if dropped[k] || noUpdate[k] || hop[k] {
			continue
		}
		merged[k] = append([]string(nil), v...)
	}
	now := c.s.now()
	// The backend may be a cache itself: its Age counts, as for a 200.
	fh, age := merged, seconds(strings.TrimSpace(h.Get("Age")))
	if age > 0 {
		fh = merged.Clone()
		fh.Set("Age", h.Get("Age"))
	}
	ttl, noStale, fok := freshness(old.status, fh, now, c.o)
	if !fok {
		return nil, true
	}
	ne = &Entry{
		status: old.status, header: merged, body: old.body, stored: now.Add(-age), made: now, fresh: now.Add(ttl),
		vary: old.vary, varyVal: old.varyVal, host: old.host, path: old.path, variant: old.variant, pk: old.pk,
		noStale: noStale,
	}
	ne.until = keepUntil(ne.fresh, noStale, hasValidator(merged), c.o)
	if lm, err := http.ParseTime(merged.Get("Last-Modified")); err == nil {
		ne.lastMod = lm
	}
	return ne, true
}
