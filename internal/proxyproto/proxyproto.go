// Package proxyproto reads the PROXY protocol header (HAProxy's PROXY protocol, versions 1 and 2) that a load
// balancer sends at the start of a TCP connection to tell the server the address of the real client. See
// https://github.com/haproxy/haproxy/blob/master/doc/proxy-protocol.txt.
//
// The package only decodes; who may send a header, and what happens to the connection, is the server's business.
// Read consumes exactly one header and nothing after it: the bytes that follow (a TLS ClientHello, an HTTP request)
// stay in the bufio.Reader.
package proxyproto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
)

// Limits from the specification: a version 1 line is at most 107 bytes with its CRLF; a version 2 header is
// bounded here at 4 KiB in all (16 fixed bytes, the addresses and the TLVs).
const (
	MaxV1Len = 107
	MaxV2Len = 4096
	// MinBufferSize is the smallest bufio.Reader that Read can use.
	MinBufferSize = MaxV2Len
)

// v2Sig is the 12-byte signature of a version 2 header.
var v2Sig = []byte("\r\n\r\n\x00\r\nQUIT\n")

// Header is what a PROXY header says.
type Header struct {
	// Version is 1 or 2.
	Version int
	// Local is true when the header carries no client address: version 1 UNKNOWN, version 2 LOCAL (a health check
	// of the load balancer itself) or version 2 PROXY with an unspecified family. The connection's own peer is the
	// client then.
	Local bool
	// Source and Destination are the client's address and the address it connected to; valid when Local is false.
	Source, Destination netip.AddrPort
}

// ErrNotProxy means the connection does not start with a PROXY header.
var ErrNotProxy = errors.New("no PROXY protocol header")

// Error is a header that is malformed, too long or of a kind that is not accepted.
type Error struct{ Msg string }

func (e *Error) Error() string { return "invalid PROXY protocol header: " + e.Msg }

func bad(format string, args ...any) error { return &Error{Msg: fmt.Sprintf(format, args...)} }

// Read reads one PROXY header from br, whose size must be at least MinBufferSize. On success the header and nothing
// else is consumed. An I/O error (a timeout, the connection closed early) is returned as it is.
func Read(br *bufio.Reader) (Header, error) {
	if br.Size() < MinBufferSize {
		return Header{}, errors.New("proxyproto: buffer too small")
	}
	first, err := br.Peek(1)
	if err != nil {
		return Header{}, err
	}
	switch first[0] {
	case 'P':
		return readV1(br)
	case '\r':
		return readV2(br)
	}
	return Header{}, ErrNotProxy
}

// readV1 reads a version 1 line: "PROXY TCP4|TCP6 src dst sport dport\r\n" or "PROXY UNKNOWN ...\r\n".
func readV1(br *bufio.Reader) (Header, error) {
	// Peek more as bytes arrive until the line feed shows up, never past the longest line: a client that sent a short
	// line and waits is not blocked on bytes that never come.
	n := 1
	var line []byte
	for {
		buf, err := br.Peek(n)
		if err != nil {
			return Header{}, err
		}
		if !bytes.HasPrefix([]byte("PROXY "), buf[:min(len(buf), 6)]) {
			return Header{}, ErrNotProxy
		}
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			line = buf[:i+1]
			break
		}
		if n >= MaxV1Len {
			return Header{}, bad("version 1 line longer than %d bytes", MaxV1Len)
		}
		// Take what is already buffered in one step, or wait for one more byte.
		n = min(max(br.Buffered(), n+1), MaxV1Len)
	}
	h, err := parseV1(line)
	if err != nil {
		return Header{}, err
	}
	_, _ = br.Discard(len(line))
	return h, nil
}

func parseV1(line []byte) (Header, error) {
	if len(line) < 2 || line[len(line)-2] != '\r' {
		return Header{}, bad("version 1 line does not end in CRLF")
	}
	body := string(line[len("PROXY ") : len(line)-2])
	h := Header{Version: 1}
	if body == "UNKNOWN" || len(body) > len("UNKNOWN") && body[:len("UNKNOWN ")] == "UNKNOWN " {
		h.Local = true // the rest of the line, if any, is to be ignored
		return h, nil
	}
	f := splitSpaces(body)
	if len(f) != 5 {
		return Header{}, bad("version 1 line has %d fields, want 5", len(f)+1)
	}
	var want4 bool
	switch f[0] {
	case "TCP4":
		want4 = true
	case "TCP6":
	default:
		return Header{}, bad("unknown version 1 protocol %q", f[0])
	}
	src, err := v1Addr(f[1], want4)
	if err != nil {
		return Header{}, err
	}
	dst, err := v1Addr(f[2], want4)
	if err != nil {
		return Header{}, err
	}
	sp, err := v1Port(f[3])
	if err != nil {
		return Header{}, err
	}
	dp, err := v1Port(f[4])
	if err != nil {
		return Header{}, err
	}
	h.Source = netip.AddrPortFrom(src, sp)
	h.Destination = netip.AddrPortFrom(dst, dp)
	return h, nil
}

// splitSpaces splits on single spaces; an empty field (two spaces, a leading or trailing space) stays in the result
// as "" so that it is refused.
func splitSpaces(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func v1Addr(s string, want4 bool) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, bad("bad address %q", s)
	}
	if want4 != a.Is4() {
		return netip.Addr{}, bad("address %q does not match the protocol", s)
	}
	return a, nil
}

func v1Port(s string) (uint16, error) {
	if s == "" || len(s) > 5 || (len(s) > 1 && s[0] == '0') {
		return 0, bad("bad port %q", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, bad("bad port %q", s)
		}
	}
	p, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, bad("bad port %q", s)
	}
	return uint16(p), nil
}

// Version 2 fields.
const (
	cmdLocal = 0x0
	cmdProxy = 0x1

	famUnspec = 0x0
	famInet   = 0x1
	famInet6  = 0x2
	famUnix   = 0x3

	protoUnspec = 0x0
	protoStream = 0x1
	protoDgram  = 0x2
)

func readV2(br *bufio.Reader) (Header, error) {
	// The signature is compared as bytes arrive, so that a connection that starts with something else is refused
	// without waiting for 16 bytes.
	for n := 1; ; {
		buf, err := br.Peek(n)
		if err != nil {
			return Header{}, err
		}
		if !bytes.Equal(buf, v2Sig[:n]) {
			return Header{}, ErrNotProxy
		}
		if n == len(v2Sig) {
			break
		}
		n = min(max(br.Buffered(), n+1), len(v2Sig))
	}
	fixed, err := br.Peek(16)
	if err != nil {
		return Header{}, err
	}
	verCmd, famProto := fixed[12], fixed[13]
	size := int(binary.BigEndian.Uint16(fixed[14:16]))
	if verCmd>>4 != 2 {
		return Header{}, bad("version %d", verCmd>>4)
	}
	cmd := verCmd & 0xf
	if cmd != cmdLocal && cmd != cmdProxy {
		return Header{}, bad("unknown command %d", cmd)
	}
	if 16+size > MaxV2Len {
		return Header{}, bad("version 2 header of %d bytes is longer than %d", 16+size, MaxV2Len)
	}
	all, err := br.Peek(16 + size)
	if err != nil {
		return Header{}, err
	}
	h, err := parseV2(cmd, famProto, all[16:])
	if err != nil {
		return Header{}, err
	}
	_, _ = br.Discard(16 + size)
	return h, nil
}

func parseV2(cmd, famProto byte, body []byte) (Header, error) {
	h := Header{Version: 2}
	if cmd == cmdLocal {
		h.Local = true // the body is ignored, whatever the family byte says
		return h, nil
	}
	fam, proto := famProto>>4, famProto&0xf
	if fam > famUnix || proto > protoDgram {
		return Header{}, bad("reserved family %d or transport %d", fam, proto)
	}
	var addrLen int
	switch {
	case famProto == 0: // UNSPEC: no address (any other byte with family UNSPEC is not defined)
		h.Local = true
		return h, nil
	case fam == famUnspec:
		return Header{}, bad("family UNSPEC with transport %d", proto)
	case fam == famInet && proto == protoStream:
		addrLen = 12
	case fam == famInet6 && proto == protoStream:
		addrLen = 36
	default:
		return Header{}, bad("family %d with transport %d is not accepted on a TCP listener", fam, proto)
	}
	if len(body) < addrLen {
		return Header{}, bad("address block of %d bytes, want %d", len(body), addrLen)
	}
	var src, dst netip.Addr
	var ports []byte
	if addrLen == 12 {
		src = netip.AddrFrom4([4]byte(body[0:4]))
		dst = netip.AddrFrom4([4]byte(body[4:8]))
		ports = body[8:12]
	} else {
		src = netip.AddrFrom16([16]byte(body[0:16]))
		dst = netip.AddrFrom16([16]byte(body[16:32]))
		ports = body[32:36]
	}
	h.Source = netip.AddrPortFrom(src, binary.BigEndian.Uint16(ports[0:2]))
	h.Destination = netip.AddrPortFrom(dst, binary.BigEndian.Uint16(ports[2:4]))
	// The rest is TLVs (type, 2-byte length, value). Their values are not used, but their framing must be sound.
	tlv := body[addrLen:]
	for len(tlv) > 0 {
		if len(tlv) < 3 {
			return Header{}, bad("truncated TLV")
		}
		n := int(binary.BigEndian.Uint16(tlv[1:3]))
		if 3+n > len(tlv) {
			return Header{}, bad("TLV of %d bytes overruns the header", n)
		}
		tlv = tlv[3+n:]
	}
	return h, nil
}
