package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Memory is the memory the server uses for connections that sit idle.
type Memory struct {
	Name        string  `json:"name"`
	Connections int     `json:"connections"`
	BaseKiB     int64   `json:"base_kib"`
	HeldKiB     int64   `json:"held_kib"`
	PerConnKiB  float64 `json:"per_connection_kib"`
}

// rssKiB reads the resident memory of a process. Only Linux is supported; on
// other systems it returns an error and the idle scenarios are skipped.
func rssKiB(pid int) (int64, error) {
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			fields := strings.Fields(v)
			if len(fields) > 0 {
				return strconv.ParseInt(fields[0], 10, 64)
			}
		}
	}
	return 0, fmt.Errorf("no VmRSS in /proc/%d/status", pid)
}

// idleMemory opens n connections, makes one request on each (so the server has
// really set the connection up, including the TLS session), keeps them open and
// idle, and compares the server's resident memory before and after.
func idleMemory(env *env, name string, secure bool, n int) (Memory, error) {
	m := Memory{Name: name, Connections: n}
	pid := env.cmd.Process.Pid
	settle := func() (int64, error) {
		time.Sleep(500 * time.Millisecond)
		return rssKiB(pid)
	}
	var err error
	if m.BaseKiB, err = settle(); err != nil {
		return m, err
	}
	addr, host := env.baseURL, "bench.test"
	if secure {
		addr, host = env.tlsURL, secureHost
	}
	addr = strings.TrimPrefix(strings.TrimPrefix(addr, "https://"), "http://")

	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for i := 0; i < n; i++ {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return m, fmt.Errorf("connection %d: %w", i, err)
		}
		conns = append(conns, c)
		if secure {
			tc := tls.Client(c, &tls.Config{InsecureSkipVerify: true, ServerName: secureHost, NextProtos: []string{"http/1.1"}}) //nolint:gosec // the bench server's own certificate
			conns[len(conns)-1] = tc
			c = tc
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(c, "GET /ping HTTP/1.1\r\nHost: %s\r\n\r\n", host); err != nil {
			return m, fmt.Errorf("connection %d: %w", i, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || resp.StatusCode != 200 {
			return m, fmt.Errorf("connection %d: bad answer: %v", i, err)
		}
		_ = resp.Body.Close()
		_ = c.SetDeadline(time.Time{})
	}
	held, err := settle()
	if err != nil {
		return m, err
	}
	// The connections must still be open: a server that dropped them would show
	// a small figure that means nothing.
	for i, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(time.Millisecond))
		one := make([]byte, 1)
		if _, err := c.Read(one); err == nil {
			return m, fmt.Errorf("connection %d got unexpected data", i)
		} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
			return m, fmt.Errorf("connection %d was closed by the server: %w", i, err)
		}
	}
	m.HeldKiB = held
	m.PerConnKiB = float64(held-m.BaseKiB) / float64(n)
	m.PerConnKiB = round(m.PerConnKiB, 1)
	return m, nil
}
