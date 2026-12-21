package server

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// makeCRL signs a revocation list with ca that revokes the given certificates, valid from thisUpdate to nextUpdate.
func makeCRL(t *testing.T, ca *testCA, thisUpdate, nextUpdate time.Time, revoked ...*x509.Certificate) []byte {
	t.Helper()
	l := &x509.RevocationList{Number: big.NewInt(1), ThisUpdate: thisUpdate, NextUpdate: nextUpdate}
	for _, c := range revoked {
		l.RevokedCertificateEntries = append(l.RevokedCertificateEntries, x509.RevocationListEntry{SerialNumber: c.SerialNumber, RevocationTime: thisUpdate})
	}
	der, err := x509.CreateRevocationList(rand.Reader, l, ca.cert, ca.key)
	must(t, err)
	return der
}

func writeCRL(t *testing.T, name string, der []byte, asPEM bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if asPEM {
		der = pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der})
	}
	must(t, os.WriteFile(path, der, 0o644))
	return path
}

func leafOf(c tls.Certificate) *x509.Certificate {
	cert, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		panic(err)
	}
	return cert
}

func stateOf(c tls.Certificate) *tls.ConnectionState {
	var chain []*x509.Certificate
	for _, der := range c.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			panic(err)
		}
		chain = append(chain, cert)
	}
	return &tls.ConnectionState{PeerCertificates: chain}
}

func crlPolicy(t *testing.T, ca *testCA, crls ...string) *clientAuthPolicy {
	t.Helper()
	p, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{ca.path}, VerifyDepth: -1, CRLFiles: crls})
	must(t, err)
	return p
}

func wantReason(t *testing.T, what string, err error, reason string) {
	t.Helper()
	if reason == "" {
		if err != nil {
			t.Errorf("%s: refused (%v), want accepted", what, err)
		}
		return
	}
	if err == nil || clientAuthReason(err) != reason {
		t.Errorf("%s: got %v, want the reason %q", what, err, reason)
	}
}

// A certificate on its issuer's list is refused; the others of the same issuer are not.
func TestSecurityMTLSRevokedCertificate(t *testing.T) {
	dir := t.TempDir()
	root := newTestCA(t, dir, "root", nil)
	now := time.Now()
	good, bad := root.client(t, "good"), root.client(t, "bad")
	crl := writeCRL(t, "root.crl", makeCRL(t, root, now.Add(-time.Hour), now.Add(time.Hour), leafOf(bad)), true)
	p := crlPolicy(t, root, crl)
	_, err := p.verify(stateOf(good), now)
	wantReason(t, "unrevoked certificate", err, "")
	_, err = p.verify(stateOf(bad), now)
	wantReason(t, "revoked certificate", err, "revoked")

	// Without the list, nothing is checked (the directive is optional).
	_, err = crlPolicy(t, root).verify(stateOf(bad), now)
	wantReason(t, "no client_crl", err, "")

	// A DER file works too.
	der := writeCRL(t, "root.der", makeCRL(t, root, now.Add(-time.Hour), now.Add(time.Hour), leafOf(bad)), false)
	_, err = crlPolicy(t, root, der).verify(stateOf(bad), now)
	wantReason(t, "DER list", err, "revoked")
}

// The list must be current and must come from the certificate's issuer: otherwise the client is refused, not let in.
func TestSecurityMTLSRevocationFailsClosed(t *testing.T) {
	dir := t.TempDir()
	root := newTestCA(t, dir, "root", nil)
	other := newTestCA(t, dir, "other", nil)
	now := time.Now()
	c := root.client(t, "c")

	expired := writeCRL(t, "e.crl", makeCRL(t, root, now.Add(-2*time.Hour), now.Add(-time.Hour)), true)
	_, err := crlPolicy(t, root, expired).verify(stateOf(c), now)
	wantReason(t, "expired list", err, "crl_expired")

	future := writeCRL(t, "f.crl", makeCRL(t, root, now.Add(time.Hour), now.Add(2*time.Hour)), true)
	_, err = crlPolicy(t, root, future).verify(stateOf(c), now)
	wantReason(t, "list not valid yet", err, "crl_expired")

	// A list of another authority says nothing about this issuer.
	foreign := writeCRL(t, "o.crl", makeCRL(t, other, now.Add(-time.Hour), now.Add(time.Hour)), true)
	_, err = crlPolicy(t, root, foreign).verify(stateOf(c), now)
	wantReason(t, "list of another authority", err, "crl_missing")

	// A list that names the issuer but is signed by another key is not believed: a revoked certificate stays
	// refused, and an unrevoked one is not let through on the strength of a forged list either.
	forged := makeCRL(t, &testCA{cert: root.cert, key: other.key}, now.Add(-time.Hour), now.Add(time.Hour))
	_, err = crlPolicy(t, root, writeCRL(t, "x.crl", forged, true)).verify(stateOf(c), now)
	wantReason(t, "forged list", err, "crl_missing")

	// One current list is enough even next to an expired one (a rollover).
	cur := writeCRL(t, "c.crl", makeCRL(t, root, now.Add(-time.Hour), now.Add(time.Hour)), true)
	_, err = crlPolicy(t, root, expired, cur).verify(stateOf(c), now)
	wantReason(t, "expired and current list", err, "")

	// The list in use bounds how long a result is reused: after its nextUpdate the client is refused although
	// the certificate is valid and the 10 s reuse window would still be open.
	soon := writeCRL(t, "s.crl", makeCRL(t, root, now.Add(-time.Hour), now.Add(3*time.Second)), true)
	p := crlPolicy(t, root, soon)
	_, err = p.verify(stateOf(c), now)
	wantReason(t, "before nextUpdate", err, "")
	_, err = p.verify(stateOf(c), now.Add(5*time.Second))
	wantReason(t, "after nextUpdate, within the reuse window", err, "crl_expired")
}

// A revoked intermediate takes its certificates with it; an intermediate whose issuer has no list is not checked.
func TestSecurityMTLSRevokedIntermediate(t *testing.T) {
	dir := t.TempDir()
	root := newTestCA(t, dir, "root", nil)
	inter := newTestCA(t, dir, "inter", root)
	now := time.Now()
	c := inter.client(t, "via-inter")
	rootCRL := func(revoked ...*x509.Certificate) string {
		return writeCRL(t, "root.crl", makeCRL(t, root, now.Add(-time.Hour), now.Add(time.Hour), revoked...), true)
	}
	interCRL := writeCRL(t, "inter.crl", makeCRL(t, inter, now.Add(-time.Hour), now.Add(time.Hour)), true)

	_, err := crlPolicy(t, root, rootCRL(), interCRL).verify(stateOf(c), now)
	wantReason(t, "both lists, nothing revoked", err, "")
	_, err = crlPolicy(t, root, rootCRL(inter.cert), interCRL).verify(stateOf(c), now)
	wantReason(t, "intermediate revoked", err, "revoked")
	_, err = crlPolicy(t, root, interCRL).verify(stateOf(c), now)
	wantReason(t, "only the leaf's issuer has a list", err, "")
	_, err = crlPolicy(t, root, rootCRL()).verify(stateOf(c), now)
	wantReason(t, "the leaf's issuer has no list", err, "crl_missing")
}

func TestClientCRLFilesThatCannotBeUsed(t *testing.T) {
	dir := t.TempDir()
	root := newTestCA(t, dir, "root", nil)
	bad := filepath.Join(dir, "bad.crl")
	must(t, os.WriteFile(bad, []byte("not a list"), 0o644))
	for name, files := range map[string][]string{"missing": {filepath.Join(dir, "none.crl")}, "garbage": {bad}} {
		if _, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{root.path}, VerifyDepth: -1, CRLFiles: files}); err == nil {
			t.Errorf("%s: the policy was made", name)
		}
	}
}

// Over a real TLS connection: a revoked client is refused, another one of the same authority is served.
func TestSecurityMTLSRevokedClientOverTLS(t *testing.T) {
	var good, bad tls.Certificate
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		good, bad = f.root.client(t, "good"), f.root.client(t, "bad")
		now := time.Now()
		crl := writeCRL(t, "root.crl", makeCRL(t, f.root, now.Add(-time.Hour), now.Add(time.Hour), leafOf(bad)), true)
		ca := auth(model.ClientAuthRequired, -1, f.root)
		ca.CRLFiles = []string{crl}
		return []model.Site{f.mkSite(t, "pub.test", nil), f.mkSite(t, "req.test", ca)}
	})
	for _, h2 := range []bool{false, true} {
		if status, err := f.try(t, "req.test", "req.test", h2, good); err != nil || status != 200 {
			t.Errorf("good client (h2=%v): %d, %v", h2, status, err)
		}
		if status, err := f.try(t, "req.test", "req.test", h2, bad); err == nil {
			t.Errorf("revoked client (h2=%v) got status %d, want the connection refused", h2, status)
		}
	}
}
