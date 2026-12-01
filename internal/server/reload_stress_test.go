package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// TestReload1000UnderLoad is the "1,000 reloads under load" test of the 1.0 checklist (spec 15.5): the
// configuration is replaced 1,000 times while clients keep requesting over connections that stay open.
//
// It must hold that: no request fails and no answer is broken; no client connection is dropped and re-made (every
// worker keeps its one connection for the whole test, made before the first reload); the answers a connection gets
// never go back to an older configuration; after each reload the new configuration answers at once; the second
// listener that half of the reloads add answers and, once removed, stops accepting; the last configuration is the
// one that runs and every worker sees it on its original connection; and once the clients are closed, goroutines and
// heap come back to about what they were.
//
// It takes tens of seconds, so it runs only when LOTUS_RELOAD_STRESS=1 (the "reload-stress" CI job, or by hand:
// LOTUS_RELOAD_STRESS=1 go test -race -count=1 -timeout=5m -run TestReload1000UnderLoad ./internal/server).
// LOTUS_RELOAD_COUNT changes the number of reloads.
func TestReload1000UnderLoad(t *testing.T) {
	if os.Getenv("LOTUS_RELOAD_STRESS") != "1" {
		t.Skip("set LOTUS_RELOAD_STRESS=1 to run the 1,000-reload test")
	}
	reloads := 1000
	if v, err := strconv.Atoi(os.Getenv("LOTUS_RELOAD_COUNT")); err == nil && v > 0 && v <= 100000 {
		reloads = v
	}
	const workers = 4

	// config(n) is generation n of the test: its own web directory answering "g<n>", and on odd n a second site
	// and a second listener ("aux") that the next reload removes again.
	roots := make([]string, reloads+1)
	config := func(n int) *model.Config {
		if roots[n] == "" {
			roots[n] = docroot(t, "g"+strconv.Itoa(n))
		}
		cfg := baseConfig(siteConf("a.test", roots[n], "http"))
		if n%2 == 1 {
			cfg.Sites = append(cfg.Sites, siteConf("b.test", roots[n], "aux"))
			cfg.Listeners = append(cfg.Listeners, model.Listener{Name: "aux", Address: "127.0.0.1:0"})
		}
		return cfg
	}

	// The access and event logs go nowhere: the test harness would otherwise keep every line in memory, and that
	// growth (one line per request) would be measured as if the server leaked it.
	h := start(t, config(0), func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		o.Stdout = io.Discard
		o.Stderr = io.Discard
	})
	addr := h.addr("http")

	// Warm up and take the quiet baseline: a few requests, then a settled goroutine count and heap.
	warm := newKeepAliveClient()
	for i := 0; i < 20; i++ {
		if _, body, err := warm.get(addr, "a.test"); err != nil || body != "g0" {
			t.Fatalf("warm-up: %q %v", body, err)
		}
	}
	warm.close()
	baseGoroutines, baseHeap := settled()

	// Every client connects on generation 0, before the first reload, and keeps that one connection.
	clients := make([]*keepAliveClient, workers)
	for i := range clients {
		clients[i] = newKeepAliveClient()
		if _, body, err := clients[i].get(addr, "a.test"); err != nil || body != "g0" {
			t.Fatalf("worker %d first request: %q %v", i, body, err)
		}
	}
	verify := newKeepAliveClient()
	if _, body, err := verify.get(addr, "a.test"); err != nil || body != "g0" {
		t.Fatalf("checking client first request: %q %v", body, err)
	}

	// The workers never stop asking. They report problems through counters (they must not call t.Fatal), and they
	// are always stopped and joined, also when the test ends early.
	var stop atomic.Bool
	var failed, answered atomic.Int64
	var firstProblem atomic.Value
	var wg sync.WaitGroup
	problem := func(format string, args ...any) {
		failed.Add(1)
		firstProblem.CompareAndSwap(nil, fmt.Sprintf(format, args...))
	}
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c *keepAliveClient) {
			defer wg.Done()
			var last uint64
			for !stop.Load() {
				status, body, err := c.get(addr, "a.test")
				answered.Add(1)
				n, ok := parseGeneration(body)
				switch {
				case err != nil || status != 200 || !ok:
					problem("worker %d: status %d body %q err %v", i, status, body, err)
				case n > uint64(reloads):
					problem("worker %d: generation %d is newer than any reload", i, n)
				case n < last:
					problem("worker %d: went back from generation %d to %d on one connection", i, last, n)
				default:
					last = n
				}
			}
		}(i, c)
	}
	var stopOnce sync.Once
	stopWorkers := func() {
		stopOnce.Do(func() {
			stop.Store(true)
			wg.Wait()
		})
	}
	defer func() {
		stopWorkers()
		for _, c := range clients {
			c.close()
		}
		verify.close()
	}()

	// The reloads. After each one the next request on a kept connection must come from the new generation, and the
	// second listener must come and go as the configuration says.
	startAnswered := answered.Load()
	var submitted *model.Config
	var prevAux string
	busyReloads := 0 // reloads during which the workers kept answering
	for n := 1; n <= reloads; n++ {
		submitted = config(n)
		answeredBefore := answered.Load()
		if err := h.srv.Reload(submitted); err != nil {
			t.Fatalf("reload %d: %v", n, err)
		}
		want := "g" + strconv.Itoa(n)
		if status, body, err := verify.get(addr, "a.test"); err != nil || status != 200 || body != want {
			t.Fatalf("after reload %d the answer was status %d body %q err %v", n, status, body, err)
		}
		if n%2 == 1 {
			a, ok := h.srv.Addrs()["aux"]
			if !ok {
				t.Fatalf("after reload %d (odd) the second listener is missing", n)
			}
			aux := newKeepAliveClient()
			status, body, err := aux.get(a.String(), "b.test")
			aux.close()
			if err != nil || status != 200 || body != want {
				t.Fatalf("after reload %d the second listener answered status %d body %q err %v", n, status, body, err)
			}
			prevAux = a.String()
		} else if n > 1 {
			if _, ok := h.srv.Addrs()["aux"]; ok {
				t.Fatalf("after reload %d (even) the second listener is still configured", n)
			}
			if !stopsAccepting(prevAux, 3*time.Second) {
				t.Fatalf("after reload %d the removed listener %s still accepts connections", n, prevAux)
			}
		}
		if answered.Load() > answeredBefore {
			busyReloads++
		}
		if n%100 == 0 {
			t.Logf("reload %d/%d done; %d requests answered, %d failed", n, reloads, answered.Load()-startAnswered, failed.Load())
		}
	}
	answeredDuringReloads := answered.Load() - startAnswered
	time.Sleep(100 * time.Millisecond) // let the workers see the last configuration
	stopWorkers()

	if failed.Load() != 0 {
		t.Errorf("%d requests failed or got a broken answer; first: %v", failed.Load(), firstProblem.Load())
	}
	if answeredDuringReloads < int64(reloads) {
		t.Errorf("only %d requests ran during %d reloads: the test proves little", answeredDuringReloads, reloads)
	}
	// The load never paused: the workers answered requests around (at least) nine reloads in ten, so the reloads
	// really ran under load.
	if busyReloads*10 < reloads*9 {
		t.Errorf("the workers answered requests around only %d of %d reloads: the load was not steady", busyReloads, reloads)
	}
	// Each worker still has its original connection and sees the last configuration on it.
	finalWant := "g" + strconv.Itoa(reloads)
	for i, c := range clients {
		if status, body, err := c.get(addr, "a.test"); err != nil || status != 200 || body != finalWant {
			t.Errorf("worker %d on its original connection: status %d body %q err %v, want %s", i, status, body, err, finalWant)
		}
		if d := c.dials.Load(); d != 1 {
			t.Errorf("worker %d made %d connections; a reload must not drop a kept connection (want 1)", i, d)
		}
	}
	if d := verify.dials.Load(); d != 1 {
		t.Errorf("the checking client made %d connections (want 1)", d)
	}

	// The last configuration is the one that runs.
	if got := h.srv.Generation(); got != uint64(reloads)+1 {
		t.Errorf("generation %d, want %d", got, reloads+1)
	}
	if pr := h.srv.PendingRestart(submitted); len(pr) != 0 {
		t.Errorf("the last configuration still waits for a restart: %v", pr)
	}

	// Close every client, then wait (with a deadline) for the retired generations and their connections to go away:
	// goroutines and heap return to about the baseline.
	for _, c := range clients {
		c.close()
	}
	verify.close()
	allowed := baseHeap / 5
	if allowed < 4<<20 {
		allowed = 4 << 20
	}
	goroutines, heap := waitSettled(baseGoroutines+8, baseHeap+allowed, 10*time.Second)
	if goroutines > baseGoroutines+8 {
		t.Errorf("goroutines: %d at the start, %d after %d reloads (allowed +8)", baseGoroutines, goroutines, reloads)
	}
	if heap > baseHeap+allowed {
		t.Errorf("heap: %d bytes at the start, %d after %d reloads (allowed +%d)", baseHeap, heap, reloads, allowed)
	}
	t.Logf("%d reloads, %d requests during them, goroutines %d -> %d, heap %d -> %d bytes",
		reloads, answeredDuringReloads, baseGoroutines, goroutines, baseHeap, heap)
}

// parseGeneration reads the number out of a body such as "g17" (digits only: no sign, no space).
func parseGeneration(body string) (uint64, bool) {
	if len(body) < 2 || body[0] != 'g' {
		return 0, false
	}
	n, err := strconv.ParseUint(body[1:], 10, 64)
	// "g01" parses as 1 but is not what the server sends: only the canonical spelling counts.
	return n, err == nil && strconv.FormatUint(n, 10) == body[1:]
}

// stopsAccepting reports whether connecting to addr is refused, retrying until the deadline (a closed listener may
// take a moment to refuse). Only "connection refused" counts (ECONNREFUSED on Unix, WSAECONNREFUSED, 10061, on
// Windows): a timeout, or an unrelated failure such as running out of descriptors, proves nothing about the port.
func stopsAccepting(addr string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
		} else if isRefused(err) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func isRefused(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var errno syscall.Errno
	return errors.As(err, &errno) && errno == 10061 // WSAECONNREFUSED
}

// sample lets the process go quiet (finished goroutines exit, garbage is collected) and reports the goroutine
// count and the live heap.
func sample() (goroutines int, heap uint64) {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return runtime.NumGoroutine(), m.HeapAlloc
}

// settled takes a quiet baseline: a few samples, keeping the lowest heap, because one reading may land mid-cycle.
func settled() (goroutines int, heap uint64) {
	heap = ^uint64(0)
	for i := 0; i < 5; i++ {
		time.Sleep(200 * time.Millisecond)
		g, h := sample()
		goroutines = g
		if h < heap {
			heap = h
		}
	}
	return goroutines, heap
}

// waitSettled samples until one sample has both the goroutine count and the heap within the limits, or the
// deadline passes, and returns that sample (the last one when the deadline passes).
func waitSettled(maxGoroutines int, maxHeap uint64, within time.Duration) (goroutines int, heap uint64) {
	deadline := time.Now().Add(within)
	for {
		time.Sleep(200 * time.Millisecond)
		goroutines, heap = sample()
		if (goroutines <= maxGoroutines && heap <= maxHeap) || time.Now().After(deadline) {
			return goroutines, heap
		}
	}
}

// keepAliveClient is an HTTP/1.1 client with at most one connection, which counts how many it made. The standard
// client would hide a dropped connection by dialing again; here that shows up as dials > 1.
type keepAliveClient struct {
	hc    *http.Client
	tr    *http.Transport
	dials atomic.Int64
}

func newKeepAliveClient() *keepAliveClient {
	c := &keepAliveClient{}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	c.tr = &http.Transport{
		MaxConnsPerHost:     1,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     time.Minute,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			c.dials.Add(1)
			return dialer.DialContext(ctx, network, address)
		},
	}
	c.hc = &http.Client{
		Transport: c.tr,
		Timeout:   5 * time.Second,
		// A redirect is an answer to judge, not a path to follow: a regression that redirects "/" must show.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

func (c *keepAliveClient) get(addr, host string) (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		return 0, "", err
	}
	req.Host = host
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (c *keepAliveClient) close() { c.tr.CloseIdleConnections() }
