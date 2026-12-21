package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

// namedClient issues a client certificate with the given subject and alternative names.
func namedClient(t *testing.T, ca *testCA, cn string, dns []string, emails []string, uri string, ip string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn, Organization: []string{"Test"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		DNSNames: dns, EmailAddresses: emails,
	}
	if uri != "" {
		u, err := url.Parse(uri)
		must(t, err)
		tmpl.URIs = []*url.URL{u}
	}
	if ip != "" {
		tmpl.IPAddresses = []net.IP{net.ParseIP(ip)}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	must(t, err)
	return tls.Certificate{Certificate: append([][]byte{der}, ca.up...), PrivateKey: key}
}

func namesPolicy(t *testing.T, ca *testCA, subjects, sans []string) *clientAuthPolicy {
	t.Helper()
	p, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{ca.path}, VerifyDepth: -1, Subjects: subjects, SANs: sans})
	must(t, err)
	return p
}

func TestSecurityMTLSSubjectAllowList(t *testing.T) {
	root := newTestCA(t, t.TempDir(), "root", nil)
	now := time.Now()
	alice := root.client(t, "alice")
	mallory := root.client(t, "mallory")

	p := namesPolicy(t, root, []string{"CN=alice,O=Test"}, nil)
	_, err := p.verify(stateOf(alice), now)
	wantReason(t, "listed subject", err, "")
	_, err = p.verify(stateOf(mallory), now)
	wantReason(t, "other subject", err, "subject")
	// A near miss is not a match: the comparison is exact.
	_, err = namesPolicy(t, root, []string{"CN=alice"}, nil).verify(stateOf(alice), now)
	wantReason(t, "partial subject", err, "subject")
	// Without the list any certificate of the authority is accepted.
	_, err = namesPolicy(t, root, nil, nil).verify(stateOf(mallory), now)
	wantReason(t, "no list", err, "")
}

func TestSecurityMTLSSANAllowList(t *testing.T) {
	root := newTestCA(t, t.TempDir(), "root", nil)
	now := time.Now()
	a := namedClient(t, root, "a", []string{"Agent1.Agents.Example.com"}, nil, "", "")
	b := namedClient(t, root, "b", nil, []string{"Ops@Example.com"}, "", "")
	c := namedClient(t, root, "c", nil, nil, "spiffe://example.com/agent", "")
	d := namedClient(t, root, "d", nil, nil, "", "192.0.2.7")
	deep := namedClient(t, root, "e", []string{"x.y.agents.example.com"}, nil, "", "")
	apex := namedClient(t, root, "f", []string{"agents.example.com"}, nil, "", "")
	none := namedClient(t, root, "g", nil, nil, "", "")

	cases := []struct {
		allow string
		cert  tls.Certificate
		want  string
		what  string
	}{
		{"dns:agent1.agents.example.com", a, "", "exact dns, any case"},
		{"dns:*.agents.example.com", a, "", "wildcard covers one label"},
		{"dns:*.agents.example.com", deep, "san", "wildcard does not cover two labels"},
		{"dns:*.agents.example.com", apex, "san", "wildcard does not cover the apex"},
		{"dns:agent2.agents.example.com", a, "san", "other dns name"},
		{"email:ops@example.com", b, "", "email, any case"},
		{"email:other@example.com", b, "san", "other email"},
		{"uri:spiffe://example.com/agent", c, "", "uri"},
		{"uri:spiffe://example.com/other", c, "san", "other uri"},
		{"ip:192.0.2.7", d, "", "ip"},
		{"ip:192.0.2.8", d, "san", "other ip"},
		{"dns:agent1.agents.example.com", none, "san", "no names at all"},
		{"dns:agent1.agents.example.com", b, "san", "a name of another kind does not count"},
	}
	for _, tc := range cases {
		_, err := namesPolicy(t, root, nil, []string{tc.allow}).verify(stateOf(tc.cert), now)
		wantReason(t, tc.what, err, tc.want)
	}

	// Several entries: any one is enough. Subject and SAN lists both apply.
	p := namesPolicy(t, root, []string{"CN=a,O=Test"}, []string{"email:ops@example.com", "dns:agent1.agents.example.com"})
	_, err := p.verify(stateOf(a), now)
	wantReason(t, "subject and san both match", err, "")
	_, err = p.verify(stateOf(b), now)
	wantReason(t, "san matches but subject does not", err, "subject")
}

func TestParseClientSAN(t *testing.T) {
	for _, ok := range []string{"dns:a.example.com", "dns:*.example.com", "email:a@b.c", "uri:https://x/y", "ip:::ffff:192.0.2.1", "ip:2001:db8::1"} {
		if _, _, err := model.ParseClientSAN(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "dns", "dns:", "foo:bar", "dns:*", "dns:*.com", "dns:a.*.example.com", "dns:*a.example.com", "email:nobody", "uri:nothing", "ip:300.1.1.1"} {
		if _, _, err := model.ParseClientSAN(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, v, _ := model.ParseClientSAN("ip:::ffff:192.0.2.1"); v != "192.0.2.1" {
		t.Errorf("mapped address not unmapped: %q", v)
	}
}
