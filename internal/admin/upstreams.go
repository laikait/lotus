package admin

import (
	"net/http"
	"sort"
	"strings"

	"github.com/laikait/lotus/internal/sitefile"
)

// The Upstreams page: groups of backend servers that proxy sites send requests to, with a balance method and health
// checks. Groups made here live in the managed server file and are applied by a reload, without a restart. A group a
// proxy site made for itself (one URL) or one written by hand is shown, not changed here.

// BackendLive is the running state of one backend.
type BackendLive struct {
	Address  string `json:"address"`
	Healthy  bool   `json:"healthy"`
	Checked  bool   `json:"checked"` // false: nothing known yet (no probe finished, no request sent)
	Probing  bool   `json:"probing"` // the group has a health check
	Active   int64  `json:"active"`
	Requests uint64 `json:"requests"`
	Failures uint64 `json:"failures"`
}

type upstreamView struct {
	Name   string `json:"name"`
	Source string `json:"source"` // managed, site or config
	// Spec is what the page edits; only for a managed group.
	Spec     *sitefile.UpstreamSpec `json:"spec,omitempty"`
	Balance  string                 `json:"balance"`
	Backends []upstreamBackendView  `json:"backends"`
	UsedBy   []string               `json:"used_by"`
}

type upstreamBackendView struct {
	Address string `json:"address"`
	// Live is the state in the running server; nil if the running configuration has no such group (not applied yet).
	Live *BackendLive `json:"live,omitempty"`
}

func (s *Server) upstreamList(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	infos, valid := s.opts.Sites.Upstreams(sp)
	users := s.opts.Sites.UpstreamUsers()
	var live map[string][]BackendLive
	if s.opts.Upstreams != nil {
		live = s.opts.Upstreams()
	}
	out := []upstreamView{}
	for _, in := range infos {
		v := upstreamView{Name: in.Name, Source: in.Source, Balance: in.Balance, UsedBy: users[in.Name]}
		if v.UsedBy == nil {
			v.UsedBy = []string{}
		}
		if v.Balance == "" {
			v.Balance = "round_robin"
		}
		if in.Source == "managed" {
			u, _ := sp.Upstream(in.Name)
			v.Spec = &u
		}
		for i, addr := range in.Backends {
			bv := upstreamBackendView{Address: addr}
			if l, ok := liveFor(live[in.Name], i, addr); ok {
				bv.Live = &l
			}
			v.Backends = append(v.Backends, bv)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Source == "site") != (out[j].Source == "site") {
			return out[j].Source == "site" // groups first, a proxy site's own groups last
		}
		return out[i].Name < out[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"upstreams": out, "editable": editable, "files_valid": valid,
		"balances": sitefile.Balances, "max_backends": sitefile.MaxBackends,
	})
}

func (s *Server) upstreamSave(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	var body sitefile.UpstreamSpec
	if !decodeBody(w, r, &body) {
		return
	}
	body.Name = name
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	_, managed := sp.Upstream(name)
	if !managed {
		infos, _ := s.opts.Sites.Upstreams(sp)
		for _, in := range infos {
			if in.Name == name {
				writeError(w, http.StatusConflict, "a group called "+name+" is written in a configuration file or made by a proxy site: pick another name")
				return
			}
		}
	}
	action := "upstream added"
	if managed {
		action = "upstream changed"
	}
	s.saveServer(w, r, sess, action, name, sp.WithUpstream(body))
}

func (s *Server) upstreamDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	name := r.PathValue("name")
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if _, managed := sp.Upstream(name); !managed {
		writeError(w, http.StatusConflict, "this group was not made on this page: it is written in a configuration file or made by a proxy site")
		return
	}
	if used := s.opts.Sites.UpstreamUsers()[name]; len(used) > 0 {
		writeError(w, http.StatusConflict, "the group is used by "+strings.Join(used, ", ")+": change those sites first")
		return
	}
	s.saveServer(w, r, sess, "upstream deleted", name, sp.WithoutUpstream(name))
}

// liveFor finds the running state of the backend written as addr (http://host:port, unix:/path), which the server
// reports without the scheme. The same place in the list is tried first; a configuration that changed since is
// matched by address.
func liveFor(list []BackendLive, i int, addr string) (BackendLive, bool) {
	if i < len(list) && strings.HasSuffix(addr, list[i].Address) {
		return list[i], true
	}
	for _, l := range list {
		if strings.HasSuffix(addr, "//"+l.Address) || addr == "unix:"+l.Address {
			return l, true
		}
	}
	return BackendLive{}, false
}
