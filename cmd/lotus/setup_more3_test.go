package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/admin"
)

// A reconfigure that is given no account only changes settings: it does not ask for a password and the accounts stay.
func TestSetupSettingsOnlyReconfigureKeepsTheAccounts(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17130"}
	if code, _, e := setupRun(t, base...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	usersBefore, _ := os.ReadFile(filepath.Join(dir, "admin-users.txt"))
	// no --username, no password option: nothing may be asked (a test's stdin is not a terminal) and nothing may change
	code, out, e := setupRun(t, "--config", cfg, "--reconfigure", "--allow", "203.0.113.0/24")
	if code != exitOK {
		t.Fatalf("settings-only reconfigure: %d %s", code, e)
	}
	usersAfter, _ := os.ReadFile(filepath.Join(dir, "admin-users.txt"))
	if string(usersAfter) != string(usersBefore) {
		t.Error("the accounts changed in a settings-only reconfigure")
	}
	if !strings.Contains(out, "accounts were kept") {
		t.Errorf("the owner is not told the accounts were kept:\n%s", out)
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if !strings.Contains(string(server), "203.0.113.0/24") {
		t.Errorf("the setting was not written:\n%s", server)
	}
}

// A panel that is plain HTTP on the loopback address stays plain HTTP when only a setting is changed.
func TestSetupReconfigureKeepsAPlainLoopbackPanelPlain(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	if code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "127.0.0.1:17131", "--no-tls"); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	if code, _, e := setupRun(t, "--config", cfg, "--reconfigure", "--allow", "127.0.0.0/8"); code != exitOK {
		t.Fatalf("reconfigure: %d %s", code, e)
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if strings.Contains(string(server), "certificate") {
		t.Errorf("a settings-only change turned HTTPS on for a plain loopback panel:\n%s", server)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-tls")); err == nil {
		t.Error("a certificate was made")
	}
}

// A main.conf that does not include the managed settings file would pass its check and never start the admin: setup
// must notice, say so, and leave nothing behind.
func TestSetupUndoesEverythingWhenTheConfigurationNeverLoadsTheAdmin(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	// a valid, hand-written configuration with its own listener and no include of sites.d
	main := "lotus_config_version 1\n\nserver {\n    listen \"web\" {\n        address \"127.0.0.1:17132\"\n    }\n}\n"
	if err := os.WriteFile(cfg, []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(t.TempDir(), "pw.txt")
	if err := os.WriteFile(pw, []byte("correct horse battery\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17133")
	if code == exitOK || !strings.Contains(e, "does not load") {
		t.Fatalf("%d %q", code, e)
	}
	for _, f := range []string{"admin-users.txt", "admin-tls", filepath.Join("sites.d", "00-lotus-server.conf")} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was left behind", f)
		}
	}
}

func TestSetupRefusesAnIPv4NetworkWrittenAsIPv6(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17134", "--allow", "::ffff:192.0.2.0/120")
	if code == exitOK || !strings.Contains(e, "IPv4") {
		t.Fatalf("%d %q", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-users.txt")); err == nil {
		t.Error("an account was made")
	}
}

// A new certificate keeps every address the old one had.
func TestSetupNewCertificateKeepsEarlierAddresses(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17135"}
	if code, _, e := setupRun(t, append(base, "--cert-ip", "203.0.113.7")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	if code, _, e := setupRun(t, append(base, "--reconfigure", "--cert-ip", "198.51.100.9")...); code != exitOK {
		t.Fatalf("second: %d %s", code, e)
	}
	cf, _ := admin.ReadCert(filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key"))
	names := strings.Join(cf.Names, " ")
	if !strings.Contains(names, "203.0.113.7") || !strings.Contains(names, "198.51.100.9") {
		t.Errorf("an earlier address was dropped: %v", cf.Names)
	}
	// and a rotation keeps both too
	if code, _, e := runCLI("admin", "cert", "rotate", "--config", cfg); code != exitOK {
		t.Fatalf("rotate: %d %s", code, e)
	}
	cf2, _ := admin.ReadCert(filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key"))
	names2 := strings.Join(cf2.Names, " ")
	if !strings.Contains(names2, "203.0.113.7") || !strings.Contains(names2, "198.51.100.9") {
		t.Errorf("rotate dropped an address: %v", cf2.Names)
	}
}

// The admin listener accepts only so many connections at once; the next one waits until one closes.
func TestLimitListenerAcceptsOnlyNConnectionsAtOnce(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := limitListener(inner, 2)
	defer ln.Close()
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	for i := 0; i < 3; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	first, second := <-accepted, <-accepted
	select {
	case <-accepted:
		t.Fatal("a third connection was accepted while two were open")
	case <-time.After(300 * time.Millisecond):
	}
	first.Close()
	select {
	case c := <-accepted:
		c.Close()
	case <-time.After(3 * time.Second):
		t.Fatal("the waiting connection was not accepted after one closed")
	}
	second.Close()
	first.Close() // closing twice must not release twice
}
