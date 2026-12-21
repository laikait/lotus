package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // the WebSocket handshake (RFC 6455) requires SHA-1
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// WebSocket scenario. A worker opens one connection through the proxy route
// (an upgrade, so LOTUS hands the connection to its pipe) and sends a message
// at a time; the backend echoes it. The numbers are round trips per second
// through the proxy and their latency. The protocol is the small part of RFC
// 6455 that this needs (text frames of at most 125 bytes, no fragments), so
// the tool has no dependency on a WebSocket library.

const (
	wsGUID    = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMessage = 100 // bytes per message
)

func wsAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID)) //nolint:gosec // see the import
	return base64.StdEncoding.EncodeToString(sum[:])
}

// wsEcho is the backend: it completes the handshake and echoes every frame.
func wsEcho(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		wsAccept(r.Header.Get("Sec-WebSocket-Key")))
	if rw.Flush() != nil {
		return
	}
	for {
		op, payload, err := wsRead(rw.Reader)
		if err != nil || op == 0x8 {
			return
		}
		if wsWrite(rw.Writer, op, payload, false) != nil || rw.Flush() != nil {
			return
		}
	}
}

// wsRead reads one frame (unmasking it when it is masked).
func wsRead(r *bufio.Reader) (op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	op = h[0] & 0x0f
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var l [2]byte
		if _, err = io.ReadFull(r, l[:]); err != nil {
			return 0, nil, err
		}
		n = int(binary.BigEndian.Uint16(l[:]))
	case 127:
		return 0, nil, errors.New("frame too big for the bench")
	}
	var mask [4]byte
	masked := h[1]&0x80 != 0
	if masked {
		if _, err = io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return op, payload, nil
}

// wsWrite writes one final frame; a client masks it.
func wsWrite(w io.Writer, op byte, payload []byte, mask bool) error {
	if len(payload) > 125 {
		return errors.New("message too big for the bench")
	}
	hdr := []byte{0x80 | op, byte(len(payload))}
	body := payload
	if mask {
		hdr[1] |= 0x80
		var m [4]byte
		_, _ = rand.Read(m[:])
		hdr = append(hdr, m[:]...)
		body = make([]byte, len(payload))
		for i := range payload {
			body[i] = payload[i] ^ m[i%4]
		}
	}
	_, err := w.Write(append(hdr, body...))
	return err
}

// wsDial opens a WebSocket through the server and returns the connection with its reader.
func wsDial(addr, host, path string) (net.Conn, *bufio.Reader, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, nil, err
	}
	var k [16]byte
	_, _ = rand.Read(k[:])
	key := base64.StdEncoding.EncodeToString(k[:])
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, host, key); err != nil {
		conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != wsAccept(key) {
		conn.Close()
		return nil, nil, fmt.Errorf("handshake answered %s", resp.Status)
	}
	return conn, br, nil
}

// measureWS is measure for a WebSocket scenario: Requests are echoed messages.
func measureWS(base string, sc Scenario, conns int, warmup, duration time.Duration) Result {
	addr := strings.TrimPrefix(base, "http://")
	msg := []byte(strings.Repeat("w", wsMessage))

	type tally struct {
		lat    []time.Duration
		errors int
		bytes  int64
	}
	phase := func(d time.Duration, record bool) ([]*tally, time.Duration) {
		start := time.Now()
		end := start.Add(d)
		tallies := make([]*tally, conns)
		var wg sync.WaitGroup
		for i := range tallies {
			t := &tally{}
			tallies[i] = t
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, br, err := wsDial(addr, "bench.test", sc.Path)
				if err != nil {
					t.errors++
					return
				}
				defer conn.Close()
				for time.Now().Before(end) {
					t0 := time.Now()
					_ = conn.SetDeadline(t0.Add(10 * time.Second))
					if err := wsWrite(conn, 0x1, msg, true); err != nil {
						t.errors++
						return
					}
					op, p, err := wsRead(br)
					if err != nil || op != 0x1 || len(p) != len(msg) {
						t.errors++
						return
					}
					if record {
						t.lat = append(t.lat, time.Since(t0))
						t.bytes += int64(len(p))
					}
				}
				_ = wsWrite(conn, 0x8, nil, true)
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
	res.MBps = round(float64(bytes)/elapsed.Seconds()/(1<<20), 2)
	return res
}
