package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// env is the server under test, a stub backend and the files they use.
type env struct {
	baseURL    string
	metricsURL string
	control    string
	exe        string
	cmd        *exec.Cmd
	exited     chan error // receives once, when the server process ends
	backend    *http.Server
	dir        string
}

func (e *env) stop() {
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
		if e.exited != nil {
			<-e.exited
		}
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

// startEnv makes the environment, trying again when a port that was free a
// moment ago has been taken (a port is chosen, released and only then used by
// the server, so another program can win the race).
func startEnv(ctx context.Context, exe string) (*env, error) {
	var err error
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		var e *env
		if e, err = startEnvOnce(ctx, exe); err == nil {
			return e, nil
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, err
}

// startEnvOnce writes the files the load uses, starts a stub backend and the
// lotus program (with a metrics listener on loopback), and waits until it
// answers.
func startEnvOnce(ctx context.Context, exe string) (*env, error) {
	e := &env{exe: exe}
	dir, err := os.MkdirTemp("", "lotus-soak-")
	if err != nil {
		return nil, err
	}
	e.dir = dir
	fail := func(err error) (*env, error) { e.stop(); return nil, err }

	www := filepath.Join(dir, "www")
	if err := os.MkdirAll(www, 0o755); err != nil {
		return fail(err)
	}
	files := map[string][]byte{
		"small.txt": []byte(strings.Repeat("x", 1024)),
		"large.bin": pseudoRandom(256 << 10),
		"text.txt":  []byte(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 2300)),
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(www, n), b, 0o644); err != nil {
			return fail(err)
		}
	}

	bp, err := freePort()
	if err != nil {
		return fail(err)
	}
	payload := []byte(strings.Repeat("b", 2048))
	e.backend = &http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", bp), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		// A short lifetime, so entries expire and are replaced all the time.
		w.Header().Set("Cache-Control", "max-age=5")
		_, _ = w.Write(payload)
	})}
	bl, err := net.Listen("tcp", e.backend.Addr)
	if err != nil {
		return fail(err)
	}
	go func() { _ = e.backend.Serve(bl) }()

	port, err := freePort()
	for i := 0; err == nil && port == bp; i++ {
		if i >= 20 {
			return fail(errors.New("cannot find three different free ports"))
		}
		port, err = freePort()
	}
	if err != nil {
		return fail(err)
	}
	mport, err := freePort()
	for i := 0; err == nil && (mport == port || mport == bp); i++ {
		if i >= 20 {
			return fail(errors.New("cannot find three different free ports"))
		}
		mport, err = freePort()
	}
	if err != nil {
		return fail(err)
	}
	e.control = filepath.Join(dir, "control.sock")
	cfg := fmt.Sprintf(`lotus_config_version 1

server {
    listen "http" {
        address "127.0.0.1:%d"
    }
    control {
        socket %q
    }
    metrics {
        address "127.0.0.1:%d"
    }
    upstream "stub" {
        backend "http://127.0.0.1:%d"
    }
    cache "c" {
        max_size 16mib
    }
    compression {
        algorithms [ "gzip" ]
        types [ "text/plain" ]
        min_size 1kib
    }
    site "soak.test" {
        root %q
        tls off
        route = "/ping" {
            return 200 "ok"
        }
        route "/proxy/" {
            proxy "stub"
        }
        route "/cached/" {
            proxy "stub"
            cache "c" {
                ttl 5s
            }
        }
    }
}
`, port, filepath.ToSlash(e.control), mport, bp, filepath.ToSlash(www))
	cfgPath := filepath.Join(dir, "soak.conf")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		return fail(err)
	}
	e.cmd = exec.Command(exe, "start", "-config", cfgPath)
	e.cmd.Stdout, e.cmd.Stderr = io.Discard, io.Discard
	if err := e.cmd.Start(); err != nil {
		return fail(fmt.Errorf("cannot start %s: %w", exe, err))
	}
	e.exited = make(chan error, 1)
	go func() { e.exited <- e.cmd.Wait() }()
	e.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	e.metricsURL = fmt.Sprintf("http://127.0.0.1:%d/metrics", mport)

	// Every request below ends with the 15 s deadline or with Ctrl-C, whichever
	// comes first.
	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for startCtx.Err() == nil {
		select {
		case err := <-e.exited:
			e.exited <- err
			return fail(fmt.Errorf("%s stopped while starting: %v", exe, err))
		default:
		}
		req, _ := http.NewRequestWithContext(startCtx, http.MethodGet, e.baseURL+"/ping", nil)
		req.Host = "soak.test"
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if resp.StatusCode == 200 {
				if _, err := scrape(startCtx, http.DefaultClient, e.metricsURL); err == nil {
					return e, nil
				}
			}
		}
		select {
		case <-startCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	return fail(fmt.Errorf("%s did not answer within 15 seconds", exe))
}

// reload asks the running server to reload its configuration, the way an
// operator does.
func (e *env) reload(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, e.exe, "reload", "--control", e.control).CombinedOutput()
	if err != nil {
		return fmt.Errorf("lotus reload: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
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
