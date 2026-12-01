package admin

import (
	"net/http"

	"github.com/laikait/lotus/internal/sitefile"
)

// The Settings page: what used to be written by hand in main.conf. Each group is written to the managed server file
// (sites.d/00-lotus-server.conf) through sitefile, so every value is checked, the whole configuration is validated, and
// a change the server refuses is undone. A group that a configuration file already writes is shown with its values in
// effect but not changed here. Settings that only a restart applies (see sitefile.RestartGroups) are saved and loaded as
// far as a running server can; the answer lists what waits for the restart.

// settingsGroups are the groups of the API.
var settingsGroups = map[string]bool{}

func init() {
	for _, g := range sitefile.SettingGroups {
		settingsGroups[g] = true
	}
}

// restartGroupList is the groups whose change needs a restart, for the page.
func restartGroupList() []string {
	var out []string
	for _, g := range sitefile.SettingGroups {
		if sitefile.RestartGroups[g] {
			out = append(out, g)
		}
	}
	return out
}

// withoutToken is a copy of the spec that carries no bearer token: a secret is written, never read back.
func withoutToken(sp sitefile.SettingsSpec) (out sitefile.SettingsSpec, tokenSet bool) {
	out = sp
	if m := sp.Metrics; m != nil {
		c := *m
		tokenSet = c.BearerToken != ""
		c.BearerToken = ""
		out.Metrics = &c
	}
	return out, tokenSet
}

func (s *Server) settingsGet(w http.ResponseWriter, r *http.Request, _ *session) {
	sp, editable, err := s.opts.Sites.Server()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the server settings file")
		return
	}
	view := s.opts.Sites.SettingsView()
	managed, tokenSet := withoutToken(sp.SettingsSpec)
	defaults, _ := withoutToken(sitefile.DefaultSettings())
	effective, _ := withoutToken(view.Effective)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid": view.Valid, "editable": editable, "groups": sitefile.SettingGroups, "restart_groups": restartGroupList(),
		"sources": view.Source, "sites": view.Sites, "managed": managed, "effective": effective, "defaults": defaults, "token_set": tokenSet,
	})
}

// proxiesBody and tlsBody are the bodies of the two groups that are a single value.
type proxiesBody struct {
	Networks []string `json:"networks"`
}

type tlsBody struct {
	MinVersion string `json:"min_version"`
}

// defaultSiteBody: "none", the name of a site, or empty for "the first site".
type defaultSiteBody struct {
	DefaultSite string `json:"default_site"`
}

// metricsBody is the metrics group with the way to remove its token: a body that sends no token keeps the one that is
// written (the page never has it), and clear_token removes it.
type metricsBody struct {
	sitefile.MetricsSpec
	ClearToken bool `json:"clear_token"`
}

func (s *Server) settingSave(w http.ResponseWriter, r *http.Request, sess *session) {
	group := r.PathValue("group")
	if !settingsGroups[group] {
		writeError(w, http.StatusNotFound, "there is no such group of settings")
		return
	}
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if s.opts.Sites.SettingsView().Source[group] == "config" {
		writeError(w, http.StatusConflict, "these settings are written in a configuration file on the server: change them in that file")
		return
	}
	switch group {
	case sitefile.GroupDefaultSite:
		var b defaultSiteBody
		if !decodeBody(w, r, &b) {
			return
		}
		sp.DefaultSite = b.DefaultSite
	case sitefile.GroupLimits:
		var b sitefile.LimitsSpec
		if !decodeBody(w, r, &b) {
			return
		}
		sp.Limits = &b
	case sitefile.GroupRuntime:
		var b sitefile.RuntimeSpec
		if !decodeBody(w, r, &b) {
			return
		}
		sp.Runtime = &b
	case sitefile.GroupProxies:
		var b proxiesBody
		if !decodeBody(w, r, &b) {
			return
		}
		sp.TrustedProxies = b.Networks
	case sitefile.GroupTLS:
		var b tlsBody
		if !decodeBody(w, r, &b) {
			return
		}
		sp.TLSMinVersion = b.MinVersion
	case sitefile.GroupCompression:
		var b sitefile.CompressionSpec
		if !decodeBody(w, r, &b) {
			return
		}
		sp.Compression = &b
	case sitefile.GroupAdmin:
		var b sitefile.AdminSpec
		if !decodeBody(w, r, &b) {
			return
		}
		sp.Admin = &b
	case sitefile.GroupMetrics:
		var b metricsBody
		if !decodeBody(w, r, &b) {
			return
		}
		m := b.MetricsSpec
		switch {
		case b.ClearToken:
			m.BearerToken = ""
		case m.BearerToken == "" && sp.Metrics != nil:
			m.BearerToken = sp.Metrics.BearerToken
		}
		sp.Metrics = &m
	}
	s.saveServer(w, r, sess, "setting saved", group, sp)
}

func (s *Server) settingDelete(w http.ResponseWriter, r *http.Request, sess *session) {
	group := r.PathValue("group")
	if !settingsGroups[group] {
		writeError(w, http.StatusNotFound, "there is no such group of settings")
		return
	}
	sp, ok := s.serverSpec(w)
	if !ok {
		return
	}
	if !sp.Has(group) {
		writeError(w, http.StatusNotFound, "these settings are not written here: they are at their defaults, or in a configuration file")
		return
	}
	if group == sitefile.GroupAdmin {
		// Without an admin block the web admin does not start again: the page would be gone with no way back from here.
		writeError(w, http.StatusConflict, "the admin settings can't be removed here: that would switch the web admin off. Change them instead")
		return
	}
	s.saveServer(w, r, sess, "setting reset", group, sp.WithoutSetting(group))
}
