package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScrapeGCAndDelta(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "# HELP x y\ngo_gc_cycles_total 10\ngo_gc_pause_seconds_total 0.5\ngo_gc_pause_max_seconds 0.01\n")
	}))
	defer srv.Close()
	g, ok := scrapeGC(srv.URL)
	if !ok || g.cycles != 10 || g.pauseSeconds != 0.5 || g.maxSeconds != 0.01 {
		t.Fatalf("scrape = %+v ok=%v", g, ok)
	}
	n, avg, max := gcSample{cycles: 10, pauseSeconds: 0.5}.delta(gcSample{cycles: 20, pauseSeconds: 0.6, maxSeconds: 0.004})
	if n != 10 || avg < 9.99 || avg > 10.01 || max < 3.99 || max > 4.01 {
		t.Errorf("delta = %d %v %v", n, avg, max)
	}
	if _, ok := scrapeGC("http://127.0.0.1:1/metrics"); ok {
		t.Errorf("a dead server was read")
	}
}
