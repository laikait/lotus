package admin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/sitefile"
)

func TestPanelCertificateButton(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	// Without an admin block written by `lotus setup` the card can't change anything.
	rec := e.do("GET", "/v1/panel-cert", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"editable":false`) {
		t.Fatalf("before setup: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"panel.example.com","email":"ops@example.com"}`, csrf, cookie); rec.Code != 409 {
		t.Errorf("save without an admin block: %d %s", rec.Code, rec.Body)
	}
	// `lotus setup` writes the admin block with a self-signed pair: make one the same way.
	cf, err := GenerateCert(t.TempDir(), false, CertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	adminBody := `{"address":"127.0.0.1:7080","session_ttl":"8h","certificate":"` + filepath.ToSlash(cf.Cert) + `","certificate_key":"` + filepath.ToSlash(cf.Key) + `"}`
	if rec = e.do("PUT", "/v1/settings/admin", adminBody, csrf, cookie); rec.Code != 200 {
		t.Fatalf("admin block: %d %s", rec.Code, rec.Body)
	}

	// No domain, no e-mail: refused, nothing written.
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":" ","email":"ops@example.com"}`, csrf, cookie); rec.Code != 400 {
		t.Errorf("empty domain: %d", rec.Code)
	}
	// No acme block yet, so an e-mail is needed.
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"panel.example.com"}`, csrf, cookie); rec.Code != 400 {
		t.Errorf("no e-mail: %d %s", rec.Code, rec.Body)
	}
	// Not a name a public certificate can be made for: the server's check says so and nothing is kept.
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"10.0.0.5","email":"ops@example.com"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("an IP address: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if strings.Contains(string(text), "10.0.0.5") || strings.Contains(string(text), "acme") {
		t.Errorf("a refused save left something behind:\n%s", text)
	}

	// The real save: the domain, and the HTTPS setup it needs, in one step; a restart is needed.
	e.backend.pending = []string{"admin settings changed"}
	rec = e.do("PUT", "/v1/panel-cert", `{"domain":"Panel.Example.com.","email":"ops@example.com"}`, csrf, cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"restart_required":true`) {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	e.backend.pending = nil
	text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	for _, want := range []string{`domain "panel.example.com"`, `email "ops@example.com"`, "0.0.0.0:443", "0.0.0.0:80"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("file lacks %s:\n%s", want, text)
		}
	}
	if !strings.Contains(string(text), `"staging":false`) || strings.Contains(string(text), "ca ") {
		t.Errorf("the panel's certificate must come from the real authority:\n%s", text)
	}

	// The card shows the domain, and the certificate once LOTUS holds it.
	rec = e.do("GET", "/v1/panel-cert", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"domain":"panel.example.com"`) || !strings.Contains(rec.Body.String(), `"certificate":null`) {
		t.Errorf("before the certificate: %s", rec.Body)
	}
	na := time.Now().Add(60 * 24 * time.Hour)
	e.backend.certs = []control.Certificate{
		{Name: "other.example.com", Domains: []string{"other.example.com"}, Source: "acme", Status: "ok"},
		{Name: "panel.example.com", Domains: []string{"panel.example.com"}, Issuer: "R11", NotAfter: &na, Source: "acme", Status: "ok"},
	}
	rec = e.do("GET", "/v1/panel-cert", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"issuer":"R11"`) || strings.Contains(rec.Body.String(), "other.example.com") {
		t.Errorf("with the certificate: %s", rec.Body)
	}

	// A second save keeps the setup and changes only the name (no e-mail asked: acme exists now).
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"admin.example.org"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("change the name: %d %s", rec.Code, rec.Body)
	}
	text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if !strings.Contains(string(text), `domain "admin.example.org"`) || !strings.Contains(string(text), "ops@example.com") || strings.Contains(string(text), "panel.example.com") {
		t.Errorf("after the change:\n%s", text)
	}

	// A refused reload undoes it.
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "address already in use", nil)
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"third.example.org"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("refused reload: %d", rec.Code)
	}
	e.backend.reloadErr = nil
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); strings.Contains(string(text), "third.example.org") {
		t.Errorf("the refused change stayed:\n%s", text)
	}

	// Going back removes only the domain.
	if rec = e.do("DELETE", "/v1/panel-cert", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if strings.Contains(string(text), "domain ") || !strings.Contains(string(text), "127.0.0.1:7080") {
		t.Errorf("after removing:\n%s", text)
	}
	if rec = e.do("DELETE", "/v1/panel-cert", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("remove twice: %d", rec.Code)
	}

	// Admin only.
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec = e.do("GET", "/v1/panel-cert", "", "", vcookie); rec.Code != 403 {
		t.Errorf("viewer get: %d", rec.Code)
	}
	if rec = e.do("PUT", "/v1/panel-cert", `{"domain":"x.example.com","email":"a@example.com"}`, vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer save: %d", rec.Code)
	}
}
