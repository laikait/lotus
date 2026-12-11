package admin

import (
	"net/http"

	"github.com/laikait/lotus/internal/sitefile"
)

// The Listeners page: where the server accepts connections. Listeners made here live in the managed server file
// (sites.d/00-lotus-server.conf) and are applied by a reload, without a restart. A listener written in main.conf or
// another file is shown but changed in that file on the server (the editor does not open main.conf), and the two the HTTPS wizard makes are changed on
// the Server page.

type listenerView struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	HTTPS   bool   `json:"https"`
	HTTP3   bool   `json:"http3"`
	// ProxyProtocol and ProxyFrom: the listener takes a PROXY protocol header from these load balancers.
	ProxyProtocol bool     `json:"proxy_protocol"`
	ProxyFrom     []string `json:"proxy_protocol_from,omitempty"`
	// Source is "managed" (made on this page), "https" (made by the HTTPS wizard) or "config" (written by hand).
	Source string `json:"source"`
}

func listenerSource(sp sitefile.ServerSpec, name string) string {
	for _, l := range sp.Listeners {
		if l.Name == name {
			return "managed"
		}
	}
	if sp.HTTPS != nil && (name == sitefile.HTTPSListener || name == sitefile.HTTPListener) {
		return "https"
	}
	return "config"
}

func (s *Server) listenerList(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	running, _, _, valid := s.opts.Sites.Running()
	out := []listenerView{}
	for _, l := range running {
		v := listenerView{Name: l.Name, Address: l.Address, HTTPS: l.HTTPS, HTTP3: l.HTTP3, ProxyProtocol: l.ProxyProtocol, Source: listenerSource(sp, l.Name)}
		for _, p := range l.ProxyFrom {
			if p.IsSingleIP() {
				v.ProxyFrom = append(v.ProxyFrom, p.Addr().String())
			} else {
				v.ProxyFrom = append(v.ProxyFrom, p.String())
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"listeners": out, "editable": editable, "files_valid": valid})
}

// listenerSave adds the listener called name, or changes it when it is one of the managed ones.
func (s *Server) listenerSave(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	var body sitefile.ListenerSpec
	if !decodeBody(w, r, &body) {
		return
	}
	body.Name = name
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	switch listenerSource(sp, name) {
	case "https":
		writeError(w, http.StatusConflict, "this listener belongs to the HTTPS setup: change it on the Server page")
		return
	case "managed":
		sp, _ = sp.ReplaceListener(name, body)
		s.saveServer(w, r, sess, "listener changed", name, sp)
		return
	}
	// Not one of the managed ones: a new name, unless a file written by hand already has it.
	running, _, _, _ := s.opts.Sites.Running()
	for _, l := range running {
		if l.Name == name {
			writeError(w, http.StatusConflict, "a listener called "+name+" is written in a configuration file on the server: change it in that file")
			return
		}
	}
	s.saveServer(w, r, sess, "listener added", name, sp.AddListener(body))
}

func (s *Server) listenerDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	switch listenerSource(sp, name) {
	case "https":
		writeError(w, http.StatusConflict, "this listener belongs to the HTTPS setup: remove that on the Server page")
		return
	case "config":
		writeError(w, http.StatusConflict, "this listener is written in a configuration file on the server: remove it in that file")
		return
	}
	if running, _, _, _ := s.opts.Sites.Running(); len(running) <= 1 {
		writeError(w, http.StatusConflict, "the server needs at least one listener: add another one first")
		return
	}
	s.saveServer(w, r, sess, "listener deleted", name, sp.WithoutListener(name))
}
