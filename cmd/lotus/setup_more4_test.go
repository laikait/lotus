package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/admin"
)

// A listener whose slots are all taken must not keep Accept blocked once it is closed (a shutdown would wait for it).
func TestLimitListenerCloseUnblocksAWaitingAccept(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := limitListener(inner, 1)
	got := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			got <- c
		}
	}()
	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	held := <-got // the only slot is taken now
	defer held.Close()

	result := make(chan error, 1)
	go func() { _, err := ln.Accept(); result <- err }() // waits for a free slot
	time.Sleep(100 * time.Millisecond)
	ln.Close()
	select {
	case err := <-result:
		if err == nil {
			t.Error("Accept returned a connection from a closed listener")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Accept stayed blocked on the semaphore after Close")
	}
}

// Rotating a certificate that has expired keeps the addresses it had.
func TestRotateAnExpiredCertificateKeepsItsAddresses(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	if code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17140", "--cert-ip", "203.0.113.7"); code != exitOK {
		t.Fatalf("setup: %d %s", code, e)
	}
	certDir := filepath.Join(dir, "admin-tls")
	// make the pair expire: a certificate with the same addresses, valid until a year ago
	past := admin.CertOptions{ExtraIPs: []net.IP{net.ParseIP("203.0.113.7")}, Now: func() time.Time { return time.Now().Add(-3 * admin.CertValidity) }}
	_, _ = admin.GenerateCert(certDir, true, past) // returns an error (it is expired); the files are written
	if _, err := admin.ReadCert(filepath.Join(certDir, "admin.crt"), filepath.Join(certDir, "admin.key")); err == nil {
		t.Fatal("the test certificate is not expired")
	}
	code, _, e := runCLI("admin", "cert", "rotate", "--config", cfg)
	if code != exitOK {
		t.Fatalf("rotate: %d %s", code, e)
	}
	cf, err := admin.ReadCert(filepath.Join(certDir, "admin.crt"), filepath.Join(certDir, "admin.key"))
	if err != nil {
		t.Fatalf("the new certificate is not valid: %v", err)
	}
	if !strings.Contains(strings.Join(cf.Names, " "), "203.0.113.7") {
		t.Errorf("rotating an expired certificate dropped its address: %v", cf.Names)
	}
}

// A reconfigure that made a new certificate and then failed puts the old, trusted pair back.
func TestFailedReconfigureRestoresTheTrustedCertificate(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17141"}
	if code, _, e := setupRun(t, append(base, "--cert-ip", "203.0.113.7")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	crt, key := filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key")
	before, _ := admin.ReadCert(crt, key)
	crtBytes, _ := os.ReadFile(crt)
	keyBytes, _ := os.ReadFile(key)
	// a new address makes a new certificate, then the settings are refused (more than 50 networks)
	args := append(base, "--reconfigure", "--cert-ip", "198.51.100.9")
	for i := 0; i < 60; i++ {
		args = append(args, "--allow", fmt.Sprintf("10.%d.0.0/16", i))
	}
	if code, _, _ := setupRun(t, args...); code == exitOK {
		t.Fatal("60 networks were accepted")
	}
	after, _ := admin.ReadCert(crt, key)
	crtNow, _ := os.ReadFile(crt)
	keyNow, _ := os.ReadFile(key)
	if after.Fingerprint != before.Fingerprint || string(crtNow) != string(crtBytes) || string(keyNow) != string(keyBytes) {
		t.Error("the trusted certificate pair was not put back after the failure")
	}
}

// Only "the address is in use" is excused in a reconfigure; an address that does not exist on this computer is refused.
func TestSetupReconfigureRefusesABindFailureThatIsNotAnAddressInUse(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw}
	if code, _, e := setupRun(t, append(base, "--address", "0.0.0.0:17142")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	serverBefore, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	// 192.0.2.55 (TEST-NET-1) is not an address of this computer
	code, _, e := setupRun(t, append(base, "--reconfigure", "--address", "192.0.2.55:17143")...)
	if code == exitOK || !strings.Contains(e, "cannot be used") {
		t.Fatalf("%d %q", code, e)
	}
	serverAfter, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if string(serverAfter) != string(serverBefore) {
		t.Error("the settings changed although the address cannot be bound")
	}
	if !addrInUse(fmt.Errorf("listen tcp 0.0.0.0:80: bind: address already in use")) {
		t.Error("addrInUse missed the plain message")
	}
}
