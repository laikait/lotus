package main

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// request is one kind of request in the mix.
type request struct {
	path   string
	header map[string]string
	// ok reports whether the status is the expected one.
	ok func(status int) bool
}

func is200(s int) bool { return s == 200 }
func is404(s int) bool { return s == 404 }

// mix is what every worker cycles through: static files of three sizes, a
// compressed file, a proxied answer, a cached answer that expires every few
// seconds, a conditional request, a range request and a 404.
var mix = []request{
	{path: "/ping", ok: is200},
	{path: "/small.txt", ok: is200},
	{path: "/large.bin", ok: is200},
	{path: "/text.txt", header: map[string]string{"Accept-Encoding": "gzip"}, ok: is200},
	{path: "/proxy/x", ok: is200},
	{path: "/cached/x", ok: is200},
	{path: "/cached/y?n=1", ok: is200},
	{path: "/small.txt", header: map[string]string{"If-None-Match": `"nothing"`}, ok: is200},
	{path: "/large.bin", header: map[string]string{"Range": "bytes=100-4195"}, ok: func(s int) bool { return s == 206 }},
	{path: "/no/such/file", ok: is404},
}

// load drives the server with workers that send requests one after another
// until ctx ends. A quarter of the workers open a new connection for every
// request, so connection set-up and tear-down run all the time; the others
// keep their connections. Only counters are kept: nothing grows with time.
type load struct {
	requests atomic.Int64
	errors   atomic.Int64
	wg       sync.WaitGroup
}

func (l *load) start(ctx context.Context, base string, workers int) {
	for i := 0; i < workers; i++ {
		churn := i%4 == 0
		tr := &http.Transport{
			DisableCompression: true, // the request decides what to accept
			DisableKeepAlives:  churn,
			MaxIdleConns:       2, MaxIdleConnsPerHost: 2,
		}
		client := &http.Client{Transport: tr, Timeout: 15 * time.Second}
		l.wg.Add(1)
		go func(i int) {
			defer l.wg.Done()
			defer tr.CloseIdleConnections()
			for n := i; ctx.Err() == nil; n++ {
				r := mix[n%len(mix)]
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+r.path, nil)
				if err != nil {
					l.errors.Add(1)
					continue
				}
				req.Host = "soak.test"
				for k, v := range r.header {
					req.Header.Set(k, v)
				}
				resp, err := client.Do(req)
				if err != nil {
					if ctx.Err() != nil {
						return // the run ended; not a failure
					}
					l.requests.Add(1)
					l.errors.Add(1)
					continue
				}
				_, cerr := io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				l.requests.Add(1)
				if cerr != nil && ctx.Err() == nil || !r.ok(resp.StatusCode) {
					l.errors.Add(1)
				}
			}
		}(i)
	}
}

// wait blocks until every worker has stopped.
func (l *load) wait() { l.wg.Wait() }
