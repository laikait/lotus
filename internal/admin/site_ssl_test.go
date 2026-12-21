package admin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/control"
)

// testPair makes a self-signed certificate and its key as PEM text.
func testPair(t *testing.T, names []string, notAfter time.Time) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
}

func jsonBody(t *testing.T, cert, key string) string {
	b, err := json.Marshal(map[string]string{"certificate": cert, "key": key})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallOwnCertificateOnASite(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	web := filepath.ToSlash(filepath.Join(dir, "web"))
	if rec := e.do("POST", "/v1/site-files", `{"name":"shop.example.com","aliases":["www.shop.example.com"],"root":"`+web+`","create_root":true}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	siteFile := e.srv.opts.Sites.File("shop.example.com")
	before, _ := os.ReadFile(siteFile)
	certDir := filepath.Join(dir, "certs", "shop.example.com")
	good, goodKey := testPair(t, []string{"shop.example.com", "*.shop.example.com"}, time.Now().Add(90*24*time.Hour))
	other, otherKey := testPair(t, []string{"other.example.org"}, time.Now().Add(90*24*time.Hour))
	old, oldKey := testPair(t, []string{"shop.example.com"}, time.Now().Add(-time.Hour))
	put := func(c, k string) int {
		return e.do("PUT", "/v1/site-files/shop.example.com/certificate", jsonBody(t, c, k), csrf, cookie).Code
	}

	// Every wrong pair is refused and leaves nothing behind.
	for name, c := range map[string]struct{ cert, key string }{
		"another name": {other, otherKey}, "expired": {old, oldKey}, "key of another certificate": {good, otherKey},
		"not PEM": {"hello", "world"}, "password protected key": {good, strings.Replace(goodKey, "PRIVATE KEY", "ENCRYPTED PRIVATE KEY", 2)},
	} {
		if code := put(c.cert, c.key); code != 422 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if _, err := os.Stat(certDir); err == nil {
		t.Error("a refused certificate left files behind")
	}
	if now, _ := os.ReadFile(siteFile); string(now) != string(before) {
		t.Error("a refused certificate changed the site file")
	}

	// The real one.
	rec := e.do("PUT", "/v1/site-files/shop.example.com/certificate", jsonBody(t, good, goodKey), csrf, cookie)
	if rec.Code != 200 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Error("the answer carries the key")
	}
	text, _ := os.ReadFile(siteFile)
	for _, want := range []string{"tls manual", `certificate "` + filepath.ToSlash(filepath.Join(certDir, "fullchain.pem")) + `"`, `certificate_key "` + filepath.ToSlash(filepath.Join(certDir, "privkey.pem")) + `"`} {
		if !strings.Contains(string(text), want) {
			t.Errorf("site file lacks %s:\n%s", want, text)
		}
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(filepath.Join(certDir, "privkey.pem")); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("the key is not private: %v %v", st, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(certDir, "fullchain.pem")); !strings.Contains(string(got), "BEGIN CERTIFICATE") {
		t.Error("the certificate was not written")
	}
	// The site is still editable and says it uses its own certificate.
	rec = e.do("GET", "/v1/site-files", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"tls":"manual"`) || !strings.Contains(rec.Body.String(), `"editable":true`) {
		t.Errorf("list: %s", rec.Body)
	}
	na := time.Now().Add(90 * 24 * time.Hour)
	e.backend.certs = []control.Certificate{{Name: "shop.example.com", Domains: []string{"shop.example.com"}, Issuer: "Own CA", NotAfter: &na, Source: "file", Site: "shop.example.com", Status: "ok"}}
	rec = e.do("GET", "/v1/site-files/shop.example.com/ssl", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"mode":"manual"`) || !strings.Contains(rec.Body.String(), `"found":true`) || !strings.Contains(rec.Body.String(), "Own CA") {
		t.Errorf("ssl view: %s", rec.Body)
	}

	// A refused reload puts everything back, certificate files included.
	good2, good2Key := testPair(t, []string{"shop.example.com"}, time.Now().Add(30*24*time.Hour))
	prev, _ := os.ReadFile(filepath.Join(certDir, "fullchain.pem"))
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "boom", nil)
	if code := put(good2, good2Key); code != 422 {
		t.Errorf("refused reload: %d", code)
	}
	e.backend.reloadErr = nil
	if got, _ := os.ReadFile(filepath.Join(certDir, "fullchain.pem")); string(got) != string(prev) {
		t.Error("the certificate of a refused change stayed")
	}

	// Only an admin installs; a viewer can read the state.
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec = e.do("PUT", "/v1/site-files/shop.example.com/certificate", jsonBody(t, good, goodKey), vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer install: %d", rec.Code)
	}
	if rec = e.do("GET", "/v1/site-files/shop.example.com/ssl", "", "", vcookie); rec.Code != 200 {
		t.Errorf("viewer view: %d", rec.Code)
	}
	// A site that is not made here has nothing to install into.
	if rec = e.do("PUT", "/v1/site-files/none.example.com/certificate", jsonBody(t, good, goodKey), csrf, cookie); rec.Code != 404 {
		t.Errorf("unknown site: %d", rec.Code)
	}
}

func TestAutomaticSiteShowsItsCertificateAndTheNameToRenew(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	web := filepath.ToSlash(filepath.Join(dir, "web"))
	if rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443","http":"0.0.0.0:80"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("https setup: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", "/v1/site-files", `{"name":"blog.example.com","aliases":["www.blog.example.com"],"root":"`+web+`","create_root":true,"tls":"automatic"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	na := time.Now().Add(60 * 24 * time.Hour)
	e.backend.certs = []control.Certificate{{Name: "blog.example.com", Domains: []string{"blog.example.com", "www.blog.example.com"}, Issuer: "R11", NotAfter: &na, Managed: true, Source: "acme", Status: "ok"}}
	rec := e.do("GET", "/v1/site-files/blog.example.com/ssl", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"renew_name":"blog.example.com"`) || !strings.Contains(rec.Body.String(), `"found":true`) {
		t.Errorf("ssl view: %s", rec.Body)
	}
}
