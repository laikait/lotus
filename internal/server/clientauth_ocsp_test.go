package server

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"golang.org/x/crypto/ocsp"
)

// ocspClient makes a client certificate of ca whose OCSP responder is url ("" for none).
func ocspClient(t *testing.T, ca *testCA, url string) tls.Certificate {
	t.Helper()
	key := ca.key
	_ = key
	c, k, der := issueWith(t, ca, func(tm *x509.Certificate) {
		if url != "" {
			tm.OCSPServer = []string{url}
		}
	})
	_ = c
	return tls.Certificate{Certificate: append([][]byte{der}, ca.up...), PrivateKey: k}
}

func issueWith(t *testing.T, ca *testCA, mod func(*x509.Certificate)) (*x509.Certificate, any, []byte) {
	t.Helper()
	cert, key, der := issue(t, ca, "ocsp-client", false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	// issue has no hook for extra fields: sign a second time with the same key and the field set.
	tmpl := *cert
	tmpl.Raw, tmpl.RawTBSCertificate, tmpl.RawSubject, tmpl.RawIssuer, tmpl.RawSubjectPublicKeyInfo = nil, nil, nil, nil, nil
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl.SerialNumber = serial
	mod(&tmpl)
	der2, err := x509.CreateCertificate(rand.Reader, &tmpl, ca.cert, &key.PublicKey, ca.key)
	must(t, err)
	cert2, err := x509.ParseCertificate(der2)
	must(t, err)
	_ = der
	return cert2, key, der2
}

type fakeResponder struct {
	srv   *httptest.Server
	hits  atomic.Int32
	reply func(req *ocsp.Request) []byte // nil: answer 500
}

func newResponder(t *testing.T, reply func(req *ocsp.Request) []byte) *fakeResponder {
	f := &fakeResponder{reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		req, err := ocsp.ParseRequest(body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		var out []byte
		if f.reply != nil {
			out = f.reply(req)
		}
		if out == nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/ocsp-response")
		w.Write(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// answer signs a response with signer (the issuing authority unless a test says otherwise).
func answer(t *testing.T, ca *testCA, signer *testCA, req *ocsp.Request, status int, thisUpdate, nextUpdate time.Time) []byte {
	t.Helper()
	tm := ocsp.Response{Status: status, SerialNumber: req.SerialNumber, ThisUpdate: thisUpdate, NextUpdate: nextUpdate}
	if status == ocsp.Revoked {
		tm.RevokedAt, tm.RevocationReason = thisUpdate, ocsp.KeyCompromise
	}
	der, err := ocsp.CreateResponse(ca.cert, signer.cert, tm, signer.key)
	must(t, err)
	return der
}

func ocspPolicy(t *testing.T, ca *testCA, mode string) *clientAuthPolicy {
	t.Helper()
	p, err := newClientAuthPolicy(&model.ClientAuth{Mode: model.ClientAuthRequired, CAFiles: []string{ca.path}, VerifyDepth: -1, OCSP: mode})
	must(t, err)
	return p
}

func TestSecurityMTLSOCSP(t *testing.T) {
	ca := newTestCA(t, t.TempDir(), "ocspca", nil)
	stranger := newTestCA(t, t.TempDir(), "stranger", nil)
	now := time.Now()
	good := func(req *ocsp.Request) []byte {
		return answer(t, ca, ca, req, ocsp.Good, now.Add(-time.Minute), now.Add(time.Hour))
	}
	revoked := func(req *ocsp.Request) []byte {
		return answer(t, ca, ca, req, ocsp.Revoked, now.Add(-time.Minute), now.Add(time.Hour))
	}
	forgedGood := func(req *ocsp.Request) []byte {
		return answer(t, ca, stranger, req, ocsp.Good, now.Add(-time.Minute), now.Add(time.Hour))
	}
	forgedRevoked := func(req *ocsp.Request) []byte {
		return answer(t, ca, stranger, req, ocsp.Revoked, now.Add(-time.Minute), now.Add(time.Hour))
	}
	stale := func(req *ocsp.Request) []byte {
		return answer(t, ca, ca, req, ocsp.Good, now.Add(-2*time.Hour), now.Add(-time.Hour))
	}
	unknown := func(req *ocsp.Request) []byte {
		return answer(t, ca, ca, req, ocsp.Unknown, now.Add(-time.Minute), now.Add(time.Hour))
	}

	for name, tc := range map[string]struct {
		reply      func(*ocsp.Request) []byte
		soft, hard string
	}{
		"good":               {good, "", ""},
		"revoked":            {revoked, "revoked", "revoked"},
		"responder error":    {nil, "", "ocsp_unavailable"},
		"forged good":        {forgedGood, "", "ocsp_unavailable"},
		"forged revoked":     {forgedRevoked, "", "ocsp_unavailable"},
		"answer out of date": {stale, "", "ocsp_unavailable"},
		"status unknown":     {unknown, "", "ocsp_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newResponder(t, tc.reply)
			cert := ocspClient(t, ca, r.srv.URL)
			_, err := ocspPolicy(t, ca, "soft").verify(stateOf(cert), now)
			wantReason(t, "soft", err, tc.soft)
			_, err = ocspPolicy(t, ca, "hard").verify(stateOf(cert), now)
			wantReason(t, "hard", err, tc.hard)
		})
	}

	t.Run("no responder in the certificate", func(t *testing.T) {
		cert := ocspClient(t, ca, "")
		_, err := ocspPolicy(t, ca, "soft").verify(stateOf(cert), now)
		wantReason(t, "soft", err, "")
		_, err = ocspPolicy(t, ca, "hard").verify(stateOf(cert), now)
		wantReason(t, "hard", err, "ocsp_unavailable")
	})

	t.Run("off never asks", func(t *testing.T) {
		r := newResponder(t, revoked)
		_, err := ocspPolicy(t, ca, "").verify(stateOf(ocspClient(t, ca, r.srv.URL)), now)
		wantReason(t, "off", err, "")
		if r.hits.Load() != 0 {
			t.Errorf("the responder was asked %d times with client_ocsp off", r.hits.Load())
		}
	})

	t.Run("answers are cached and the cache ends", func(t *testing.T) {
		r := newResponder(t, func(req *ocsp.Request) []byte {
			return answer(t, ca, ca, req, ocsp.Good, now.Add(-time.Minute), now.Add(10*time.Minute))
		})
		p := ocspPolicy(t, ca, "hard")
		cert := ocspClient(t, ca, r.srv.URL)
		for i := 0; i < 3; i++ {
			if _, err := p.verify(stateOf(cert), now.Add(time.Duration(i)*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		if n := r.hits.Load(); n != 1 {
			t.Errorf("asked %d times for 3 checks, want 1", n)
		}
		// Twenty minutes later the answer (valid for ten) is gone, so the responder is asked again.
		_, _ = p.verify(stateOf(cert), now.Add(20*time.Minute))
		if n := r.hits.Load(); n != 2 {
			t.Errorf("asked %d times after the answer expired, want 2", n)
		}
	})

	t.Run("a revocation is noticed when the cached good answer ends", func(t *testing.T) {
		var gone atomic.Bool
		r := newResponder(t, func(req *ocsp.Request) []byte {
			if gone.Load() {
				return revoked(req)
			}
			return answer(t, ca, ca, req, ocsp.Good, now.Add(-time.Minute), now.Add(time.Minute))
		})
		p := ocspPolicy(t, ca, "soft")
		cert := ocspClient(t, ca, r.srv.URL)
		if _, err := p.verify(stateOf(cert), now); err != nil {
			t.Fatal(err)
		}
		gone.Store(true)
		_, err := p.verify(stateOf(cert), now.Add(2*time.Minute))
		wantReason(t, "after nextUpdate", err, "revoked")
	})

	t.Run("a redirect is not followed", func(t *testing.T) {
		target := newResponder(t, good)
		red := httptest.NewServer(http.RedirectHandler(target.srv.URL, http.StatusFound))
		t.Cleanup(red.Close)
		_, err := ocspPolicy(t, ca, "hard").verify(stateOf(ocspClient(t, ca, red.URL)), now)
		wantReason(t, "redirect", err, "ocsp_unavailable")
		if target.hits.Load() != 0 {
			t.Errorf("the redirect target was asked")
		}
	})
}

// The whole path: a real TLS handshake against a server whose site asks the responder.
func TestSecurityMTLSOCSPThroughTheServer(t *testing.T) {
	var revoked atomic.Bool
	var ca *testCA
	r := newResponder(t, func(req *ocsp.Request) []byte {
		st := ocsp.Good
		if revoked.Load() {
			st = ocsp.Revoked
		}
		now := time.Now()
		return answer(t, ca, ca, req, st, now.Add(-time.Minute), now.Add(time.Second)) // valid for a second only
	})
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		ca = f.root
		a := auth(model.ClientAuthRequired, -1, f.root)
		a.OCSP = "hard"
		return []model.Site{f.mkSite(t, "pub.test", nil), f.mkSite(t, "req.test", a)}
	})
	cert := ocspClient(t, f.root, r.srv.URL)
	if st, err := f.try(t, "req.test", "req.test", false, cert); err != nil || st != 200 {
		t.Fatalf("good answer: status=%d err=%v", st, err)
	}
	revoked.Store(true)
	time.Sleep(1500 * time.Millisecond) // the first answer has run out
	if st, err := f.try(t, "req.test", "req.test", false, cert); err == nil {
		t.Errorf("a revoked certificate was served (status %d)", st)
	}
	r.srv.Close() // an unreachable responder under hard
	revoked.Store(false)
	if st, err := f.try(t, "req.test", "req.test", false, f.root.client(t, "other")); err == nil {
		t.Errorf("a certificate with no responder was served under hard (status %d)", st)
	}
}
