// Command bench measures LOTUS under a fixed set of scenarios and prints the
// result as a table and, with -json, as a file that can be kept and compared
// (docs/benchmarks.md describes the method and its limits).
//
//	go build -o bin/lotus ./cmd/lotus
//	go run ./tools/bench -lotus bin/lotus
//	go run ./tools/bench -lotus bin/lotus -json bench.json -baseline testdata/bench-baseline.json
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/fcgi"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// phpCGI is the real php-cgi of the php-real scenario ("": the scenario is skipped).
var phpCGI string

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lotus := fs.String("lotus", "", "the lotus program to measure (required)")
	duration := fs.Duration("duration", 5*time.Second, "measured time of each scenario")
	warmup := fs.Duration("warmup", time.Second, "warm-up time of each scenario, not measured")
	conns := fs.Int("connections", 64, "simultaneous connections")
	only := fs.String("only", "", "comma-separated scenario names to run (default all)")
	idle := fs.Int("idle", 8000, "idle connections for the memory-per-connection measurement (Linux only; 0 turns it off; below a few thousand the figure is noise)")
	fs.StringVar(&phpCGI, "php-cgi", "", "path of a real php-cgi: adds the php-real scenario (4 processes started by LOTUS)")
	jsonOut := fs.String("json", "", "write the results to this file as JSON")
	vs := fs.String("vs", "", "compare LOTUS with other servers on the same machine: nginx, apache or nginx,apache (see docs/benchmarks.md)")
	nginxBin := fs.String("nginx", "", "the nginx program for -vs (default: the one on PATH)")
	apacheBin := fs.String("apache", "", "the Apache program (apache2 or httpd) for -vs (default: the one on PATH)")
	apacheMods := fs.String("apache-modules", "", "the folder of Apache's modules for -vs (default: looked for in the usual places)")
	repeats := fs.Int("repeats", 3, "-vs: how many times each scenario is measured on each server (the median is reported)")
	baseline := fs.String("baseline", "", "compare with the results in this JSON file and fail on a regression")
	maxMem := fs.Float64("max-mem-rise", 50, "regression limit: percent more memory per idle connection than the baseline")
	maxDrop := fs.Float64("max-rps-drop", 25, "regression limit: percent less requests per second than the baseline")
	maxRise := fs.Float64("max-p99-rise", 50, "regression limit: percent more p99 latency than the baseline")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *lotus == "" {
		fmt.Fprintln(stderr, "bench: -lotus is required (build it first: go build -o bin/lotus ./cmd/lotus)")
		return 1
	}
	exe, err := filepath.Abs(*lotus)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	if *vs != "" {
		return runVS(vsOptions{
			Lotus: exe, Servers: strings.Split(*vs, ","), Nginx: *nginxBin, Apache: *apacheBin, ApacheModules: *apacheMods,
			Connections: *conns, Duration: *duration, Warmup: *warmup, Repeats: *repeats, PHPCGI: phpCGI, JSON: *jsonOut,
		}, stdout, stderr)
	}
	env, err := startEnv(exe)
	if err != nil {
		fmt.Fprintln(stderr, "bench:", err)
		return 1
	}
	defer env.stop()

	want := map[string]bool{}
	for _, n := range strings.Split(*only, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}
	rep := Report{Machine: machine(exe), Connections: *conns, DurationSeconds: duration.Seconds()}
	fmt.Fprintf(stdout, "%-14s %10s %10s %10s %10s %10s %8s\n", "scenario", "req/s", "p50 ms", "p90 ms", "p99 ms", "MB/s", "errors")
	for _, sc := range scenarios {
		if len(want) > 0 && !want[sc.Name] {
			continue
		}
		if sc.NeedsPHP && phpCGI == "" {
			continue
		}
		base := env.baseURL
		if sc.Secure {
			base = env.tlsURL
		}
		before, _ := scrapeGC(env.metrics)
		res := measure(base, sc, *conns, *warmup, *duration)
		if after, ok := scrapeGC(env.metrics); ok {
			res.GCCycles, res.GCAvgPauseMs, res.GCMaxPauseMs = before.delta(after)
		}
		rep.Results = append(rep.Results, res)
		fmt.Fprintf(stdout, "%-14s %10.0f %10.2f %10.2f %10.2f %10.1f %8d\n", res.Name, res.RPS, res.P50ms, res.P90ms, res.P99ms, res.MBps, res.Errors)
	}
	code := 0
	if *idle > 0 && (len(want) == 0 || want["idle"]) && runtime.GOOS == "linux" {
		{
			fmt.Fprintf(stdout, "\n%-14s %12s %12s %12s %14s\n", "idle memory", "connections", "before KiB", "after KiB", "KiB per conn")
			for _, t := range []struct {
				name   string
				secure bool
			}{{"idle-http", false}, {"idle-tls", true}} {
				// A fresh server for each, so memory the first one freed
				// but the runtime still holds is not counted in the second.
				fresh, err := startEnv(exe)
				if err != nil {
					fmt.Fprintln(stderr, "bench:", err)
					code = 2
					continue
				}
				m, err := idleMemory(fresh, t.name, t.secure, *idle)
				fresh.stop()
				if err != nil {
					fmt.Fprintf(stderr, "bench: %s: %v\n", t.name, err)
					code = 2
					continue
				}
				rep.Memory = append(rep.Memory, m)
				fmt.Fprintf(stdout, "%-14s %12d %12d %12d %14.1f\n", m.Name, m.Connections, m.BaseKiB, m.HeldKiB, m.PerConnKiB)
			}
		}
	}
	if *jsonOut != "" {
		data, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*jsonOut, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	for _, r := range rep.Results {
		if r.Errors > 0 {
			fmt.Fprintf(stderr, "bench: %s had %d errors; its numbers are not trustworthy\n", r.Name, r.Errors)
			code = 2
		}
	}
	if *baseline != "" {
		data, err := os.ReadFile(*baseline)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var base Report
		if err := json.Unmarshal(data, &base); err != nil {
			fmt.Fprintf(stderr, "bench: %s: %v\n", *baseline, err)
			return 1
		}
		problems := Compare(base, rep, *maxDrop, *maxRise)
		problems = append(problems, CompareMemory(base, rep, *maxMem)...)
		for _, p := range problems {
			fmt.Fprintln(stderr, "regression:", p)
		}
		if len(problems) > 0 {
			code = 3
		} else {
			fmt.Fprintln(stdout, "no regression against", *baseline)
		}
	}
	return code
}

// ---- the thing being measured ----

type env struct {
	baseURL string
	tlsURL  string
	cmd     *exec.Cmd
	backend *http.Server
	fcgi    net.Listener
	dir     string
	metrics string // URL of the server's metrics page (loopback)

	// What the comparison with other servers (vs.go) serves the same way: the web root, the certificate and the stub
	// backend's port.
	www, certPath, keyPath string
	backendPort            int
}

func (e *env) stop() {
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
		_, _ = e.cmd.Process.Wait()
	}
	if e.fcgi != nil {
		_ = e.fcgi.Close()
	}
	if e.backend != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = e.backend.Shutdown(ctx)
	}
	if e.dir != "" {
		_ = os.RemoveAll(e.dir)
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// startEnv writes the files the scenarios use, starts a stub backend and the
// lotus program, and waits until it answers.
func startEnv(exe string) (*env, error) {
	e := &env{}
	dir, err := os.MkdirTemp("", "lotus-bench-")
	if err != nil {
		return nil, err
	}
	e.dir = dir
	www := filepath.Join(dir, "www")
	if err := os.MkdirAll(www, 0o755); err != nil {
		return nil, err
	}
	files := map[string][]byte{
		"small.txt":      []byte(strings.Repeat("x", 1024)),
		"medium.bin":     pseudoRandom(100 << 10),
		"hello.php":      []byte("<?php // never run: the FastCGI stub answers\n"),
		"real/hello.php": []byte("<?php echo str_repeat('b', 1024);\n"),
		"text.txt":       []byte(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 2300)), // about 100 KB
	}
	for n, b := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(www, n)), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(www, n), b, 0o644); err != nil {
			return nil, err
		}
	}

	bp, err := freePort()
	if err != nil {
		return nil, err
	}
	payload := []byte(strings.Repeat("b", 1024))
	e.backend = &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", bp), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			wsEcho(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = w.Write(payload)
	})}
	bl, err := net.Listen("tcp", e.backend.Addr)
	if err != nil {
		e.stop()
		return nil, err
	}
	go func() { _ = e.backend.Serve(bl) }()

	// A FastCGI responder in this process stands in for PHP: it measures
	// LOTUS's side of FastCGI (script lookup, parameters, connections), not PHP.
	fl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.stop()
		return nil, err
	}
	e.fcgi = fl
	go func() {
		_ = fcgi.Serve(fl, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(payload)
		}))
	}()

	port, err := freePort()
	if err != nil {
		e.stop()
		return nil, err
	}
	tport, err := freePort()
	if err != nil {
		e.stop()
		return nil, err
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := writeCert(certPath, keyPath, secureHost); err != nil {
		e.stop()
		return nil, err
	}
	realBackend, realRoute := "", ""
	if phpCGI != "" {
		realBackend = fmt.Sprintf("    php_backend \"real-php\" {\n        command %q\n        processes 4\n    }\n", filepath.ToSlash(phpCGI))
		realRoute = "        route ~ '^/real/.*\\.php' {\n            php \"real-php\"\n        }\n"
	}
	mport, err := freePort()
	if err != nil {
		e.stop()
		return nil, err
	}
	e.metrics = fmt.Sprintf("http://127.0.0.1:%d/metrics", mport)
	e.www, e.certPath, e.keyPath, e.backendPort = www, certPath, keyPath, bp
	cfg := fmt.Sprintf(`lotus_config_version 1

server {
    listen "http" {
        address "127.0.0.1:%d"
    }
    listen "https" {
        address "127.0.0.1:%d"
        protocol https
        http3 true
    }
    control {
        socket %q
    }
    metrics {
        address "127.0.0.1:%d"
    }
    php_backend "bench-php" {
        fastcgi_pass %q
    }
%s    upstream "stub" {
        backend "http://127.0.0.1:%d"
    }
    cache "c" {
        max_size 64mib
    }
    compression {
        algorithms [ "gzip" ]
        types [ "text/plain" ]
        min_size 1kib
    }
    site "bench.test" {
        root %q
        tls off
        listeners [ "http" ]
        route = "/ping" {
            return 200 "ok"
        }
%s        route ~ '\.php(/|$)' {
            php "bench-php"
        }
        route "/proxy/" {
            proxy "stub"
        }
        route "/cached/" {
            proxy "stub"
            cache "c" {
                ttl 1m
            }
        }
    }
    site %q {
        root %q
        tls manual
        certificate %q
        certificate_key %q
        listeners [ "https" ]
        route = "/ping" {
            return 200 "ok"
        }
    }
}
`, port, tport, filepath.ToSlash(filepath.Join(dir, "control.sock")), mport, fl.Addr().String(), realBackend, bp, filepath.ToSlash(www), realRoute,
		secureHost, filepath.ToSlash(www), filepath.ToSlash(certPath), filepath.ToSlash(keyPath))
	cfgPath := filepath.Join(dir, "bench.conf")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		e.stop()
		return nil, err
	}
	e.cmd = exec.Command(exe, "start", "-config", cfgPath)
	e.cmd.Stdout, e.cmd.Stderr = io.Discard, io.Discard
	if err := e.cmd.Start(); err != nil {
		e.stop()
		return nil, fmt.Errorf("cannot start %s: %w", exe, err)
	}
	e.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	e.tlsURL = fmt.Sprintf("https://127.0.0.1:%d", tport)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, e.baseURL+"/ping", nil)
		req.Host = "bench.test"
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return e, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.stop()
	return nil, fmt.Errorf("%s did not answer within 10 seconds", exe)
}

// writeCert writes a self-signed certificate and its key for name.
func writeCert(certPath, keyPath, name string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
}

// pseudoRandom returns n bytes that don't compress, the same every run.
func pseudoRandom(n int) []byte {
	b := make([]byte, n)
	x := uint64(88172645463325252)
	for i := range b {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		b[i] = byte(x)
	}
	return b
}

func machine(exe string) Machine {
	m := Machine{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Go: runtime.Version()}
	if out, err := exec.Command(exe, "version").Output(); err == nil {
		m.Lotus = strings.TrimSpace(string(out))
	}
	return m
}
