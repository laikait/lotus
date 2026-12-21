package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
)

type tcert struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte
}

func mkCert(t *testing.T, parent *tcert, cn string, ca bool, usage []x509.ExtKeyUsage, notAfter time.Time, ips ...net.IP) *tcert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<60))
	tm := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: usage, BasicConstraintsValid: true, IsCA: ca, IPAddresses: ips}
	if ca {
		tm.KeyUsage |= x509.KeyUsageCertSign
	}
	signer, sk := tm, key
	if parent != nil {
		signer, sk = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tm, signer, &key.PublicKey, sk)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &tcert{c, key, der}
}

func (c *tcert) writePEM(t *testing.T, dir, name string) (certPath, keyPath string) {
	t.Helper()
	certPath, keyPath = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.der}), 0o644); err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(c.key)
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return
}

func (c *tcert) tls() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{c.der}, PrivateKey: c.key}
}

func TestAdminClientCertificates(t *testing.T) {
	dir := t.TempDir()
	hour := time.Now().Add(time.Hour)
	srvCA := mkCert(t, nil, "server ca", true, nil, hour)
	srv := mkCert(t, srvCA, "admin", false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, hour, net.ParseIP("127.0.0.1"))
	clientCA := mkCert(t, nil, "client ca", true, nil, hour)
	otherCA := mkCert(t, nil, "other ca", true, nil, hour)
	crt, key := srv.writePEM(t, dir, "srv")
	caPath, _ := clientCA.writePEM(t, dir, "clientca")
	leafCA, _ := srvCA.writePEM(t, dir, "srvca")
	_ = leafCA

	tc, err := adminTLSConfig(&model.Admin{Certificate: crt, CertificateKey: key, ClientAuth: "required", ClientCA: []string{caPath}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("sign-in page")) }))
	ts.TLS = tc
	ts.StartTLS()
	defer ts.Close()

	roots := x509.NewCertPool()
	roots.AddCert(srvCA.cert)
	try := func(certs ...tls.Certificate) error {
		c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, Certificates: certs}}}
		defer c.CloseIdleConnections()
		resp, err := c.Get(ts.URL)
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
	use := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if err := try(mkCert(t, clientCA, "alice", false, use, hour).tls()); err != nil {
		t.Errorf("a certificate of the client authority was refused: %v", err)
	}
	if err := try(); err == nil {
		t.Errorf("no certificate was accepted")
	}
	if err := try(mkCert(t, otherCA, "mallory", false, use, hour).tls()); err == nil {
		t.Errorf("a certificate of another authority was accepted")
	}
	if err := try(mkCert(t, clientCA, "old", false, use, time.Now().Add(-time.Minute)).tls()); err == nil {
		t.Errorf("an expired certificate was accepted")
	}
	if err := try(mkCert(t, clientCA, "server-only", false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, hour).tls()); err == nil {
		t.Errorf("a certificate made for servers was accepted as a client")
	}

	// A file that is not an authority, or holds nothing, is refused at start.
	leafPath, _ := mkCert(t, clientCA, "leaf", false, use, hour).writePEM(t, dir, "leaf")
	empty := filepath.Join(dir, "empty.pem")
	_ = os.WriteFile(empty, []byte("nothing"), 0o644)
	for name, files := range map[string][]string{"a leaf in client_ca": {leafPath}, "no certificate": {empty}, "missing": {filepath.Join(dir, "none.pem")}} {
		if _, err := adminTLSConfig(&model.Admin{Certificate: crt, CertificateKey: key, ClientAuth: "required", ClientCA: files}); err == nil {
			t.Errorf("%s: no error", name)
		} else if name == "a leaf in client_ca" && !strings.Contains(err.Error(), "not a certificate authority") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Off: no certificate asked.
	off, err := adminTLSConfig(&model.Admin{Certificate: crt, CertificateKey: key})
	if err != nil || off.ClientAuth != tls.NoClientCert {
		t.Errorf("client_auth off asked for certificates: %v %v", err, off.ClientAuth)
	}
}
