package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

// While a process winds down after a binary upgrade, HTTP/1 answers close their connection and HTTP/2 connections get
// GOAWAY, so that clients open their next connection to the new process.
func TestHandoverAnswersCloseTheirConnections(t *testing.T) {
	cert := validCert(t, "a.test")
	h := start(t, tlsConfig(t, "1.2", manualSite(t, "a.test", "secure-a", cert)))
	for _, h2 := range []bool{true, false} {
		client := httpsClient(t, "a.test", cert)
		client.Transport.(*http.Transport).ForceAttemptHTTP2 = h2
		get := func() (reused bool, resp *http.Response) {
			t.Helper()
			trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}
			req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace),
				"GET", "https://"+h.addr("https")+"/", nil)
			resp, err := client.Do(req)
			must(t, err)
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || (resp.ProtoMajor == 2) != h2 {
				t.Fatalf("h2=%v: %d %s", h2, resp.StatusCode, resp.Proto)
			}
			return reused, resp
		}
		get()
		if reused, _ := get(); !reused {
			t.Fatalf("h2=%v: the connection was not kept before the handover", h2)
		}
		h.srv.handingOver.Store(true)
		if _, resp := get(); !h2 && !resp.Close {
			t.Errorf("HTTP/1.1: the answer during the handover does not close the connection")
		}
		time.Sleep(100 * time.Millisecond) // the GOAWAY frame reaches the client
		if reused, _ := get(); reused {
			t.Errorf("h2=%v: the next request reused the connection of the process that winds down", h2)
		}
		h.srv.handingOver.Store(false)
		client.CloseIdleConnections()
	}
}

// closeIdle and a request arriving on the same idle connection: either the request is seen first (the connection is
// left alone) or closeIdle is (the request is not run, so nothing happens without an answer).
func TestCloseIdleAndAnArrivingRequest(t *testing.T) {
	tr := newConnTracker(nil)
	a, b := net.Pipe()
	defer b.Close()
	ctx := tr.connContext(context.Background(), a)
	tr.hook(a, http.StateNew)
	tr.hook(a, http.StateActive)
	if !served(ctx) {
		t.Fatal("a request on a new connection was refused")
	}
	tr.hook(a, http.StateIdle)

	tr.closeIdle(time.Minute) // the connection is idle and has had a request: closed and marked retiring
	if _, err := a.Write([]byte("x")); err == nil {
		t.Error("closeIdle did not close the idle connection")
	}
	tr.hook(a, http.StateActive) // net/http had already read the next request
	if served(ctx) {
		t.Error("a request on a connection closeIdle closed was run")
	}
	tr.hook(a, http.StateClosed) // net/http finds the connection closed

	// The other order: the request is reported first, closeIdle leaves the connection alone.
	c, d := net.Pipe()
	defer c.Close()
	defer d.Close()
	ctx2 := tr.connContext(context.Background(), c)
	tr.hook(c, http.StateNew)
	tr.hook(c, http.StateActive)
	served(ctx2)
	tr.hook(c, http.StateIdle)
	tr.hook(c, http.StateActive)
	tr.closeIdle(time.Minute)
	if !served(ctx2) {
		t.Error("an active request was refused")
	}
	go func() { _, _ = io.ReadAll(d) }()
	if _, err := c.Write([]byte("x")); err != nil {
		t.Errorf("closeIdle closed an active connection: %v", err)
	}
	if n := tr.busy(time.Second); n != 1 {
		t.Errorf("busy = %d, want 1 (the active connection)", n)
	}
}

// Go's HTTP/2 server reports a new connection idle right after its preface, before its first request: closeIdle
// leaves it alone, and busy counts it, until its first request arrives or the grace has passed.
func TestCloseIdleSparesAFreshHTTP2Connection(t *testing.T) {
	tr := newConnTracker(nil)
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	tr.connContext(context.Background(), a)
	tr.hook(a, http.StateNew)
	tr.hook(a, http.StateActive)
	tr.hook(a, http.StateIdle)
	tr.closeIdle(time.Minute)
	go func() { _, _ = io.ReadAll(b) }()
	if _, err := a.Write([]byte("x")); err != nil {
		t.Fatalf("closeIdle closed a connection that has not sent its first request: %v", err)
	}
	if n := tr.busy(time.Minute); n != 1 {
		t.Errorf("busy = %d, want 1", n)
	}
	time.Sleep(20 * time.Millisecond)
	if n := tr.busy(10 * time.Millisecond); n != 0 {
		t.Errorf("after the grace busy = %d, want 0", n)
	}
	tr.closeIdle(10 * time.Millisecond)
	if _, err := a.Write([]byte("x")); err == nil {
		t.Error("closeIdle left the connection open after the grace")
	}
}

// A request on a connection that closeIdle has taken, but not yet closed, gets no answer at all: the handler aborts.
func TestARetiredRequestGetsNoAnswer(t *testing.T) {
	cfg := baseConfig(siteConf("a.test", docroot(t, "hello")))
	h := start(t, cfg)
	conn, err := net.Dial("tcp", h.addr("http"))
	must(t, err)
	defer conn.Close()
	req := "GET / HTTP/1.1\r\nHost: a.test\r\n\r\n"
	_, err = conn.Write([]byte(req))
	must(t, err)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	must(t, err)
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	// The connection is idle now. Retire it without closing it (closeIdle preempted after its CAS).
	deadline := time.Now().Add(2 * time.Second)
	for {
		retired := false
		h.srv.tracker.conns.Range(func(_, v any) bool {
			if v.(*connInfo).state.CompareAndSwap(int32(http.StateIdle), stateRetiring) {
				retired = true
			}
			return true
		})
		if retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the connection never became idle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, err = conn.Write([]byte(req))
	must(t, err)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if resp, err := http.ReadResponse(br, nil); err == nil {
		t.Errorf("a retired request was answered: %s", resp.Status)
	}
}

// Once a shutdown has begun, a reload (one that was waiting for the reload lock) changes nothing: it could otherwise
// add a listener after the shutdown took its list of them.
func TestReloadAfterShutdownBeganIsRefused(t *testing.T) {
	cfg := baseConfig(siteConf("a.test", docroot(t, "hello")))
	h := start(t, cfg)
	if err := h.srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Reload(cfg); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Errorf("reload after shutdown: %v", err)
	}
	if _, err := h.srv.ReopenLogs(); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Errorf("log reopen after shutdown: %v", err)
	}
}
