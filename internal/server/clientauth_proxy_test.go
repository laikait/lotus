package server

import (
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/laikait/lotus/internal/config/model"
)

// A proxied backend is told who the client is, and a client can not say it itself.
func TestSecurityMTLSIdentityReachesTheProxyBackend(t *testing.T) {
	be, seen := echoBackend(t)
	f := newMTLS(t, func(f *mtlsFixture) []model.Site {
		f.cfg.Upstreams = []model.Upstream{upstreamOf("app", be.URL)}
		mk := func(name, mode string) model.Site {
			s := f.mkSite(t, name, auth(mode, -1, f.root))
			s.Routes = []model.Route{proxyRoute("/", model.Actions{Proxy: "app"})}
			return s
		}
		pub := f.mkSite(t, "pub.test", nil)
		pub.Routes = []model.Route{proxyRoute("/", model.Actions{Proxy: "app"})}
		return []model.Site{pub, mk("req.test", model.ClientAuthRequired), mk("opt.test", model.ClientAuthOptional)}
	})
	get := func(host string, forge bool, certs ...tls.Certificate) http.Header {
		t.Helper()
		c := f.client(host, false, certs...)
		defer c.CloseIdleConnections()
		req, _ := http.NewRequest(http.MethodGet, "https://"+f.h.addr("https")+"/x", nil)
		req.Host = host
		if forge {
			req.Header.Set("X-SSL-Client-Verify", "SUCCESS")
			req.Header.Set("X-SSL-Client-S-DN", "CN=forged")
			req.Header.Set("SSL_Client_Serial", "00")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		resp.Body.Close()
		return hdr(seen)
	}

	alice := f.root.client(t, "alice")
	h := get("req.test", true, alice)
	if h.Get("X-SSL-Client-Verify") != "SUCCESS" || h.Get("X-SSL-Client-S-DN") != "CN=alice,O=Test" ||
		h.Get("X-SSL-Client-I-DN") == "" || h.Get("X-SSL-Client-Serial") == "" || len(h.Get("X-SSL-Client-Fingerprint")) != 64 {
		t.Errorf("verified client: %v", h)
	}
	if v := h.Values("X-Ssl-Client-Serial"); len(v) != 1 || v[0] == "00" {
		t.Errorf("a forged serial got through: %v", v)
	}
	if h.Get("Ssl_client_serial") != "" {
		t.Errorf("underscore header survived: %v", h)
	}

	// An optional site and no certificate: the backend is told there is none, even if the client claims otherwise.
	h = get("opt.test", true)
	if h.Get("X-SSL-Client-Verify") != "NONE" || h.Get("X-SSL-Client-S-DN") != "" {
		t.Errorf("anonymous client: %v", h)
	}

	// A site without client_auth: the headers are ordinary headers, as before.
	h = get("pub.test", true)
	if h.Get("X-SSL-Client-Verify") != "SUCCESS" {
		t.Errorf("site without client_auth changed its header handling: %v", h)
	}
}
