package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// h3Client is an HTTP/3-only client to the fixture's UDP port (the same number as its TCP port).
func (f *mtlsFixture) h3Client(t *testing.T, sni string, certs ...tls.Certificate) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, c := range f.srvCA {
		pool.AddCert(c.cert)
	}
	cfg := &tls.Config{RootCAs: pool, ServerName: sni, MinVersion: tls.VersionTLS13}
	if len(certs) > 0 {
		cert := certs[0]
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil }
	}
	target := f.h.addr("https")
	tr := &http3.Transport{
		TLSClientConfig: cfg,
		Dial: func(ctx context.Context, _ string, c *tls.Config, qc *quic.Config) (*quic.Conn, error) {
			return quic.DialAddr(ctx, target, c, qc)
		},
	}
	t.Cleanup(func() { tr.Close() })
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

// getH3 asks for / with the given Host header over the client's QUIC connection.
func (f *mtlsFixture) getH3(t *testing.T, c *http.Client, host string) (int, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "https://"+host+"/", nil)
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 3 {
		t.Fatalf("answered over HTTP/%d, wanted HTTP/3", resp.ProtoMajor)
	}
	b := make([]byte, 256)
	n, _ := resp.Body.Read(b)
	return resp.StatusCode, string(b[:n]), nil
}

// Client certificates are checked on HTTP/3 as on TCP: required refuses no certificate and a certificate of another
// authority, optional lets an anonymous client in, a site without client_auth is not asked, and a Host header that
// names another site than the handshake did is answered 421.
func TestSecurityMTLSOverHTTP3(t *testing.T) {
	f := newMTLSOn(t, true, stdSites(t))
	good := f.root.client(t, "alice")
	other := newTestCA(t, t.TempDir(), "other", nil).client(t, "mallory")

	if st, body, err := f.getH3(t, f.h3Client(t, "req.test", good), "req.test"); err != nil || st != 200 || !strings.Contains(body, "body-req.test") {
		t.Errorf("good certificate on req.test: status=%d body=%q err=%v", st, body, err)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "req.test"), "req.test"); err == nil {
		t.Errorf("no certificate on a required site was served (status %d)", st)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "req.test", other), "req.test"); err == nil {
		t.Errorf("a certificate of another authority was served (status %d)", st)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "opt.test"), "opt.test"); err != nil || st != 200 {
		t.Errorf("anonymous on an optional site: status=%d err=%v", st, err)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "opt.test", other), "opt.test"); err == nil {
		t.Errorf("a wrong certificate on an optional site was served (status %d)", st)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "pub.test"), "pub.test"); err != nil || st != 200 {
		t.Errorf("public site over HTTP/3: status=%d err=%v", st, err)
	}
	// A connection made for the public site must not reach a protected one, whatever certificate it holds.
	if st, _, err := f.getH3(t, f.h3Client(t, "pub.test", good), "req.test"); err != nil || st != http.StatusMisdirectedRequest {
		t.Errorf("Host of a protected site on a public handshake: status=%d err=%v, want 421", st, err)
	}
	// The depth rule applies too: a certificate one level below the root passes depth 1 and not depth 0.
	viaInter := f.inter.client(t, "bob")
	if st, _, err := f.getH3(t, f.h3Client(t, "d1.test", viaInter), "d1.test"); err != nil || st != 200 {
		t.Errorf("depth 1: status=%d err=%v", st, err)
	}
	if st, _, err := f.getH3(t, f.h3Client(t, "d0.test", viaInter), "d0.test"); err == nil {
		t.Errorf("depth 0 served a certificate with an intermediate (status %d)", st)
	}
}

// A policy tightened by a reload applies to a QUIC connection that is already open, at its next request.
func TestSecurityMTLSHTTP3ReloadChangesOpenConnections(t *testing.T) {
	f := newMTLSOn(t, true, stdSites(t))
	good := f.root.client(t, "alice")
	c := f.h3Client(t, "opt.test", good)
	if st, _, err := f.getH3(t, c, "opt.test"); err != nil || st != 200 {
		t.Fatalf("before the reload: status=%d err=%v", st, err)
	}
	cfg := *f.cfg
	cfg.Sites = append([]model.Site(nil), f.cfg.Sites...)
	for i := range cfg.Sites {
		if cfg.Sites[i].Name == "opt.test" {
			ca := *cfg.Sites[i].ClientAuth
			ca.Fingerprints = []string{strings.Repeat("00", 32)} // nobody matches
			cfg.Sites[i].ClientAuth = &ca
		}
	}
	must(t, f.h.srv.Reload(&cfg))
	if st, _, err := f.getH3(t, c, "opt.test"); err != nil || st != http.StatusMisdirectedRequest {
		t.Errorf("open QUIC connection after the policy changed: status=%d err=%v, want 421", st, err)
	}
}
