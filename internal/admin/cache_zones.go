package admin

import (
	"net/http"
	"strings"

	"github.com/laikait/lotus/internal/sitefile"
)

// The Cache page's zones: memory budgets for stored responses. Zones made here live in the managed server file and
// are applied by a reload. A zone written by hand in a configuration file is shown, not changed here.

type cacheZoneView struct {
	sitefile.CacheInfo
	UsedBy []string `json:"used_by"`
	// Spec is what the page edits; only for a managed zone.
	Spec *sitefile.CacheSpec `json:"spec,omitempty"`
}

func (s *Server) cacheZoneList(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	infos, valid := s.opts.Sites.Caches(sp)
	users := s.opts.Sites.CacheUsers()
	out := []cacheZoneView{}
	for _, in := range infos {
		v := cacheZoneView{CacheInfo: in, UsedBy: users[in.Name]}
		if v.UsedBy == nil {
			v.UsedBy = []string{}
		}
		if in.Source == "managed" {
			c, _ := sp.Cache(in.Name)
			v.Spec = &c
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"zones": out, "editable": editable, "files_valid": valid, "max_zones": sitefile.MaxCaches})
}

func (s *Server) cacheZoneSave(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	var body sitefile.CacheSpec
	if !decodeBody(w, r, &body) {
		return
	}
	body.Name = name
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	_, managed := sp.Cache(name)
	if !managed {
		infos, _ := s.opts.Sites.Caches(sp)
		for _, in := range infos {
			if in.Name == name {
				writeError(w, http.StatusConflict, "a zone called "+name+" is written in a configuration file: pick another name")
				return
			}
		}
	}
	action := "cache zone added"
	if managed {
		action = "cache zone changed"
	}
	s.saveServer(w, r, sess, action, name, sp.WithCache(body))
}

func (s *Server) cacheZoneDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if _, managed := sp.Cache(name); !managed {
		writeError(w, http.StatusConflict, "this zone was not made on this page: it is written in a configuration file")
		return
	}
	if used := s.opts.Sites.CacheUsers()[name]; len(used) > 0 {
		writeError(w, http.StatusConflict, "the zone is used by "+strings.Join(used, ", ")+": change those sites first")
		return
	}
	s.saveServer(w, r, sess, "cache zone deleted", name, sp.WithoutCache(name))
}
