package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/cache"
	"github.com/laikait/lotus/internal/config/model"
)

// ---- a small PKI for the tests ----

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte
	up   [][]byte // the chain above it (intermediates only), for clients
	path string   // PEM file of this authority
}

func issue(t *testing.T, parent *testCA, cn string, ca bool, eku []x509.ExtKeyUsage, notBefore, notAfter time.Time, ku ...x509.KeyUsage) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn, Organization: []string{"Test"}},
		NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: eku,
		BasicConstraintsValid: true, IsCA: ca,
	}
	if len(ku) > 0 {
		tmpl.KeyUsage = ku[0]
	}
	if ca {
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	}
	signer, signKey := tmpl, key
	if parent != nil {
		signer, signKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signKey)
	must(t, err)
	cert, err := x509.ParseCertificate(der)
	must(t, err)
	return cert, key, der
}

func newTestCA(t *testing.T, dir, name string, parent *testCA) *testCA {
	t.Helper()
	now := time.Now()
	cert, key, der := issue(t, parent, name, true, nil, now.Add(-time.Hour), now.Add(48*time.Hour), x509.KeyUsageDigitalSignature|x509.KeyUsageCRLSign)
	ca := &testCA{cert: cert, key: key, der: der, path: filepath.Join(dir, name+".pem")}
	if parent != nil {
		ca.up = append([][]byte{der}, parent.up...)
	}
	must(t, os.WriteFile(ca.path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	return ca
}

// client makes a client certificate (with the chain above it, as a client sends it).
func (ca *testCA) client(t *testing.T, cn string) tls.Certificate {
	now := time.Now()
	return ca.clientWith(t, cn, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, now.Add(-time.Hour), now.Add(time.Hour))
}

func (ca *testCA) clientWith(t *testing.T, cn string, eku []x509.ExtKeyUsage, nb, na time.Time) tls.Certificate {
	_, key, der := issue(t, ca, cn, false, eku, nb, na)
	return tls.Certificate{Certificate: append([][]byte{der}, ca.up...), PrivateKey: key}
}

func fingerprintOf(c tls.Certificate) string {
	sum := sha256.Sum256(c.Certificate[0])
	return hex.EncodeToString(sum[:])
}

// ---- a server with several kinds of site on one https listener ----

type mtlsFixture struct {
	h     *harness
	cfg   *model.Config
	root  *testCA
	inter *testCA // issued by root
	sites map[string]certFiles
	srvCA []certFiles
	audit string
}

func newMTLS(t *testing.T, build func(f *mtlsFixture) []model.Site) *mtlsFixture {
	t.Helper()
	dir := t.TempDir()
	f := &mtlsFixture{sites: map[string]certFiles{}}
	f.root = newTestCA(t, dir, "root", nil)
	f.inter = newTestCA(t, dir, "inter", f.root)
	for _, n := range []string{"pub.test", "req.test", "opt.test", "fp.test", "d0.test", "d1.test"} {
		f.sites[n] = validCert(t, n)
		f.srvCA = append(f.srvCA, f.sites[n])
	}
	f.cfg = baseConfig()
	f.cfg.Listeners = []model.Listener{{Name: "https", Address: "127.0.0.1:0", HTTPS: true}}
	f.cfg.Sites = build(f)
	f.audit = filepath.Join(dir, "audit.jsonl")
	f.cfg.AuditLog = f.audit
	f.h = start(t, f.cfg)
	return f
}

func (f *mtlsFixture) mkSite(t *testing.T, name string, ca *model.ClientAuth) model.Site {
	s := siteConf(name, docroot(t, "body-"+name), "https")
	s.TLS = model.TLSManual
	s.Certificate, s.CertificateKey = f.sites[name].certPath, f.sites[name].keyPath
	s.ClientAuth = ca
	return s
}

func auth(mode string, depth int, ca *testCA, fps ...string) *model.ClientAuth {
	return &model.ClientAuth{Mode: mode, CAFiles: []string{ca.path}, VerifyDepth: depth, Fingerprints: fps}
}

// try makes a request over a fresh connection. sni is the name in the handshake, host the Host header.
func (f *mtlsFixture) try(t *testing.T, sni, host string, h2 bool, certs ...tls.Certificate) (int, error) {
	t.Helper()
	status, _, err := f.tryBody(t, sni, host, h2, certs...)
	return status, err
}

func (f *mtlsFixture) client(sni string, h2 bool, certs ...tls.Certificate) *http.Client {
	pool := x509.NewCertPool()
	for _, c := range f.srvCA {
		pool.AddCert(c.cert)
	}
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: sni, InsecureSkipVerify: sni == ""},
		ForceAttemptHTTP2: h2,
	}
	if len(certs) > 0 {
		// Sent whatever the server's list of authorities says: a client that is not careful about it must still be refused.
		cert := certs[0]
		tr.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil }
	}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: tr}
}

func (f *mtlsFixture) tryBody(t *testing.T, sni, host string, h2 bool, certs ...tls.Certificate) (int, string, error) {
	t.Helper()
	c := f.client(sni, h2, certs...)
	defer c.CloseIdleConnections()
	return f.on(t, c, host)
}

func (f *mtlsFixture) on(t *testing.T, c *http.Client, host string) (int, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "https://"+f.h.addr("https")+"/", nil)
	req.Host = host
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b := make([]byte, 256)
	n, _ := resp.Body.Read(b)
	return resp.StatusCode, string(b[:n]), nil
}

func stdSites(t *testing.T) func(f *mtlsFixture) []model.Site {
	return func(f *mtlsFixture) []model.Site {
		return []model.Site{
			f.mkSite(t, "pub.test", nil), // first: the default site of the listener
			f.mkSite(t, "req.test", auth(model.ClientAuthRequired, -1, f.root)),
			f.mkSite(t, "opt.test", auth(model.ClientAuthOptional, -1, f.root)),
			f.mkSite(t, "d0.test", auth(model.ClientAuthRequired, 0, f.root)),
			f.mkSite(t, "d1.test", auth(model.ClientAuthRequired, 1, f.root)),
		}
	}
}

// ---- the tests ----

// What each mode accepts and refuses: no certificate, the right authority, another authority, an expired
// certificate, one made for servers, a chain deeper than verify_depth, and a fingerprint list.
func TestSecurityMTLSModes(t *testing.T) {
	var fpA string
	var clientA tls.Certificate
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		clientA = f.root.client(t, "client-a")
		fpA = fingerprintOf(clientA)
		sites := stdSites(t)(f)
		return append(sites, f.mkSite(t, "fp.test", auth(model.ClientAuthRequired, -1, f.root, fpA)))
	})
	other := newTestCA(t, t.TempDir(), "other", nil)
	now := time.Now()
	good := f.root.client(t, "client-b")
	viaInter := f.inter.client(t, "client-i")
	expired := f.root.clientWith(t, "old", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, now.Add(-48*time.Hour), now.Add(-time.Hour))
	serverOnly := f.root.clientWith(t, "srv", []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, now.Add(-time.Hour), now.Add(time.Hour))
	foreign := other.client(t, "foreign")

	type tc struct {
		name, site string
		certs      []tls.Certificate
		want       int // 0: the connection must be refused
	}
	for _, c := range []tc{
		{"public, no certificate", "pub.test", nil, 200},
		{"required, none", "req.test", nil, 0},
		{"required, good", "req.test", []tls.Certificate{good}, 200},
		{"required, other authority", "req.test", []tls.Certificate{foreign}, 0},
		{"required, expired", "req.test", []tls.Certificate{expired}, 0},
		{"required, server-only key usage", "req.test", []tls.Certificate{serverOnly}, 0},
		{"optional, none", "opt.test", nil, 200},
		{"optional, good", "opt.test", []tls.Certificate{good}, 200},
		{"optional, wrong authority", "opt.test", []tls.Certificate{foreign}, 0},
		{"depth 0, direct", "d0.test", []tls.Certificate{good}, 200},
		{"depth 0, one intermediate", "d0.test", []tls.Certificate{viaInter}, 0},
		{"depth 1, one intermediate", "d1.test", []tls.Certificate{viaInter}, 200},
		{"fingerprint listed", "fp.test", []tls.Certificate{clientA}, 200},
		{"fingerprint not listed", "fp.test", []tls.Certificate{good}, 0},
	} {
		for _, h2 := range []bool{false, true} {
			status, err := f.try(t, c.site, c.site, h2, c.certs...)
			if c.want == 0 {
				if err == nil {
					t.Errorf("%s (h2=%v): got status %d, want the connection refused", c.name, h2, status)
				}
			} else if err != nil || status != c.want {
				t.Errorf("%s (h2=%v): status %d, err %v; want %d", c.name, h2, status, err, c.want)
			}
		}
	}
}

// A public site is never asked for a certificate (no browser prompt), even next to protected sites.
func TestSecurityMTLSPublicSiteIsNotAsked(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	var asked atomic.Int32
	c := f.client("pub.test", false)
	c.Transport.(*http.Transport).TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		asked.Add(1)
		return &tls.Certificate{}, nil
	}
	if status, _, err := f.on(t, c, "pub.test"); err != nil || status != 200 {
		t.Fatalf("status %d err %v", status, err)
	}
	if asked.Load() != 0 {
		t.Fatalf("the public site asked for a client certificate")
	}
	c = f.client("req.test", false)
	c.Transport.(*http.Transport).TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		asked.Add(1)
		return &tls.Certificate{}, nil
	}
	f.on(t, c, "req.test")
	if asked.Load() == 0 {
		t.Fatalf("the protected site did not ask for a certificate")
	}
}

// A connection made for one site (or for none) must not reach a protected site by naming it in Host, whether the
// connection is HTTP/1.1 or HTTP/2, and even when the certificate would be good for the protected site.
func TestSecurityMTLSHostBypass(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	good := f.root.client(t, "client")
	for _, h2 := range []bool{false, true} {
		for _, c := range []struct {
			name, sni, host string
			certs           []tls.Certificate
		}{
			{"public handshake, protected host", "pub.test", "req.test", nil},
			{"no SNI (default site), protected host", "", "req.test", nil},
			{"optional handshake with a good certificate, required host", "opt.test", "req.test", []tls.Certificate{good}},
			{"optional handshake, depth host", "opt.test", "d1.test", []tls.Certificate{good}},
		} {
			status, err := f.try(t, c.sni, c.host, h2, c.certs...)
			if err != nil || status != http.StatusMisdirectedRequest {
				t.Errorf("%s (h2=%v): status %d err %v; want 421", c.name, h2, status, err)
			}
		}
	}
	// And the protected site itself answers on its own handshake.
	if status, err := f.try(t, "req.test", "req.test", true, good); err != nil || status != 200 {
		t.Errorf("own handshake: %d %v", status, err)
	}
}

// A connection that is already open loses its trust when a reload changes the policy: the next request on it is
// answered 421, and a new connection is checked by the new policy.
func TestSecurityMTLSReloadChangesOpenConnections(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	good := f.root.client(t, "client")
	c := f.client("req.test", false, good)
	defer c.CloseIdleConnections()
	if status, _, err := f.on(t, c, "req.test"); err != nil || status != 200 {
		t.Fatalf("before: %d %v", status, err)
	}
	anon := f.client("opt.test", false)
	defer anon.CloseIdleConnections()
	if status, _, err := f.on(t, anon, "opt.test"); err != nil || status != 200 {
		t.Fatalf("anonymous before: %d %v", status, err)
	}

	// Another authority replaces the old one, and the optional site becomes required.
	next := newTestCA(t, t.TempDir(), "next", nil)
	cfg := *f.cfg
	cfg.Sites = []model.Site{
		f.mkSite(t, "pub.test", nil),
		f.mkSite(t, "req.test", auth(model.ClientAuthRequired, -1, next)),
		f.mkSite(t, "opt.test", auth(model.ClientAuthRequired, -1, f.root)),
	}
	must(t, f.h.srv.Reload(&cfg))

	if status, _, err := f.on(t, c, "req.test"); err != nil || status != http.StatusMisdirectedRequest {
		t.Errorf("replaced authority, open connection: %d %v; want 421", status, err)
	}
	if status, _, err := f.on(t, anon, "opt.test"); err != nil || status != http.StatusMisdirectedRequest {
		t.Errorf("tightened site, anonymous open connection: %d %v; want 421", status, err)
	}
	if _, err := f.try(t, "req.test", "req.test", false, good); err == nil {
		t.Errorf("a new connection with the old authority's certificate was accepted")
	}
	if status, err := f.try(t, "req.test", "req.test", false, next.client(t, "n")); err != nil || status != 200 {
		t.Errorf("a new connection with the new authority's certificate: %d %v", status, err)
	}
}

// A reload with a trust bundle that can't be read fails and the running policy stays.
func TestSecurityMTLSBadTrustBundleKeepsThePolicy(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	bad := filepath.Join(t.TempDir(), "empty.pem")
	must(t, os.WriteFile(bad, []byte("not a certificate\n"), 0o644))
	for name, path := range map[string]string{"no certificate in the file": bad, "missing file": bad + ".nope"} {
		cfg := *f.cfg
		cfg.Sites = []model.Site{
			f.mkSite(t, "pub.test", nil),
			f.mkSite(t, "req.test", &model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: -1}),
		}
		if err := f.h.srv.Reload(&cfg); err == nil {
			t.Errorf("%s: the reload was accepted", name)
		}
	}
	if _, err := f.try(t, "req.test", "req.test", false); err == nil {
		t.Errorf("the running policy was lost: an anonymous client got in")
	}
	if status, err := f.try(t, "req.test", "req.test", false, f.root.client(t, "c")); err != nil || status != 200 {
		t.Errorf("the running policy no longer accepts its clients: %d %v", status, err)
	}
}

// What PHP is told, and what a client can't forge.
func TestSecurityMTLSIdentitySpoofing(t *testing.T) {
	paramsOf := func(r *http.Request) map[string]string {
		m := map[string]string{}
		for _, p := range phpParams(phpEnv{r: r, root: t.TempDir(), scriptName: "/index.php",
			extra: map[string]string{"SSL_CLIENT_VERIFY": "SUCCESS", "SSL_CLIENT_S_DN": "CN=forged"}}) {
			m[p.Name] = p.Value
		}
		return m
	}
	req := func(spoof bool) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "https://x.test/index.php", nil)
		r.TLS = &tls.ConnectionState{}
		if spoof {
			r.Header.Set("SSL-Client-Verify", "SUCCESS")
			r.Header.Set("X-SSL-Client-S-DN", "CN=forged")
			r.Header.Set("X_SSL_Client_Verify", "SUCCESS")
		}
		return r
	}

	// A site without client_auth: nothing is set, and .htaccess can't set the names either.
	m := paramsOf(req(false))
	for k := range m {
		if strings.HasPrefix(k, "SSL_CLIENT_") {
			t.Errorf("site without client_auth: %s is set", k)
		}
	}

	// A protected site, anonymous client.
	r := req(true)
	stripClientCertHeaders(r.Header)
	for k := range r.Header {
		if strings.Contains(strings.ToLower(k), "ssl") {
			t.Errorf("header %q survived", k)
		}
	}
	m = paramsOf(r.WithContext(withClientAuth(r, nil)))
	if m["SSL_CLIENT_VERIFY"] != "NONE" || m["SSL_CLIENT_S_DN"] != "" {
		t.Errorf("anonymous: VERIFY=%q S_DN=%q", m["SSL_CLIENT_VERIFY"], m["SSL_CLIENT_S_DN"])
	}

	// A verified client.
	id := &clientIdentity{subject: "CN=real", issuer: "CN=ca", serial: "AB", fingerprint: "ff"}
	m = paramsOf(r.WithContext(withClientAuth(r, id)))
	if m["SSL_CLIENT_VERIFY"] != "SUCCESS" || m["SSL_CLIENT_S_DN"] != "CN=real" || m["SSL_CLIENT_I_DN"] != "CN=ca" ||
		m["SSL_CLIENT_M_SERIAL"] != "AB" || m["SSL_CLIENT_FINGERPRINT"] != "ff" {
		t.Errorf("verified: %v", m)
	}
}

func withClientAuth(r *http.Request, id *clientIdentity) context.Context {
	return context.WithValue(r.Context(), clientAuthKey{}, clientAuthResult{id})
}

// A site that asks for client certificates never serves a cached response.
func TestSecurityMTLSSkipsTheCache(t *testing.T) {
	route := &model.Route{Cache: &model.RouteCache{Zone: "z"}}
	rt := &siteRuntime{caches: map[string]*cache.Store{"z": cache.New(1<<20, 1<<10)}}
	r := httptest.NewRequest(http.MethodGet, "https://x.test/", nil)
	if rt.cacheFor(route, r, "https") == nil {
		t.Fatal("control: the cache is not used for an ordinary site")
	}
	rt.clientAuth = &clientAuthPolicy{}
	if rt.cacheFor(route, r, "https") != nil {
		t.Fatal("a site with client_auth used the cache")
	}
}

// Refusals are in the audit log (a fixed reason, no certificate details) and in the metrics counters.
func TestSecurityMTLSAuditAndMetrics(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	good := f.root.client(t, "client-with-a-name-nobody-should-log")
	f.try(t, "req.test", "req.test", false)                                                     // no certificate
	f.try(t, "req.test", "req.test", false, newTestCA(t, t.TempDir(), "o", nil).client(t, "x")) // wrong authority
	f.try(t, "pub.test", "req.test", false)                                                     // misdirected
	f.try(t, "req.test", "req.test", false, good)                                               // verified
	f.try(t, "opt.test", "opt.test", false)                                                     // anonymous

	recs := auditRecords(t, f.h, f.audit)
	reasons := map[string]bool{}
	for _, r := range eventsOf(recs, "tls.client_auth_denied") {
		reasons[r.Reason] = true
		if r.Site != "req.test" || r.SourceIP == "" || r.Outcome != audit.Denied {
			t.Errorf("record: %+v", r)
		}
	}
	if !reasons["no_certificate"] || !reasons["untrusted"] {
		t.Errorf("handshake refusals recorded: %v", reasons)
	}
	if mis := eventsOf(recs, "http.client_auth_misdirected"); len(mis) == 0 || mis[0].Reason != "site_mismatch" || mis[0].Status != 421 {
		t.Errorf("misdirected: %+v", mis)
	}
	raw, _ := os.ReadFile(f.audit)
	if strings.Contains(string(raw), "nobody-should-log") {
		t.Errorf("a certificate name reached the audit log")
	}

	st := f.h.srv.siteStatsFor("req.test")
	if st.clientAuth[clientAuthVerified].Load() != 1 || st.clientAuth[clientAuthRefused].Load() < 3 {
		t.Errorf("req.test counters: verified %d refused %d", st.clientAuth[clientAuthVerified].Load(), st.clientAuth[clientAuthRefused].Load())
	}
	if f.h.srv.siteStatsFor("opt.test").clientAuth[clientAuthAnonymous].Load() != 1 {
		t.Errorf("opt.test anonymous counter")
	}
}

// A trust bundle that is missing or holds no certificate stops the start.
func TestSecurityMTLSBadTrustBundleStopsTheStart(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.pem")
	must(t, os.WriteFile(empty, []byte("nothing\n"), 0o644))
	for name, path := range map[string]string{"empty": empty, "missing": filepath.Join(dir, "none.pem")} {
		cert := validCert(t, "x.test")
		s := siteConf("x.test", docroot(t, "x"), "https")
		s.TLS, s.Certificate, s.CertificateKey = model.TLSManual, cert.certPath, cert.keyPath
		s.ClientAuth = &model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: -1}
		cfg := baseConfig(s)
		cfg.Listeners = []model.Listener{{Name: "https", Address: "127.0.0.1:0", HTTPS: true}}
		if _, err := New(cfg, Options{}); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
}

// The client's key has to be one that signs (a certificate whose key usage lacks digitalSignature can't prove
// possession in a handshake), and a verification that is reused never outlives the certificate.
func TestSecurityMTLSKeyUsageAndExpiryOfReusedResult(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir, "ca", nil)
	p, err := newClientAuthPolicy(auth(model.ClientAuthRequired, -1, ca))
	must(t, err)
	state := func(c tls.Certificate) *tls.ConnectionState {
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		must(t, err)
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	}
	now := time.Now()
	eku := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}

	_, key, der := issue(t, ca, "enc", false, eku, now.Add(-time.Hour), now.Add(time.Hour), x509.KeyUsageKeyEncipherment)
	if _, err := p.verify(state(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}), now); err == nil {
		t.Errorf("a certificate whose key can't sign was accepted")
	}

	short := ca.clientWith(t, "short", eku, now.Add(-time.Hour), now.Add(2*time.Second))
	st := state(short)
	for i := 0; i < 2; i++ { // the second call is answered from the reused result
		if id, err := p.verify(st, now); err != nil || id == nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if len(p.seen) != 1 {
		t.Errorf("the result was not reused: %d entries", len(p.seen))
	}
	for k, v := range p.seen { // a marker shows that the third call is answered from the entry
		v.id = &clientIdentity{subject: "from-the-cache"}
		p.seen[k] = v
	}
	if id, err := p.verify(st, now); err != nil || id == nil || id.subject != "from-the-cache" {
		t.Errorf("the reused result was not used: %+v %v", id, err)
	}
	if _, err := p.verify(st, now.Add(3*time.Second)); err == nil {
		t.Errorf("a reused result outlived the certificate")
	}
	// A clock set back does not stretch the reuse, nor reach a time before the certificate was valid.
	for k, v := range p.seen {
		v.id = &clientIdentity{subject: "from-the-cache"}
		p.seen[k] = v
	}
	long := ca.clientWith(t, "long", eku, now.Add(-time.Hour), now.Add(time.Hour))
	p.seen = map[[32]byte]verifiedChain{}
	if _, err := p.verify(state(long), now); err != nil {
		t.Fatal(err)
	}
	for k, v := range p.seen {
		v.id = &clientIdentity{subject: "from-the-cache"}
		p.seen[k] = v
	}
	if id, _ := p.verify(state(long), now.Add(5*time.Second)); id == nil || id.subject != "from-the-cache" {
		t.Errorf("control: a reuse within the window was not served from the entry")
	}
	if id, err := p.verify(state(long), now.Add(-5*time.Second)); err != nil || (id != nil && id.subject == "from-the-cache") {
		t.Errorf("a result was reused with the clock set back: %+v %v", id, err)
	}
}

// RFC 2253 names keep the grouping of attributes of one relative name.
func TestDNStringKeepsRelativeNames(t *testing.T) {
	multi := pkix.RDNSequence{{{Type: []int{2, 5, 4, 3}, Value: "alice"}, {Type: []int{2, 5, 4, 11}, Value: "ops"}}}
	split := pkix.RDNSequence{{{Type: []int{2, 5, 4, 3}, Value: "alice"}}, {{Type: []int{2, 5, 4, 11}, Value: "ops"}}}
	a, b := marshalDN(t, multi), marshalDN(t, split)
	if x, y := dnString(a, pkix.Name{}), dnString(b, pkix.Name{}); x == y || !strings.Contains(x, "+") {
		t.Errorf("one relative name %q and two %q are not told apart", x, y)
	}
}

func marshalDN(t *testing.T, s pkix.RDNSequence) []byte {
	b, err := asn1.Marshal(s)
	must(t, err)
	return b
}

// A trust bundle whose authority names are too many to send as a hint still works for verification.
func TestSecurityMTLSLargeBundle(t *testing.T) {
	dir := t.TempDir()
	var good *testCA
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		good = f.root
		var bundle []byte
		now := time.Now()
		for i := 0; i < 230; i++ {
			// A long name each, so that the names together are far too long to send as a hint.
			_, _, der := issue(t, nil, strings.Repeat("n", 250)+string(rune('a'+i%26))+string(rune('a'+i/26)), true, nil, now.Add(-time.Hour), now.Add(time.Hour))
			bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
		}
		rb, _ := os.ReadFile(f.root.path)
		path := filepath.Join(dir, "big.pem")
		must(t, os.WriteFile(path, append(bundle, rb...), 0o644))
		return []model.Site{f.mkSite(t, "pub.test", nil), f.mkSite(t, "req.test", &model.ClientAuth{
			Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: -1})}
	})
	if p := f.h.srv.gen.Load().tables["https"]; p == nil {
		t.Fatal("no table")
	}
	for _, h2 := range []bool{false, true} {
		if status, err := f.try(t, "req.test", "req.test", h2, good.client(t, "c")); err != nil || status != 200 {
			t.Errorf("large bundle (h2=%v): %d %v", h2, status, err)
		}
		if _, err := f.try(t, "req.test", "req.test", h2); err == nil {
			t.Errorf("large bundle: an anonymous client got in")
		}
	}
}

// HTTP/2 is negotiated on protected sites (the tests above would also pass over HTTP/1.1).
func TestSecurityMTLSNegotiatesHTTP2(t *testing.T) {
	f := newMTLS(t, stdSites(t))
	c := f.client("req.test", true, f.root.client(t, "c"))
	defer c.CloseIdleConnections()
	req, _ := http.NewRequest(http.MethodGet, "https://"+f.h.addr("https")+"/", nil)
	req.Host = "req.test"
	resp, err := c.Do(req)
	must(t, err)
	resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Errorf("negotiated %s on a protected site", resp.Proto)
	}
}

// An empty key usage extension is still a key usage that does not allow signing.
func TestSecurityMTLSEmptyKeyUsageIsRefused(t *testing.T) {
	ca := newTestCA(t, t.TempDir(), "ca", nil)
	p, err := newClientAuthPolicy(auth(model.ClientAuthRequired, -1, ca))
	must(t, err)
	now := time.Now()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "empty"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 15}, Critical: true, Value: []byte{0x03, 0x01, 0x00}}}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	must(t, err)
	leaf, _ := x509.ParseCertificate(der)
	if _, err := p.verify(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}, now); err == nil {
		t.Errorf("a certificate with an empty key usage was accepted")
	}
}

// A client_ca that lists a client certificate itself (pinning) works with a client that picks its certificate the
// ordinary way, which needs the authority hint to be left out.
func TestSecurityMTLSPinnedCertificate(t *testing.T) {
	var pinned tls.Certificate
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		other := newTestCA(t, t.TempDir(), "issuer-not-trusted", nil)
		pinned = other.client(t, "alice")
		path := filepath.Join(t.TempDir(), "pinned.pem")
		// A bundle with an authority and a pinned certificate: the authority hint must stay off, or a client that
		// chooses its certificate by the hint would not offer the pinned one.
		caPEM, _ := os.ReadFile(f.root.path)
		must(t, os.WriteFile(path, append(caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pinned.Certificate[0]})...), 0o644))
		return []model.Site{f.mkSite(t, "pub.test", nil), f.mkSite(t, "req.test",
			&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: -1})}
	})
	c := f.client("req.test", false)
	c.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{pinned} // chosen by crypto/tls
	defer c.CloseIdleConnections()
	if status, _, err := f.on(t, c, "req.test"); err != nil || status != 200 {
		t.Errorf("pinned certificate: %d %v", status, err)
	}
	if _, err := f.try(t, "req.test", "req.test", false, newTestCA(t, t.TempDir(), "stranger", nil).client(t, "someone-else")); err == nil {
		t.Errorf("a certificate that is not the pinned one was accepted")
	}
}

// Control characters of a name don't reach the FastCGI value.
func TestPrintableReplacesControlCharacters(t *testing.T) {
	if got := printable("CN=a\x00b\n"); got != "CN=a?b?" {
		t.Errorf("%q", got)
	}
}

// A pinned certificate is trusted as itself only: another certificate signed with its key is not accepted, and it
// does not count as an authority.
func TestSecurityMTLSPinnedCertificateIsNoAuthority(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	eku := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	pinnedCert, pinnedKey, pinnedDER := issue(t, nil, "pinned", false, eku, now.Add(-time.Hour), now.Add(time.Hour)) // self-signed, not a CA
	path := filepath.Join(dir, "pin.pem")
	must(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pinnedDER}), 0o644))
	p, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: -1})
	must(t, err)

	if !p.pool.Equal(x509.NewCertPool()) {
		t.Errorf("a pinned certificate is in the pool of authorities (a version 1 certificate there could sign others)")
	}

	// A certificate made by the pinned one (the key signs; crypto/x509 would take a v1 certificate as an authority).
	pinnedAsCA := &testCA{cert: pinnedCert, key: pinnedKey}
	forged := pinnedAsCA.client(t, "forged")
	leaf, _ := x509.ParseCertificate(forged.Certificate[0])
	if _, err := p.verify(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}, now); err == nil {
		t.Errorf("a certificate signed by a pinned certificate was accepted")
	}
	if id, err := p.verify(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{pinnedCert}}, now); err != nil || id == nil {
		t.Errorf("the pinned certificate itself was refused: %v", err)
	}
	if _, err := p.verify(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{pinnedCert}}, now.Add(2*time.Hour)); err == nil {
		t.Errorf("an expired pinned certificate was accepted")
	}
}

// A request that arrives over HTTP/3 (a QUIC connection that outlived a reload) is never admitted to a protected site.
func TestSecurityMTLSRefusesHTTP3Requests(t *testing.T) {
	h := &listenerHandler{srv: &Server{}, listener: "l"}
	site := &siteRuntime{site: &model.Site{Name: "s"}, stats: &siteStats{}, clientAuth: &clientAuthPolicy{mode: model.ClientAuthOptional}}
	r := httptest.NewRequest(http.MethodGet, "https://s.test/", nil)
	r.TLS, r.ProtoMajor = &tls.ConnectionState{}, 3
	w := httptest.NewRecorder()
	if _, ok := h.admitClientAuth(w, r, site, site, netip.Addr{}); ok || w.Code != http.StatusMisdirectedRequest {
		t.Errorf("admitted=%v status=%d", ok, w.Code)
	}
}

// A pinned certificate gets the same checks of use as any other: client authentication in its extended key usage,
// no critical extension the server does not understand, depth 0 is fine for it, and validity dates.
func TestSecurityMTLSPinnedCertificateChecks(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	policyFor := func(der []byte) *clientAuthPolicy {
		path := filepath.Join(dir, "pin.pem")
		must(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
		p, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{path}, VerifyDepth: 0})
		must(t, err)
		return p
	}
	make1 := func(eku []x509.ExtKeyUsage, nb time.Time, extra ...pkix.Extension) *x509.Certificate {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "pin"}, NotBefore: nb,
			NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: eku, ExtraExtensions: extra}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		must(t, err)
		c, _ := x509.ParseCertificate(der)
		return c
	}
	client := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	crit := pkix.Extension{Id: []int{1, 3, 6, 1, 4, 1, 99999, 1}, Critical: true, Value: []byte{0x05, 0x00}}
	for name, tc := range map[string]struct {
		cert *x509.Certificate
		ok   bool
	}{
		"client auth, depth 0":  {make1(client, now.Add(-time.Hour)), true},
		"no extended key usage": {make1(nil, now.Add(-time.Hour)), true},
		"server auth only":      {make1([]x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, now.Add(-time.Hour)), false},
		"critical extension":    {make1(client, now.Add(-time.Hour), crit), false},
		"not yet valid":         {make1(client, now.Add(time.Minute)), false},
	} {
		_, err := policyFor(tc.cert.Raw).verify(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{tc.cert}}, now)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tc.ok)
		}
	}
}
