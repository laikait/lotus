package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/laikait/lotus/internal/sitefile"
)

// The panel's own trusted certificate, as one card on the Server page. It is the same setting as the "Domain name" field
// of the Settings page (admin { domain ... }), plus the thing that setting needs: an acme block with a contact e-mail.
// When the server has none, the card makes the HTTPS setup (e-mail, HTTPS on 443, plain HTTP on 80, real authority)
// in the same step, because the authority checks the domain through those two ports. Nothing is obtained at once: the
// admin listener's certificate source is read at start, so the answer says that a restart is needed.

type panelCertView struct {
	Domain   string         `json:"domain"`          // the domain in the configuration ("" when there is none)
	Address  string         `json:"address"`         // where the panel listens
	Editable bool           `json:"editable"`        // false: the admin block or the server file is written by hand
	Why      string         `json:"why,omitempty"`   // the reason when it is not editable
	ACME     bool           `json:"acme"`            // an acme block exists (so no e-mail is needed)
	Email    string         `json:"email,omitempty"` // its contact e-mail
	Staging  bool           `json:"staging"`         // the HTTPS setup made here uses the test authority
	Cert     *panelCertInfo `json:"certificate"`     // the certificate LOTUS holds for the domain, if any
}

type panelCertInfo struct {
	Issuer   string     `json:"issuer,omitempty"`
	NotAfter *time.Time `json:"not_after,omitempty"`
	Status   string     `json:"status"`
}

func (s *Server) panelCertGet(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	view := s.opts.Sites.SettingsView()
	_, email, hasACME, _ := s.opts.Sites.Running()
	out := panelCertView{ACME: hasACME, Email: email, Editable: true}
	if a := view.Effective.Admin; a != nil {
		out.Domain, out.Address = a.Domain, a.Address
	}
	if sp.HTTPS != nil {
		out.Staging = sp.HTTPS.Staging
	}
	switch {
	case !editable:
		out.Editable, out.Why = false, sitefile.ErrServerFileByHand.Error()
	case view.Source[sitefile.GroupAdmin] == "config":
		out.Editable, out.Why = false, "the web admin is written in a configuration file on the server: set admin { domain ... } in that file"
	case sp.Admin == nil:
		out.Editable, out.Why = false, "the web admin was not set up with lotus setup, so its settings are not kept here"
	}
	if out.Domain != "" {
		for _, c := range s.opts.Backend.Certificates() {
			if c.Source != "acme" || !hasName(c.Domains, out.Domain) {
				continue
			}
			out.Cert = &panelCertInfo{Issuer: c.Issuer, NotAfter: c.NotAfter, Status: c.Status}
			break
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func hasName(list []string, name string) bool {
	for _, n := range list {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

type panelCertBody struct {
	Domain string `json:"domain"`
	Email  string `json:"email"` // only used when the server has no acme block yet
}

func (s *Server) panelCertSave(w http.ResponseWriter, r *http.Request, sess *session) {
	var body panelCertBody
	if !decodeBody(w, r, &body) {
		return
	}
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if sp.Admin == nil || s.opts.Sites.SettingsView().Source[sitefile.GroupAdmin] == "config" {
		writeError(w, http.StatusConflict, "the web admin settings are not kept in the server settings file (they are written in a configuration file by hand): set admin { domain ... } in that file")
		return
	}
	if strings.TrimSpace(body.Domain) == "" {
		writeError(w, http.StatusBadRequest, "enter the domain name of this server, such as panel.example.com")
		return
	}
	a := *sp.Admin
	a.Domain = body.Domain
	sp.Admin = &a
	// The acme block the domain needs: use the one that exists; else make the HTTPS setup (it asks for the e-mail).
	if _, _, hasACME, _ := s.opts.Sites.Running(); !hasACME && sp.HTTPS == nil {
		email := strings.TrimSpace(body.Email)
		if email == "" {
			writeError(w, http.StatusBadRequest, "enter a contact e-mail: the certificate authority sends expiry warnings there")
			return
		}
		h := &sitefile.HTTPSSpec{Email: email, HTTPS: "0.0.0.0:443", HTTP: "0.0.0.0:80"}
		s.markExistingListeners(h)
		sp.HTTPS = h
	}
	s.saveServer(w, r, sess, "panel certificate saved", a.Domain, sp)
}

func (s *Server) panelCertDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if sp.Admin == nil || sp.Admin.Domain == "" {
		writeError(w, http.StatusNotFound, "no domain is set for the panel here")
		return
	}
	a := *sp.Admin
	a.Domain = ""
	sp.Admin = &a
	s.saveServer(w, r, sess, "panel certificate removed", "admin domain", sp)
}
