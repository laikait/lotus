package admin

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/sitefile"
)

// The SSL panel of a site on the Sites page: what certificate the site has, a way to renew an automatic one (the
// button calls POST /v1/certs/renew), and a way to install a certificate of your own (a pasted chain and key). The
// pair is written under certs/<site>/ beside the main configuration, the key readable by the service only, and the site
// is switched to "tls manual" through the same validated, undoable path as every other site change.

const maxPEM = 64 << 10

type siteSSLView struct {
	Mode      string     `json:"mode"` // off, automatic, manual
	Names     []string   `json:"names"`
	Found     bool       `json:"found"`               // LOTUS holds a certificate for the site
	Issuer    string     `json:"issuer,omitempty"`    // who signed it
	NotAfter  *time.Time `json:"not_after,omitempty"` // when it ends
	Status    string     `json:"status,omitempty"`    // pending, ok, expiring, expired
	RenewName string     `json:"renew_name,omitempty"`
	Editable  bool       `json:"editable"`
}

func (s *Server) siteSSLGet(w http.ResponseWriter, r *http.Request, _ *session) {
	name := strings.ToLower(r.PathValue("name"))
	spec, ok := s.siteSpec(name)
	if !ok {
		writeJSON(w, http.StatusOK, siteSSLView{Mode: "off", Names: []string{name}})
		return
	}
	out := siteSSLView{Mode: spec.TLS, Names: append([]string{spec.Name}, spec.Aliases...), Editable: true}
	for _, c := range s.opts.Backend.Certificates() {
		match := false
		switch {
		case spec.TLS == "manual" && c.Source == "file":
			match = c.Site == spec.Name
		case spec.TLS == "automatic" && c.Source == "acme":
			for _, n := range out.Names {
				match = match || hasName(c.Domains, n)
			}
		}
		if !match {
			continue
		}
		out.Found, out.Issuer, out.NotAfter, out.Status = true, c.Issuer, c.NotAfter, c.Status
		if c.Managed {
			out.RenewName = c.Name
		}
		break
	}
	writeJSON(w, http.StatusOK, out)
}

// siteSpec reads the spec of a site made here (not one written by hand).
func (s *Server) siteSpec(name string) (sitefile.Spec, bool) {
	text := s.opts.Sites.Read(name)
	if text == nil {
		return sitefile.Spec{}, false
	}
	sp, ok := sitefile.Parse(string(text))
	return sp, ok
}

type siteCertBody struct {
	Certificate string `json:"certificate"` // PEM: the certificate, then the chain
	Key         string `json:"key"`         // PEM: the private key (never kept in the answer or the log)
}

func (s *Server) siteCertInstall(w http.ResponseWriter, r *http.Request, sess *session) {
	name := strings.ToLower(r.PathValue("name"))
	var body siteCertBody
	if !decodeBody(w, r, &body) {
		return
	}
	spec, ok := s.siteSpec(name)
	if !ok {
		writeError(w, http.StatusNotFound, "there is no such site made here (a site written by hand is changed in its file)")
		return
	}
	certPEM, keyPEM := []byte(strings.TrimSpace(body.Certificate)+"\n"), []byte(strings.TrimSpace(body.Key)+"\n")
	if msg := checkPair(spec.Name, certPEM, keyPEM); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return
	}
	dir := s.opts.Sites.CertDir(spec.Name)
	certFile, keyFile := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	oldCert, _ := os.ReadFile(certFile)
	oldKey, _ := os.ReadFile(keyFile)
	undoFiles := func() {
		restoreFile(certFile, oldCert, 0o644)
		restoreFile(keyFile, oldKey, 0o600)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		writeError(w, http.StatusInternalServerError, "the certificate folder could not be made: "+err.Error())
		return
	}
	if err := writeFileAtomic(keyFile, keyPEM, 0o600); err != nil {
		undoFiles()
		writeError(w, http.StatusInternalServerError, "the key could not be written: "+err.Error())
		return
	}
	if err := writeFileAtomic(certFile, certPEM, 0o644); err != nil {
		undoFiles()
		writeError(w, http.StatusInternalServerError, "the certificate could not be written: "+err.Error())
		return
	}
	_ = ProtectFile(keyFile)

	old := s.opts.Sites.Read(spec.Name)
	spec.TLS, spec.Certificate, spec.CertificateKey = "manual", filepath.ToSlash(certFile), filepath.ToSlash(keyFile)
	if _, err := s.opts.Sites.Update(spec.Name, spec); err != nil {
		undoFiles()
		s.siteFailure(w, r, sess, "certificate", spec.Name, err)
		return
	}
	// A refused reload puts the site file back (finishSiteChange); the files are put back here as well.
	res, rerr := s.opts.Backend.Reload("")
	if rerr != nil {
		s.opts.Sites.Restore(spec.Name, old)
		undoFiles()
		s.log.Warn("site certificate undone: the reload was refused", "site", spec.Name, "user", sess.user, "ip", remote(r), "reason", rerr.Message)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "message": "The server did not accept the change, so it was undone: " + rerr.Message, "diagnostics": rerr.Data,
		})
		return
	}
	s.keepVersion(sitefile.SiteFileName(spec.Name), old, sess.user)
	s.log.Info("site certificate installed", "site", spec.Name, "user", sess.user, "ip", remote(r), "generation", res.Generation)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "generation": res.Generation})
}

// restoreFile puts a file back as it was; nil data means it did not exist.
func restoreFile(path string, data []byte, mode os.FileMode) {
	if data == nil {
		_ = os.Remove(path)
		return
	}
	_ = writeFileAtomic(path, data, mode)
}

// checkPair says what is wrong with a pasted certificate and key, or "" when they can be used for the site.
func checkPair(site string, certPEM, keyPEM []byte) string {
	if len(certPEM) > maxPEM || len(keyPEM) > maxPEM {
		return "the certificate or the key is far too big for a PEM file"
	}
	if bytes.Contains(keyPEM, []byte("ENCRYPTED")) {
		return "the private key is protected by a password: LOTUS can't ask for it at start. Remove the password first (openssl rsa -in key.pem -out key-open.pem)"
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return "the certificate and the key do not fit together, or are not PEM text (-----BEGIN CERTIFICATE----- and -----BEGIN PRIVATE KEY-----): " + err.Error()
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return "the certificate can't be read: " + err.Error()
	}
	now := time.Now()
	if now.After(leaf.NotAfter) {
		return "the certificate ended on " + leaf.NotAfter.Format("2006-01-02")
	}
	if now.Before(leaf.NotBefore.Add(-time.Hour)) {
		return "the certificate is not valid before " + leaf.NotBefore.Format("2006-01-02")
	}
	if err := leaf.VerifyHostname(site); err != nil {
		names := append([]string(nil), leaf.DNSNames...)
		for _, ip := range leaf.IPAddresses {
			names = append(names, ip.String())
		}
		return "the certificate is not for " + site + " (it covers: " + strings.Join(names, ", ") + ")"
	}
	return ""
}
