package proxyproto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func newReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, MinBufferSize) }

// readAll reads a header from data and returns it with what is left after it.
func readAll(t *testing.T, data []byte) (Header, []byte, error) {
	t.Helper()
	br := newReader(bytes.NewReader(data))
	h, err := Read(br)
	rest, _ := io.ReadAll(br)
	return h, rest, err
}

func v2(cmd, famProto byte, body []byte) []byte {
	b := append([]byte{}, v2Sig...)
	b = append(b, 0x20|cmd, famProto, 0, 0)
	binary.BigEndian.PutUint16(b[14:16], uint16(len(body)))
	return append(b, body...)
}

func v2inet(src, dst [4]byte, sp, dp uint16, tlvs []byte) []byte {
	body := append(append([]byte{}, src[:]...), dst[:]...)
	body = binary.BigEndian.AppendUint16(body, sp)
	body = binary.BigEndian.AppendUint16(body, dp)
	return v2(cmdProxy, famInet<<4|protoStream, append(body, tlvs...))
}

func TestV1(t *testing.T) {
	cases := []struct {
		in       string
		src, dst string
		local    bool
	}{
		{in: "PROXY TCP4 192.0.2.7 10.0.0.1 56324 443\r\n", src: "192.0.2.7:56324", dst: "10.0.0.1:443"},
		{in: "PROXY TCP6 2001:db8::7 2001:db8::1 1 65535\r\n", src: "[2001:db8::7]:1", dst: "[2001:db8::1]:65535"},
		{in: "PROXY TCP4 192.0.2.7 10.0.0.1 0 0\r\n", src: "192.0.2.7:0", dst: "10.0.0.1:0"},
		{in: "PROXY UNKNOWN\r\n", local: true},
		{in: "PROXY UNKNOWN ffff:f...f:ffff 1 2 3\r\n", local: true},
	}
	for _, c := range cases {
		h, rest, err := readAll(t, []byte(c.in+"GET / HTTP/1.1\r\n"))
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if string(rest) != "GET / HTTP/1.1\r\n" {
			t.Errorf("%q: left %q", c.in, rest)
		}
		if h.Version != 1 || h.Local != c.local {
			t.Errorf("%q: %+v", c.in, h)
		}
		if !c.local && (h.Source.String() != c.src || h.Destination.String() != c.dst) {
			t.Errorf("%q: source %v destination %v", c.in, h.Source, h.Destination)
		}
	}
}

func TestV1Refused(t *testing.T) {
	long := "PROXY TCP6 " + strings.Repeat("1", 100) + "\r\n"
	for _, in := range []string{
		"PROXY TCP4 192.0.2.7 10.0.0.1 56324 443\n",     // no CR
		"PROXY TCP4 192.0.2.7 10.0.0.1 56324 443 \r\n",  // trailing space
		"PROXY TCP4  192.0.2.7 10.0.0.1 56324 443\r\n",  // two spaces
		"PROXY TCP4 192.0.2.7 10.0.0.1 56324\r\n",       // a field missing
		"PROXY TCP4 2001:db8::7 10.0.0.1 1 2\r\n",       // family mismatch
		"PROXY TCP6 192.0.2.7 2001:db8::1 1 2\r\n",      // family mismatch
		"PROXY TCP4 192.0.2.7 10.0.0.1 65536 443\r\n",   // port out of range
		"PROXY TCP4 192.0.2.7 10.0.0.1 0443 443\r\n",    // leading zero
		"PROXY TCP4 192.0.2.7 10.0.0.1 +1 443\r\n",      // sign
		"PROXY TCP6 fe80::1%eth0 2001:db8::1 1 2\r\n",   // zone
		"PROXY UDP4 192.0.2.7 10.0.0.1 56324 443\r\n",   // not TCP
		"PROXY TCP4 192.0.2.007 10.0.0.1 56324 443\r\n", // not a canonical address
		"PROXY UNKNOWNX\r\n",                            // not UNKNOWN
		"PROXY \r\n",                                    // empty
		long,                                            // too long
	} {
		_, _, err := readAll(t, []byte(in+"GET /"))
		var pe *Error
		if !errors.As(err, &pe) {
			t.Errorf("%q: got %v, want a header error", in, err)
		}
	}
	for _, in := range []string{"GET / HTTP/1.1\r\n", "\x16\x03\x01", "PROXX", "proxy TCP4"} {
		if _, _, err := readAll(t, []byte(in)); !errors.Is(err, ErrNotProxy) {
			t.Errorf("%q: got %v, want ErrNotProxy", in, err)
		}
	}
}

func TestV1LongestLine(t *testing.T) {
	// The longest legal line (the worst case of the specification) is exactly 107 bytes.
	line := "PROXY UNKNOWN ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff 65535 65535\r\n"
	if len(line) != MaxV1Len {
		t.Fatalf("line is %d bytes", len(line))
	}
	if _, _, err := readAll(t, []byte(line)); err != nil {
		t.Fatal(err)
	}
}

func TestV2(t *testing.T) {
	tlvs := []byte{0x20, 0, 5, 1, 0, 0, 0, 0, 0x04, 0, 0} // PP2_TYPE_SSL (5 bytes), PP2_TYPE_NOOP (empty)
	in := v2inet([4]byte{192, 0, 2, 7}, [4]byte{10, 0, 0, 1}, 56324, 443, tlvs)
	h, rest, err := readAll(t, append(in, "\x16\x03\x01hello"...))
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != 2 || h.Local || h.Source.String() != "192.0.2.7:56324" || h.Destination.String() != "10.0.0.1:443" {
		t.Errorf("%+v", h)
	}
	if string(rest) != "\x16\x03\x01hello" {
		t.Errorf("left %q", rest)
	}

	body := make([]byte, 36)
	copy(body, netip.MustParseAddr("2001:db8::7").AsSlice())
	copy(body[16:], netip.MustParseAddr("2001:db8::1").AsSlice())
	binary.BigEndian.PutUint16(body[32:], 1)
	binary.BigEndian.PutUint16(body[34:], 443)
	h, _, err = readAll(t, v2(cmdProxy, famInet6<<4|protoStream, body))
	if err != nil || h.Source.String() != "[2001:db8::7]:1" || h.Destination.String() != "[2001:db8::1]:443" {
		t.Errorf("%+v %v", h, err)
	}

	// LOCAL ignores the body, whatever it holds; PROXY with UNSPEC carries no address.
	for _, in := range [][]byte{
		v2(cmdLocal, 0, nil),
		v2(cmdLocal, 0x31, []byte("anything at all")),
		v2(cmdProxy, 0x00, []byte{1, 2, 3}),
	} {
		h, rest, err := readAll(t, append(in, 'X'))
		if err != nil || !h.Local || string(rest) != "X" {
			t.Errorf("%x: %+v %v %q", in, h, err, rest)
		}
	}

	// The largest header allowed.
	big := v2inet([4]byte{1, 2, 3, 4}, [4]byte{5, 6, 7, 8}, 1, 2, append([]byte{0x04, 0x0f, 0xd5}, make([]byte, MaxV2Len-16-12-3)...))
	if len(big) != MaxV2Len {
		t.Fatalf("big is %d bytes", len(big))
	}
	if _, _, err := readAll(t, big); err != nil {
		t.Errorf("largest header: %v", err)
	}
}

func TestV2Refused(t *testing.T) {
	good := v2inet([4]byte{192, 0, 2, 7}, [4]byte{10, 0, 0, 1}, 1, 2, nil)
	version3 := append([]byte{}, good...)
	version3[12] = 0x31
	cmd2 := append([]byte{}, good...)
	cmd2[12] = 0x22
	tooBig := v2inet([4]byte{1, 2, 3, 4}, [4]byte{5, 6, 7, 8}, 1, 2, append([]byte{0x04, 0x0f, 0xd6}, make([]byte, MaxV2Len-16-12-2)...))
	for name, in := range map[string][]byte{
		"version 3":                  version3,
		"command 2":                  cmd2,
		"udp":                        v2(cmdProxy, famInet<<4|2, good[16:]),
		"unix":                       v2(cmdProxy, 0x31, make([]byte, 216)),
		"unspec, reserved transport": v2(cmdProxy, 0x0f, nil),
		"unspec with stream":         v2(cmdProxy, 0x01, nil),
		"unspec with datagram":       v2(cmdProxy, 0x02, nil),
		"reserved family":            v2(cmdProxy, 0x41, make([]byte, 12)),
		"short address block":        v2(cmdProxy, famInet<<4|protoStream, make([]byte, 11)),
		"short ipv6 block":           v2(cmdProxy, famInet6<<4|protoStream, make([]byte, 35)),
		"truncated TLV":              v2inet([4]byte{1, 2, 3, 4}, [4]byte{5, 6, 7, 8}, 1, 2, []byte{0x04, 0}),
		"overrunning TLV":            v2inet([4]byte{1, 2, 3, 4}, [4]byte{5, 6, 7, 8}, 1, 2, []byte{0x04, 0, 2, 1}),
		"too big":                    tooBig,
	} {
		_, _, err := readAll(t, in)
		var pe *Error
		if !errors.As(err, &pe) {
			t.Errorf("%s: got %v, want a header error", name, err)
		}
	}
	if _, _, err := readAll(t, []byte("\r\n\r\nGET")); !errors.Is(err, ErrNotProxy) {
		t.Errorf("bad signature: %v", err)
	}
	// A header that stops short is an I/O error (the connection ends), not a success.
	if _, _, err := readAll(t, good[:len(good)-1]); err == nil {
		t.Error("truncated header accepted")
	}
	if _, _, err := readAll(t, []byte("PROXY TCP4 1.2.3.4")); err == nil {
		t.Error("truncated version 1 line accepted")
	}
}

// byteReader hands out one byte per Read, like a client that sends its header in pieces.
type byteReader struct{ b []byte }

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	p[0] = r.b[0]
	r.b = r.b[1:]
	return 1, nil
}

func TestFragmented(t *testing.T) {
	for _, in := range [][]byte{
		[]byte("PROXY TCP4 192.0.2.7 10.0.0.1 56324 443\r\nREST"),
		append(v2inet([4]byte{192, 0, 2, 7}, [4]byte{10, 0, 0, 1}, 56324, 443, []byte{4, 0, 1, 9}), "REST"...),
	} {
		br := newReader(&byteReader{b: in})
		h, err := Read(br)
		if err != nil || h.Source.String() != "192.0.2.7:56324" {
			t.Fatalf("%q: %+v %v", in, h, err)
		}
		rest, _ := io.ReadAll(br)
		if string(rest) != "REST" {
			t.Errorf("left %q", rest)
		}
	}
}

// stallReader returns its bytes, then blocks: a client that sent a short header and waits for an answer.
type stallReader struct {
	b    []byte
	stop chan struct{}
}

func (r *stallReader) Read(p []byte) (int, error) {
	if len(r.b) > 0 {
		n := copy(p, r.b)
		r.b = r.b[n:]
		return n, nil
	}
	<-r.stop
	return 0, io.EOF
}

func TestShortHeaderDoesNotWaitForMore(t *testing.T) {
	for _, in := range [][]byte{
		[]byte("PROXY UNKNOWN\r\n"),
		v2(cmdLocal, 0, nil),
	} {
		r := &stallReader{b: in, stop: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			_, err := Read(newReader(r))
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%q: %v", in, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%q: Read waited for bytes after the header", in)
		}
		close(r.stop)
	}
}

func FuzzRead(f *testing.F) {
	f.Add([]byte("PROXY TCP4 192.0.2.7 10.0.0.1 56324 443\r\nGET"))
	f.Add([]byte("PROXY UNKNOWN\r\n"))
	f.Add(v2inet([4]byte{192, 0, 2, 7}, [4]byte{10, 0, 0, 1}, 1, 2, []byte{4, 0, 1, 0}))
	f.Add(v2(cmdLocal, 0, nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		br := newReader(bytes.NewReader(data))
		h, err := Read(br)
		if err != nil {
			return
		}
		rest, _ := io.ReadAll(br)
		used := len(data) - len(rest)
		if !bytes.Equal(rest, data[used:]) {
			t.Fatal("the bytes after the header changed")
		}
		if h.Version == 1 && used > MaxV1Len || h.Version == 2 && used > MaxV2Len {
			t.Fatalf("header of %d bytes accepted", used)
		}
		if !h.Local && (!h.Source.IsValid() || !h.Destination.IsValid()) {
			t.Fatalf("no address in %+v", h)
		}
	})
}
