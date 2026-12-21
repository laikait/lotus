package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The WebSocket client and the echo backend agree with each other and with the RFC's example accept value.
func TestWebSocketEcho(t *testing.T) {
	if got := wsAccept("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("accept value %q (RFC 6455 section 1.3 gives s3pPLMBiTxaQ9kYGzzhZRbK+xOo=)", got)
	}
	s := httptest.NewServer(http.HandlerFunc(wsEcho))
	defer s.Close()
	conn, br, err := wsDial(strings.TrimPrefix(s.URL, "http://"), "x.test", "/ws")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, n := range []int{0, 1, 100, 125} {
		msg := []byte(strings.Repeat("a", n))
		if err := wsWrite(conn, 0x1, msg, true); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		op, p, err := wsRead(br)
		if err != nil || op != 0x1 || string(p) != string(msg) {
			t.Fatalf("%d bytes: op %d len %d err %v", n, op, len(p), err)
		}
	}
	if wsWrite(conn, 0x1, make([]byte, 126), true) == nil {
		t.Error("a message the tool can't read back was written")
	}
	// A server that does not complete the handshake is an error, not a measurement.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("no")) }))
	defer plain.Close()
	if c, _, err := wsDial(strings.TrimPrefix(plain.URL, "http://"), "x.test", "/ws"); err == nil {
		c.Close()
		t.Error("a plain 200 was taken for a WebSocket")
	}
}
