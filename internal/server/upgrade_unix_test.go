//go:build unix

package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"github.com/laikait/lotus/internal/handoff"
)

// handOver exports the sockets of h for a new server, as a binary upgrade does.
func handOver(t *testing.T, h *harness) *handoff.Inherited {
	t.Helper()
	ex, err := h.srv.ExportSockets()
	if err != nil {
		t.Fatal(err)
	}
	manifest, files, err := handoff.Encode(ex, 3)
	if err != nil {
		t.Fatal(err)
	}
	in, err := handoff.Open(manifest, files, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(in.Close)
	return in
}

func TestUpgradeNewServerTakesTheSockets(t *testing.T) {
	old := listenersConfig(docroot(t, "old"), "http", "other")
	old.Metrics = &model.Metrics{Address: "127.0.0.1:0", Path: "/metrics"}
	old.Listeners[1].Address = freeAddr(t) // two listeners on "127.0.0.1:0" could not be told apart by address
	h1 := start(t, old)
	addr, other, metrics := h1.addr("http"), h1.addr("other"), h1.srv.MetricsAddr().String()
	in := handOver(t, h1)

	// The new configuration renames "http" (same address: it keeps the socket), drops "other" and keeps metrics.
	next := listenersConfig(docroot(t, "new"), "web")
	next.Metrics = &model.Metrics{Address: "127.0.0.1:0", Path: "/metrics"}
	h2 := start(t, next, func(o *Options) { o.Inherited = in })
	if got := h2.addr("web"); got != addr {
		t.Fatalf("the renamed listener is on %s, the old one was on %s", got, addr)
	}
	if got := h2.srv.MetricsAddr().String(); got != metrics {
		t.Errorf("metrics moved from %s to %s", metrics, got)
	}
	if rest := in.Remaining(); len(rest) != 1 || rest[0].Name != "other" {
		t.Errorf("sockets left over: %v", rest)
	}
	in.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h1.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ { // every connection now reaches the new server
		if got := bodyOf(t, "http://"+addr, "a.test"); got != "new" {
			t.Fatalf("after the old server stopped: %q", got)
		}
	}
	waitUnreachable(t, other) // nobody took it: it is closed
	r, err := http.Get("http://" + metrics + "/metrics")
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("metrics: %v %v", r, err)
	}
	r.Body.Close()
}

func TestUpgradeHTTP3PauseResume(t *testing.T) {
	cfg, cert := h3Config(t)
	h := start(t, cfg)
	if _, body, err := h3Get(t, h3Client(t, h, cert), "/"); err != nil || body != "hello over h3" {
		t.Fatalf("before: %q %v", body, err)
	}
	resume, _, err := h.srv.PauseHTTP3(100 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	c := h3Client(t, h, cert)
	c.Timeout = 700 * time.Millisecond
	if _, _, err := h3Get(t, c, "/"); err == nil {
		t.Error("HTTP/3 answered while paused")
	}
	if err := resume(); err != nil {
		t.Fatal(err)
	}
	if _, body, err := h3Get(t, h3Client(t, h, cert), "/"); err != nil || body != "hello over h3" {
		t.Fatalf("after resume: %q %v", body, err)
	}
	select {
	case err := <-h.srv.Errors():
		t.Errorf("the pause was reported as a failure: %v", err)
	default:
	}
}

func TestUpgradeHTTP3MovesToTheNewServer(t *testing.T) {
	cfg, cert := h3Config(t)
	h1 := start(t, cfg)
	in := handOver(t, h1)
	_, release, err := h1.srv.PauseHTTP3(100 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	next, _ := h3Config(t)
	next.Sites[0].Certificate, next.Sites[0].CertificateKey = cert.certPath, cert.keyPath
	next.Sites[0].Root = docroot(t, "new over h3")
	h2 := start(t, next, func(o *Options) { o.Inherited = in })
	if h2.addr("https") != h1.addr("https") {
		t.Fatalf("the new server is on %s, the old one on %s", h2.addr("https"), h1.addr("https"))
	}
	if _, body, err := h3Get(t, h3Client(t, h2, cert), "/"); err != nil || body != "new over h3" {
		t.Fatalf("HTTP/3 after the handover: %q %v", body, err)
	}
}
