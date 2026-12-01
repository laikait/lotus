package server

import "testing"

// The helpers of the security tests are code too: a panic or a wrong answer here would make an attack test pass or
// fail for the wrong reason.

func TestRawFramingHelpers(t *testing.T) {
	// requestLen: whole requests, incomplete ones, and lengths that must never make it panic.
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"no head yet":              {"POST / HTTP/1.1\r\nHost: a\r\n", 0},
		"a head with no body":      {"GET / HTTP/1.1\r\nHost: a\r\n\r\n", 27},
		"a body by length":         {"POST / HTTP/1.1\r\nContent-Length: 2\r\n\r\nhi", 40},
		"a body not here yet":      {"POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\nhi", 0},
		"a chunked body":           {"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nhi\r\n0\r\n\r\n", 59},
		"an empty chunked body":    {"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", 52},
		"negative length":          {"POST / HTTP/1.1\r\nContent-Length: -500\r\n\r\n", 0},
		"length that is no number": {"POST / HTTP/1.1\r\nContent-Length: 1e3\r\n\r\n", 0},
		"an enormous length":       {"POST / HTTP/1.1\r\nContent-Length: 99999999999999999999\r\n\r\n", 0},
		"two requests, the first":  {"GET / HTTP/1.1\r\nHost: a\r\n\r\nGET /two HTTP/1.1\r\nHost: a\r\n\r\n", 27},
	} {
		if got := requestLen([]byte(tc.raw)); got != tc.want {
			t.Errorf("requestLen(%s) = %d, want %d", name, got, tc.want)
		}
	}

	// requestHeads walks every request and returns what cannot be cut as one more head; it must end.
	heads := requestHeads([]byte("GET /a HTTP/1.1\r\nHost: a\r\n\r\nPOST /b HTTP/1.1\r\nContent-Length: -9\r\n\r\nGET /c HTTP/1.1\r\n\r\n"))
	wantHeads := []string{
		"GET /a HTTP/1.1\r\nHost: a",
		"POST /b HTTP/1.1\r\nContent-Length: -9",
		"GET /c HTTP/1.1",
	}
	if len(heads) != len(wantHeads) {
		t.Fatalf("requestHeads found %d heads, want %d: %q", len(heads), len(wantHeads), heads)
	}
	for i := range wantHeads {
		if heads[i] != wantHeads[i] {
			t.Errorf("head %d = %q, want %q", i, heads[i], wantHeads[i])
		}
	}
	if len(requestHeads(nil)) != 0 {
		t.Error("requestHeads of nothing")
	}

	// ambiguousFraming
	for head, want := range map[string]bool{
		"POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 4":                             false,
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked":                               false,
		"POST / HTTP/1.1\r\nContent-Length: 4\r\nTransfer-Encoding: chunked":          true,
		"POST / HTTP/1.1\r\nContent-Length: 4\r\nContent-Length: 4":                   true,
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\nTransfer-Encoding: chunked": true,
		"POST / HTTP/1.1\r\nTransfer-Encoding: chunked, identity":                     true,
		"POST / HTTP/1.1\r\nTransfer-Encoding: gzip, chunked":                         true,
		"POST / HTTP/1.1\r\nTransfer-Encoding:\tchunked":                              false,
	} {
		if got := ambiguousFraming(head); got != want {
			t.Errorf("ambiguousFraming(%q) = %v, want %v", head, got, want)
		}
	}

	// connectionHasClose
	for head, want := range map[string]bool{
		"HTTP/1.1 400 Bad Request\r\nConnection: close":             true,
		"HTTP/1.1 400 Bad Request\r\nconnection: Keep-Alive, Close": true,
		"HTTP/1.1 400 Bad Request\r\nConnection: closer":            false,
		"HTTP/1.1 400 Bad Request\r\nContent-Length: 3":             false,
		"HTTP/1.1 400 Bad Request\r\nX-Connection: close":           false,
	} {
		if got := connectionHasClose(head); got != want {
			t.Errorf("connectionHasClose(%q) = %v, want %v", head, got, want)
		}
	}
}
