package admin

import (
	"net"
	"net/http"

	"github.com/laikait/lotus/internal/sitefile"
)

// PHP pools and the HTTPS wizard. Both write the managed server file (sites.d/00-lotus-server.conf) through
// sitefile, so they get the same checks as the Sites page: the whole configuration is validated, the file is put back
// if it is not valid or the server refuses it.

func (s *Server) serverSpec(w http.ResponseWriter) (sitefile.ServerSpec, bool) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		s.log.Error("reading the server settings file failed", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return sp, false
	}
	if !editable {
		writeError(w, http.StatusConflict, sitefile.ErrServerFileByHand.Error())
		return sp, false
	}
	return sp, true
}

// ---- PHP pools ----

func (s *Server) phpPoolList(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	pools := sp.PHP
	if pools == nil {
		pools = []sitefile.PHPPoolSpec{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pools": pools, "default": sp.DefaultPool(), "editable": editable, "can_restart": s.opts.PHPRestart != nil})
}

func (s *Server) phpPoolSave(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	var body sitefile.PHPPoolSpec
	if !decodeBody(w, r, &body) {
		return
	}
	body.Name = name
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	replaced := false
	for i := range sp.PHP {
		if sp.PHP[i].Name == name {
			sp.PHP[i], replaced = body, true
		}
	}
	if !replaced {
		sp = sp.AddPool(body)
	}
	s.saveServer(w, r, sess, "php pool saved", name, sp)
}

func (s *Server) phpPoolDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	found := false
	for _, p := range sp.PHP {
		found = found || p.Name == name
	}
	if !found {
		writeError(w, http.StatusNotFound, "there is no such pool in the server settings file (a pool written in a configuration file is changed in that file on the server)")
		return
	}
	s.saveServer(w, r, sess, "php pool deleted", name, sp.WithoutPool(name))
}

// phpDefaultSet chooses the pool that new PHP sites start with.
func (s *Server) phpDefaultSet(w http.ResponseWriter, r *http.Request, sess *session) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	found := false
	for _, p := range sp.PHP {
		found = found || p.Name == body.Name
	}
	if !found {
		writeError(w, http.StatusNotFound, "there is no such pool in the server settings file")
		return
	}
	sp.DefaultPHP = body.Name
	s.saveServer(w, r, sess, "default php set", body.Name, sp)
}

func (s *Server) phpPoolRestart(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	if s.opts.PHPRestart == nil || !s.opts.PHPRestart(name) {
		writeError(w, http.StatusNotFound, "no php-cgi pool of this name is running")
		return
	}
	s.log.Info("php pool restarted", "pool", name, "user", sess.user, "ip", remote(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- HTTPS wizard ----

func (s *Server) httpsStatus(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	listeners, email, hasACME, valid := s.opts.Sites.Running()
	type listener struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		HTTPS   bool   `json:"https"`
	}
	ls := []listener{}
	for _, l := range listeners {
		ls = append(ls, listener{l.Name, l.Address, l.HTTPS})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"spec": sp.HTTPS, "editable": editable, "listeners": ls, "acme": hasACME, "acme_email": email, "files_valid": valid,
		"staging_ca": sitefile.StagingCA,
	})
}

func (s *Server) httpsSave(w http.ResponseWriter, r *http.Request, sess *session) {
	var body sitefile.HTTPSSpec
	if !decodeBody(w, r, &body) {
		return
	}
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	s.markExistingListeners(&body)
	if body.HTTP3 && body.KeepHTTPS {
		writeError(w, http.StatusBadRequest, "an HTTPS listener that was made elsewhere already uses that address: turn HTTP/3 on for it on the Listeners page")
		return
	}
	sp.HTTPS = &body
	s.saveServer(w, r, sess, "https saved", "https", sp)
}

// markExistingListeners tells the HTTPS setup which of its addresses a listener that is not its own already binds (the
// package makes one on port 80; the Listeners page makes others), so the setup does not write a second listener there.
func (s *Server) markExistingListeners(h *sitefile.HTTPSSpec) {
	listeners, _, _, _ := s.opts.Sites.Running()
	h.KeepHTTP, h.KeepHTTPS = false, false
	for _, l := range listeners {
		if l.Name == sitefile.HTTPListener || l.Name == sitefile.HTTPSListener {
			continue
		}
		if h.HTTP != "" && !l.HTTPS && sameBind(l.Address, h.HTTP) {
			h.KeepHTTP = true
		}
		if l.HTTPS && sameBind(l.Address, h.HTTPS) {
			h.KeepHTTPS = true
		}
	}
}

// sameBind: the two addresses take the same socket (the same text, or the same port on "every address").
func sameBind(a, b string) bool {
	if a == b {
		return true
	}
	ha, pa, e1 := net.SplitHostPort(a)
	hb, pb, e2 := net.SplitHostPort(b)
	if e1 != nil || e2 != nil || pa != pb {
		return false
	}
	any := func(h string) bool { return h == "" || h == "0.0.0.0" || h == "::" }
	return any(ha) && any(hb)
}

func (s *Server) httpsDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if sp.HTTPS == nil {
		writeError(w, http.StatusNotFound, "the wizard has not set up HTTPS")
		return
	}
	sp.HTTPS = nil
	s.saveServer(w, r, sess, "https removed", "https", sp)
}

// saveServer writes the server settings file, loads it, and answers. A reload the server refuses undoes the change.
// Settings that only a restart applies (limits, the lowest TLS version, the admin and metrics settings, how
// certificates are obtained) do not make the reload fail: the server applies the rest and says which ones wait, and the
// answer carries that list as restart_required.
func (s *Server) saveServer(w http.ResponseWriter, r *http.Request, sess *session, action, what string, sp sitefile.ServerSpec) {
	old, err := s.opts.Sites.SaveServer(sp)
	if err != nil {
		s.siteFailure(w, r, sess, action, what, err)
		return
	}
	res, rerr := s.opts.Backend.Reload("")
	if rerr != nil {
		s.opts.Sites.Restore(sitefile.ServerFile, old)
		s.log.Warn("server settings change undone: the reload was refused", "action", action, "user", sess.user, "ip", remote(r), "reason", rerr.Message)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "message": "The server did not accept the change, so it was undone: " + rerr.Message, "diagnostics": rerr.Data,
		})
		return
	}
	s.keepVersion(sitefile.SiteFileName(sitefile.ServerFile), old, sess.user)
	s.log.Info("server settings changed", "action", action, "what", what, "user", sess.user, "ip", remote(r), "generation", res.Generation, "restart_needed", res.RestartRequired)
	out := map[string]any{"ok": true, "generation": res.Generation}
	if len(res.RestartRequired) > 0 {
		out["restart_required"] = true
		out["restart_items"] = res.RestartRequired
	}
	writeJSON(w, http.StatusOK, out)
}
