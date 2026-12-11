package server

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// twoListeners is a configuration with the given listener names, each on a free port, and one site on all of them.
func listenersConfig(root string, names ...string) *model.Config {
	cfg := baseConfig(siteConf("a.test", root, names...))
	cfg.Listeners = nil
	for _, n := range names {
		cfg.Listeners = append(cfg.Listeners, model.Listener{Name: n, Address: "127.0.0.1:0"})
	}
	return cfg
}

// reachable reports whether something accepts connections on addr.
func reachable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// freeAddr is a loopback address that nothing listens on now.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func waitUnreachable(t *testing.T, addr string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if !reachable(addr) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("%s still accepts connections", addr)
}

func TestReloadAddsAListener(t *testing.T) {
	root := docroot(t, "x")
	h := start(t, listenersConfig(root, "http"))
	first := h.addr("http")

	if err := h.srv.Reload(listenersConfig(root, "http", "extra")); err != nil {
		t.Fatalf("a new listener is a reload, not a restart: %v", err)
	}
	if got := h.addr("http"); got != first {
		t.Errorf("the listener that did not change moved: %s -> %s", first, got)
	}
	extra := h.addr("extra")
	if extra == "" || extra == "<nil>" {
		t.Fatalf("the new listener has no address: %q", extra)
	}
	for _, a := range []string{first, extra} {
		if got := bodyOf(t, "http://"+a, "a.test"); got != "x" {
			t.Errorf("%s answered %q", a, got)
		}
	}
	select {
	case err := <-h.srv.Errors():
		t.Errorf("a failure was reported: %v", err)
	default:
	}
}

func TestReloadRemovesAListenerAndLetsRunningRequestsFinish(t *testing.T) {
	root := docroot(t, "x")
	// A file much bigger than the socket buffers: while the client does not read, the server is still sending it, so
	// the request is running.
	const size = 64 << 20
	f, err := os.Create(filepath.Join(root, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()

	h := start(t, listenersConfig(root, "http", "gone"))
	gone := h.addr("gone")

	req, _ := http.NewRequest("GET", "http://"+gone+"/big.bin", nil)
	req.Host = "a.test"
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}

	if err := h.srv.Reload(listenersConfig(root, "http")); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.srv.Addrs()["gone"]; ok {
		t.Error("the removed listener is still listed")
	}
	waitUnreachable(t, gone) // it accepts no new connections

	// The running request finishes: the whole file arrives.
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil || n != size-1 {
		t.Errorf("the running request got %d more bytes, want %d: %v", n, size-1, err)
	}
	if got := bodyOf(t, "http://"+h.addr("http"), "a.test"); got != "x" {
		t.Errorf("the listener that stayed answered %q", got)
	}
	select {
	case err := <-h.srv.Errors():
		t.Errorf("closing a removed listener was reported as a failure: %v", err)
	default:
	}
}

func TestReloadChangesAListenerAddress(t *testing.T) {
	root := docroot(t, "x")
	h := start(t, listenersConfig(root, "http"))
	old := h.addr("http")

	cfg := listenersConfig(root, "http")
	cfg.Listeners[0].Address = "localhost:0" // another text, so another listener on another port
	if err := h.srv.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	now := h.addr("http")
	if now == old {
		t.Fatalf("the listener did not move: %s", now)
	}
	if got := bodyOf(t, "http://"+now, "a.test"); got != "x" {
		t.Errorf("the moved listener answered %q", got)
	}
	waitUnreachable(t, old)
}

func TestReloadRenamingAListenerKeepsItsPort(t *testing.T) {
	root := docroot(t, "x")
	addr := freeAddr(t)
	cfg := listenersConfig(root, "http")
	cfg.Listeners[0].Address = addr
	h := start(t, cfg)

	// Same address under another name: the new listener needs the port of the old one.
	cfg2 := listenersConfig(root, "web")
	cfg2.Listeners[0].Address = addr
	if err := h.srv.Reload(cfg2); err != nil {
		t.Fatalf("the port should be handed over: %v", err)
	}
	if got := bodyOf(t, "http://"+addr, "a.test"); got != "x" {
		t.Errorf("after the hand-over %q", got)
	}
	if _, ok := h.srv.Addrs()["http"]; ok {
		t.Error("the old name is still listed")
	}
}

func TestReloadThatCannotBindKeepsEverythingRunning(t *testing.T) {
	root := docroot(t, "x")
	addr := freeAddr(t)
	cfg := listenersConfig(root, "http")
	cfg.Listeners[0].Address = addr
	h := start(t, cfg)

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	// A rename that needs the port of the old listener, plus a listener that can't be bound: the old one comes back.
	cfg2 := listenersConfig(root, "web", "taken")
	cfg2.Listeners[0].Address = addr
	cfg2.Listeners[1].Address = busy.Addr().String()
	err = h.srv.Reload(cfg2)
	if err == nil || !strings.Contains(err.Error(), "taken") {
		t.Fatalf("err = %v, want a bind failure naming the listener", err)
	}
	if got := bodyOf(t, "http://"+addr, "a.test"); got != "x" {
		t.Errorf("the old listener does not answer after the failed reload: %q", got)
	}
	if got := h.srv.Addrs()["http"]; got == nil || got.String() != addr {
		t.Errorf("the old listener is not listed again: %v", got)
	}
	if _, ok := h.srv.Addrs()["taken"]; ok {
		t.Error("the listener that failed is listed")
	}
	// The server is still usable: a good reload works.
	if err := h.srv.Reload(listenersConfig(root, "http")); err != nil {
		t.Errorf("a good reload after the failed one: %v", err)
	}
}

// A reload that makes the ACME manager and then fails must not leave the manager behind.
func TestFailedReloadLeavesNoACMEManager(t *testing.T) {
	root := docroot(t, "x")
	h := start(t, listenersConfig(root, "http"))
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	cfg := listenersConfig(root, "http", "taken")
	cfg.Listeners[1].Address = busy.Addr().String()
	cfg.Sites[0].TLS = model.TLSAutomatic
	cfg.TLS.ACME = &model.ACME{Email: "admin@example.test", Storage: filepath.Join(t.TempDir(), "certs")}
	if err := h.srv.Reload(cfg); err == nil {
		t.Fatal("the reload should fail: one listener cannot be bound")
	}
	if h.srv.acmeManager() != nil {
		t.Error("the failed reload left an ACME manager installed")
	}
}

// A metrics listener that appears is not opened by a reload (that needs a restart); the reload does not fail for it,
// and nothing new listens.
func TestReloadDoesNotOpenAMetricsListener(t *testing.T) {
	root := docroot(t, "x")
	h := start(t, listenersConfig(root, "http"))
	cfg := listenersConfig(root, "http")
	cfg.Metrics = &model.Metrics{Address: "127.0.0.1:0", Path: "/metrics"}
	if err := h.srv.Reload(cfg); err != nil {
		t.Fatalf("the reload failed: %v", err)
	}
	if p := h.srv.PendingRestart(cfg); len(p) != 1 || !strings.Contains(p[0], "metrics") {
		t.Errorf("pending = %v", p)
	}
	if h.srv.metrics != nil {
		t.Error("a reload opened the metrics listener")
	}
}
