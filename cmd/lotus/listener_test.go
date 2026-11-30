package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// listenerTestMain has no listener of its own: the listeners are made with the command, as the installer does.
const listenerTestMain = `lotus_config_version 1

server {
    include "sites.d/*.conf"
}
`

func TestListenerAddListRemove(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte(listenerTestMain), 0o644); err != nil {
		t.Fatal(err)
	}
	run1 := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(append(args, "--config", cfg), &out, &errb)
		return code, out.String(), errb.String()
	}

	if code, out, errb := run1("listener", "add", "http", "127.0.0.1:8080"); code != exitOK || !strings.Contains(out, "listener http added") {
		t.Fatalf("add: %d %q %q", code, out, errb)
	}
	if code, out, errb := run1("listener", "add", "secure", "[::]:8443", "--https", "--http3"); code != exitOK {
		t.Fatalf("add https: %d %q %q", code, out, errb)
	}
	text, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if !strings.Contains(string(text), "protocol https") || !strings.Contains(string(text), "http3 true") {
		t.Errorf("file:\n%s", text)
	}
	code, out, _ := run1("listener", "list")
	if code != exitOK || !strings.Contains(out, "http\t127.0.0.1:8080\thttp") || !strings.Contains(out, "secure\t[::]:8443\thttps+http3") {
		t.Errorf("list: %d %q", code, out)
	}

	// Refused: the same name again, bad addresses, HTTP/3 without HTTPS.
	for name, args := range map[string][]string{
		"the same name":            {"listener", "add", "http", "127.0.0.1:9000"},
		"no port":                  {"listener", "add", "x", "127.0.0.1"},
		"a bad name":               {"listener", "add", "a b", "127.0.0.1:9000"},
		"http3 without https":      {"listener", "add", "x", "127.0.0.1:9000", "--http3"},
		"an address and no name":   {"listener", "add", "127.0.0.1:9000"},
		"an unknown subcommand":    {"listener", "frobnicate"},
		"removing what is not one": {"listener", "remove", "nope"},
	} {
		if code, _, _ := run1(args...); code == exitOK {
			t.Errorf("%s was accepted", name)
		}
	}

	if code, out, errb := run1("listener", "remove", "secure"); code != exitOK {
		t.Fatalf("remove: %d %q %q", code, out, errb)
	}
	if _, out, _ := run1("listener", "list"); strings.Contains(out, "secure") {
		t.Errorf("still listed: %q", out)
	}
	// The last one can't go: a server needs a listener, and the file is left as it was.
	if code, _, _ := run1("listener", "remove", "http"); code == exitOK {
		t.Error("the last listener was removed")
	}
	if _, out, _ := run1("listener", "list"); !strings.Contains(out, "http\t127.0.0.1:8080") {
		t.Errorf("the last listener went anyway: %q", out)
	}
}

func TestListenerAddIfBusyUsesTheOtherAddress(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte(listenerTestMain), 0o644); err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fallback := free.Addr().String()
	free.Close()

	var out, errb bytes.Buffer
	code := run([]string{"listener", "add", "http", busy.Addr().String(), "--if-busy", fallback, "--config", cfg}, &out, &errb)
	if code != exitOK || !strings.Contains(out.String(), "is used instead") {
		t.Fatalf("add: %d %q %q", code, out.String(), errb.String())
	}
	text, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if !strings.Contains(string(text), fallback) || strings.Contains(string(text), busy.Addr().String()) {
		t.Errorf("the busy address was used:\n%s", text)
	}

	// With a free address first, that one is used.
	dir2 := t.TempDir()
	cfg2 := filepath.Join(dir2, "main.conf")
	_ = os.WriteFile(cfg2, []byte(listenerTestMain), 0o644)
	out.Reset()
	code = run([]string{"listener", "add", "http", fallback, "--if-busy", busy.Addr().String(), "--config", cfg2}, &out, &errb)
	text, _ = os.ReadFile(filepath.Join(dir2, "sites.d", "00-lotus-server.conf"))
	if code != exitOK || strings.Contains(out.String(), "instead") || !strings.Contains(string(text), fallback) {
		t.Errorf("free address: %d %q\n%s", code, out.String(), text)
	}
}

// The installer's commands, in its order, into an empty folder: the main file holds only the include line, the managed
// server file holds the listener, the admin settings and the sample site is a site file.
func TestTheInstallersCommandsMakeAWorkingConfiguration(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte(listenerTestMain), 0o644); err != nil {
		t.Fatal(err)
	}
	web := filepath.ToSlash(filepath.Join(dir, "www", "public_html"))
	steps := [][]string{
		{"listener", "add", "http", "127.0.0.1:80", "--if-busy", "127.0.0.1:8080"},
		{"admin", "enable", "--address", "127.0.0.1:7080"},
		{"site", "add", "localhost", "--root", web, "--security-headers", "basic"},
		{"config", "validate", cfg},
	}
	for _, args := range steps {
		var out, errb bytes.Buffer
		a := args
		if a[0] != "config" {
			a = append(append([]string(nil), a...), "--config", cfg)
		}
		if code := run(a, &out, &errb); code != exitOK {
			t.Fatalf("lotus %v: %d\n%s%s", args, code, out.String(), errb.String())
		}
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	for _, want := range []string{"listen \"http\"", "admin {\n    address \"127.0.0.1:7080\"\n}"} {
		if !strings.Contains(string(server), want) {
			t.Errorf("server file lacks %q:\n%s", want, server)
		}
	}
	site, _ := os.ReadFile(filepath.Join(dir, "sites.d", "localhost.conf"))
	if !strings.Contains(string(site), "X-Frame-Options") || !strings.Contains(string(site), web) {
		t.Errorf("site file:\n%s", site)
	}
	if after, _ := os.ReadFile(cfg); string(after) != listenerTestMain {
		t.Errorf("main.conf changed:\n%s", after)
	}
	// The admin can be turned on once.
	var out, errb bytes.Buffer
	if code := run([]string{"admin", "enable", "--config", cfg}, &out, &errb); code == exitOK || !strings.Contains(errb.String(), "set up already") {
		t.Errorf("a second admin enable: %d %q", code, errb.String())
	}
}
