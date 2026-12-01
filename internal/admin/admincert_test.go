package admin

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fixedOpts(extra ...net.IP) CertOptions {
	return CertOptions{
		ExtraIPs: extra,
		Hostname: func() string { return "Web-1.example.test" },
		Addrs: func() []net.IP {
			return []net.IP{net.ParseIP("192.168.1.20"), net.ParseIP("fe80::1"), net.ParseIP("10.0.0.5"), net.ParseIP("192.168.1.20")}
		},
	}
}

func TestGenerateCertNamesAndValidity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "admin-tls")
	cf, err := GenerateCert(dir, false, fixedOpts(net.ParseIP("203.0.113.7")))
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(cf.Cert, cf.Key)
	if err != nil {
		t.Fatalf("the pair does not load: %v", err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	if leaf.IsCA {
		t.Error("the admin certificate must not be a CA")
	}
	if got := leaf.NotAfter.Sub(leaf.NotBefore); got < 360*24*time.Hour || got > 370*24*time.Hour {
		t.Errorf("lifetime %v", got)
	}
	// every name the owner may type into the browser is in it
	for _, name := range []string{"localhost", "web-1.example.test"} {
		if err := leaf.VerifyHostname(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, ip := range []string{"127.0.0.1", "::1", "192.168.1.20", "10.0.0.5", "203.0.113.7"} {
		if err := leaf.VerifyHostname(ip); err != nil {
			t.Errorf("%s: %v", ip, err)
		}
	}
	// a link-local address is not worth a name, and the list has no duplicates
	if err := leaf.VerifyHostname("fe80::1"); err == nil {
		t.Error("a link-local address is in the certificate")
	}
	if n := strings.Count(strings.Join(cf.Names, ","), "192.168.1.20"); n != 1 {
		t.Errorf("192.168.1.20 listed %d times: %v", n, cf.Names)
	}
	if len(cf.Fingerprint) != 32*2+31 || !strings.Contains(cf.Fingerprint, ":") {
		t.Errorf("fingerprint %q", cf.Fingerprint)
	}
	if !cf.NotAfter.After(time.Now().Add(300 * 24 * time.Hour)) {
		t.Errorf("NotAfter %v", cf.NotAfter)
	}
}

func TestGenerateCertServesARealHandshake(t *testing.T) {
	cf, err := GenerateCert(t.TempDir(), false, fixedOpts())
	if err != nil {
		t.Fatal(err)
	}
	pair, _ := tls.LoadX509KeyPair(cf.Cert, cf.Key)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for { // both clients below connect, so keep accepting until the listener closes
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_ = c.(*tls.Conn).Handshake() // an untrusting client aborts it; that is its right
				c.Close()
			}()
		}
	}()
	pem, _ := os.ReadFile(cf.Cert)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("the certificate is not PEM")
	}
	c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	if err != nil {
		t.Fatalf("a client that trusts the certificate could not connect: %v", err)
	}
	c.Close()
	// a client that does not trust it must refuse
	if c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: "127.0.0.1"}); err == nil {
		c.Close()
		t.Error("an untrusting client accepted a self-signed certificate")
	}
}

func TestGenerateCertKeepsTheOldPairUnlessAskedToReplaceIt(t *testing.T) {
	dir := t.TempDir()
	first, err := GenerateCert(dir, false, fixedOpts())
	if err != nil {
		t.Fatal(err)
	}
	again, err := GenerateCert(dir, false, fixedOpts())
	if err != nil || again.Fingerprint != first.Fingerprint {
		t.Fatalf("a repeated setup changed the certificate: %v %s %s", err, first.Fingerprint, again.Fingerprint)
	}
	rotated, err := GenerateCert(dir, true, fixedOpts())
	if err != nil || rotated.Fingerprint == first.Fingerprint {
		t.Fatalf("rotate did not make a new certificate: %v", err)
	}
}

func TestGenerateCertKeyIsPrivateAndNoTempFilesRemain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	if _, err := GenerateCert(dir, false, fixedOpts()); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
	if runtime.GOOS == "windows" {
		return // no Unix modes
	}
	for name, want := range map[string]os.FileMode{"admin.key": 0o600, "admin.crt": 0o644} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", name, fi, err, want)
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v", fi.Mode().Perm())
	}
}

func TestReadCertRefusesABrokenOrMismatchedPair(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	ca, _ := GenerateCert(a, false, fixedOpts())
	cb, _ := GenerateCert(b, false, fixedOpts())
	if _, err := ReadCert(ca.Cert, cb.Key); err == nil {
		t.Error("a certificate with another key was accepted")
	}
	if _, err := ReadCert(filepath.Join(a, "missing.crt"), ca.Key); err == nil {
		t.Error("a missing file was accepted")
	}
	// expired: made "two years ago"
	old := fixedOpts()
	old.Now = func() time.Time { return time.Now().Add(-2 * CertValidity) }
	c := t.TempDir()
	if _, err := GenerateCert(c, false, old); err == nil {
		t.Error("an expired certificate was accepted by ReadCert")
	}
}

func TestCertNamesRejectBadHostNames(t *testing.T) {
	for _, h := range []string{"", "-bad", "bad-", "a..b", "has space", "UPPER_score", strings.Repeat("a", 64) + ".test", ".leading"} {
		if validDNSName(strings.ToLower(h)) {
			t.Errorf("%q accepted as a DNS name", h)
		}
	}
	dns, _ := certNames("bad host!", nil, nil)
	if len(dns) != 1 || dns[0] != "localhost" {
		t.Errorf("dns %v", dns)
	}
}
