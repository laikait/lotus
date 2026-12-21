package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// Scenario is one thing to measure: a request, repeated.
type Scenario struct {
	Name   string
	Path   string
	Header map[string]string
	Note   string
	// Secure sends the request over TLS to the secure site (self-signed
	// certificate, not verified). H2 lets the client use HTTP/2 (one connection,
	// many streams); without it the client speaks HTTP/1.1. NewConn opens a new
	// connection, and so a new TLS handshake, for every request.
	// H3 uses HTTP/3 over QUIC (UDP), to the same port number as the https
	// listener.
	Secure, H2, H3, NewConn bool
	// WS runs the WebSocket echo through the proxy route (ws.go): one
	// connection per worker, one message at a time.
	WS bool
	// NeedsPHP scenarios run only when -php-cgi names a real php-cgi.
	NeedsPHP bool
}

// secureHost is the name of the site that is served over TLS.
const secureHost = "secure.bench.test"

var scenarios = []Scenario{
	{Name: "ping", Path: "/ping", Note: "a fixed answer from a route: the cost of the server itself"},
	{Name: "static-1k", Path: "/small.txt", Note: "a 1 KiB file"},
	{Name: "static-100k", Path: "/medium.bin", Note: "a 100 KiB file that does not compress"},
	{Name: "static-gzip", Path: "/text.txt", Header: map[string]string{"Accept-Encoding": "gzip"}, Note: "a 100 KiB text file, compressed on the fly"},
	{Name: "proxy", Path: "/proxy/x", Note: "a proxied 1 KiB answer"},
	{Name: "proxy-cached", Path: "/cached/x", Note: "the same answer from the response cache"},
	{Name: "tls-ping", Path: "/ping", Secure: true, Note: "the ping route over TLS and HTTP/1.1, connections reused"},
	{Name: "tls-handshake", Path: "/ping", Secure: true, NewConn: true, Note: "the ping route over TLS with a new connection and handshake for every request"},
	{Name: "h2-ping", Path: "/ping", Secure: true, H2: true, Note: "the ping route over HTTP/2: one connection, the workers' requests are streams"},
	{Name: "h2-static-100k", Path: "/medium.bin", Secure: true, H2: true, Note: "a 100 KiB file over HTTP/2"},
	{Name: "h3-ping", Path: "/ping", Secure: true, H3: true, Note: "the ping route over HTTP/3: one QUIC connection, the workers' requests are streams"},
	{Name: "h3-static-100k", Path: "/medium.bin", Secure: true, H3: true, Note: "a 100 KiB file over HTTP/3"},
	{Name: "php-fcgi", Path: "/hello.php", Note: "a .php script answered by a FastCGI stub (not PHP): LOTUS's FastCGI path"},
	{Name: "php-real", Path: "/real/hello.php", NeedsPHP: true, Note: "a real php-cgi (4 processes run by LOTUS, -php-cgi) printing 1 KiB: PHP's own cost included"},
	{Name: "websocket", Path: "/proxy/ws", WS: true, Note: "a 100-byte message echoed through the proxy over an upgraded connection: round trips per second"},
	{Name: "not-found", Path: "/no/such/file", Note: "a 404 for a file that doesn't exist"},
}

// Machine says where the numbers come from; numbers from different machines
// are not comparable.
type Machine struct {
	OS    string `json:"os"`
	Arch  string `json:"arch"`
	CPUs  int    `json:"cpus"`
	Go    string `json:"go"`
	Lotus string `json:"lotus"`
}

// Result is the measurement of one scenario.
type Result struct {
	Name     string  `json:"name"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	RPS      float64 `json:"rps"`
	P50ms    float64 `json:"p50_ms"`
	P90ms    float64 `json:"p90_ms"`
	P99ms    float64 `json:"p99_ms"`
	MaxMs    float64 `json:"max_ms"`
	MBps     float64 `json:"mb_per_s"`

	// Garbage collection of the server during the scenario (zero when its metrics could not be read).
	GCCycles     int     `json:"gc_cycles,omitempty"`
	GCAvgPauseMs float64 `json:"gc_avg_pause_ms,omitempty"`
	GCMaxPauseMs float64 `json:"gc_max_pause_ms,omitempty"` // the longest of the server's last 256 pauses: with fewer cycles than that it includes earlier scenarios
}

// Report is a whole run.
type Report struct {
	Machine         Machine  `json:"machine"`
	Connections     int      `json:"connections"`
	DurationSeconds float64  `json:"duration_seconds"`
	Results         []Result `json:"results"`
	Memory          []Memory `json:"memory,omitempty"`
}

// measure runs one scenario: connections workers send requests one after the
// other (closed loop) for the warm-up and then for the measured time.
func measure(base string, sc Scenario, conns int, warmup, duration time.Duration) Result {
	if sc.WS {
		return measureWS(base, sc, conns, warmup, duration)
	}
	tr := &http.Transport{
		MaxIdleConns: conns, MaxIdleConnsPerHost: conns, MaxConnsPerHost: conns,
		DisableCompression: true, // the scenario decides what to accept
		DisableKeepAlives:  sc.NewConn,
	}
	host := "bench.test"
	if sc.Secure {
		host = secureHost
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, ServerName: secureHost} //nolint:gosec // the bench server's own certificate
		if sc.H2 {
			tr.ForceAttemptHTTP2 = true
		} else {
			tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{} // no HTTP/2
		}
	}
	defer tr.CloseIdleConnections()
	var rt http.RoundTripper = tr
	if sc.H3 {
		target := strings.TrimPrefix(base, "https://")
		h3 := &http3.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: secureHost}, //nolint:gosec // the bench server's own certificate
			Dial: func(ctx context.Context, _ string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
				return quic.DialAddr(ctx, target, tlsCfg, cfg)
			},
		}
		defer h3.Close()
		rt = h3
	}
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	type tally struct {
		lat    []time.Duration
		errors int
		bytes  int64
	}
	phase := func(d time.Duration, record bool) (tallies []*tally, elapsed time.Duration) {
		start := time.Now()
		end := start.Add(d)
		tallies = make([]*tally, conns)
		var wg sync.WaitGroup
		for i := 0; i < conns; i++ {
			t := &tally{}
			tallies[i] = t
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(end) {
					req, _ := http.NewRequest(http.MethodGet, base+sc.Path, nil)
					req.Host = host
					for k, v := range sc.Header {
						req.Header.Set(k, v)
					}
					t0 := time.Now()
					resp, err := client.Do(req)
					if err != nil {
						t.errors++
						continue
					}
					n, err := io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					lat := time.Since(t0)
					if err != nil || (sc.H2 && resp.ProtoMajor != 2) || (sc.H3 && resp.ProtoMajor != 3) || (sc.Secure && resp.TLS == nil) || resp.StatusCode >= 500 || (resp.StatusCode >= 400 && sc.Name != "not-found") {
						t.errors++
						continue
					}
					if record {
						t.lat = append(t.lat, lat)
						t.bytes += n
					}
				}
			}()
		}
		wg.Wait()
		return tallies, time.Since(start)
	}

	phase(warmup, false)
	tallies, elapsed := phase(duration, true)
	var all []time.Duration
	res := Result{Name: sc.Name}
	var bytes int64
	for _, t := range tallies {
		all = append(all, t.lat...)
		res.Errors += t.errors
		bytes += t.bytes
	}
	res.Requests = len(all)
	res.RPS = round(float64(len(all))/elapsed.Seconds(), 0)
	res.P50ms = round(ms(Percentile(all, 50)), 3)
	res.P90ms = round(ms(Percentile(all, 90)), 3)
	res.P99ms = round(ms(Percentile(all, 99)), 3)
	res.MaxMs = round(ms(Percentile(all, 100)), 3)
	res.MBps = round(float64(bytes)/elapsed.Seconds()/(1<<20), 1)
	return res
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

// Percentile returns the p-th percentile (nearest rank) of the samples; 0 for
// no samples. It does not change its argument.
func Percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(s) {
		rank = len(s)
	}
	return s[rank-1]
}

// Compare lists the scenarios of cur that are worse than in base by more than
// the given percentages: fewer requests per second, or a higher p99. Runs on
// different machines are not comparable, which is reported as a problem too.
func Compare(base, cur Report, maxRPSDrop, maxP99Rise float64) []string {
	var problems []string
	if base.Machine.OS != cur.Machine.OS || base.Machine.Arch != cur.Machine.Arch || base.Machine.CPUs != cur.Machine.CPUs {
		problems = append(problems, fmt.Sprintf("the baseline was made on %s/%s with %d CPUs, this run on %s/%s with %d: they can't be compared",
			base.Machine.OS, base.Machine.Arch, base.Machine.CPUs, cur.Machine.OS, cur.Machine.Arch, cur.Machine.CPUs))
		return problems
	}
	byName := map[string]Result{}
	for _, r := range base.Results {
		byName[r.Name] = r
	}
	for _, r := range cur.Results {
		b, ok := byName[r.Name]
		if !ok {
			continue
		}
		if b.RPS > 0 {
			if drop := (b.RPS - r.RPS) / b.RPS * 100; drop > maxRPSDrop {
				problems = append(problems, fmt.Sprintf("%s: %.0f requests/s, %.0f%% fewer than the baseline's %.0f", r.Name, r.RPS, drop, b.RPS))
			}
		}
		if b.P99ms > 0 {
			if rise := (r.P99ms - b.P99ms) / b.P99ms * 100; rise > maxP99Rise {
				problems = append(problems, fmt.Sprintf("%s: p99 %.2f ms, %.0f%% more than the baseline's %.2f ms", r.Name, r.P99ms, rise, b.P99ms))
			}
		}
	}
	return problems
}

// CompareMemory lists the idle-memory measurements of cur whose bytes per
// connection rose by more than maxRise percent over the baseline's. Nothing is
// compared across machines (Compare says so), or for a measurement one of the
// two runs does not have (the figures exist only on Linux, and only with -idle).
func CompareMemory(base, cur Report, maxRise float64) []string {
	if base.Machine.OS != cur.Machine.OS || base.Machine.Arch != cur.Machine.Arch || base.Machine.CPUs != cur.Machine.CPUs {
		return nil
	}
	byName := map[string]Memory{}
	for _, m := range base.Memory {
		byName[m.Name] = m
	}
	var problems []string
	for _, m := range cur.Memory {
		b, ok := byName[m.Name]
		if !ok || b.PerConnKiB <= 0 || b.Connections != m.Connections {
			continue // a different number of connections gives a different slack: not comparable
		}
		if rise := (m.PerConnKiB - b.PerConnKiB) / b.PerConnKiB * 100; rise > maxRise {
			problems = append(problems, fmt.Sprintf("%s: %.1f KiB per connection, %.0f%% more than the baseline's %.1f KiB", m.Name, m.PerConnKiB, rise, b.PerConnKiB))
		}
	}
	return problems
}
