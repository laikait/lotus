package server

import (
	"strings"
	"testing"
)

// default_site decides who answers a host name that no site has: nobody (the 404 page), a chosen site, or, when the
// setting is absent, the first site as before.
func TestSecurityDefaultSiteDecidesWhoAnswersAnUnknownHost(t *testing.T) {
	for name, tc := range map[string]struct {
		setting string
		status  int
		body    string // text the response must hold
	}{
		"absent: the first site": {"", 200, "first-site"},
		"none: the 404 page":     {"none", 404, ">404</h1>"},
		"a chosen site":          {"b.test", 200, "second-site"},
		"a site not on the list": {"zz.test", 404, ">404</h1>"},
	} {
		cfg := baseConfig(siteConf("a.test", docroot(t, "first-site"), "http"), siteConf("b.test", docroot(t, "second-site"), "http"))
		cfg.DefaultSite = tc.setting
		h := start(t, cfg)
		url := "http://" + h.addr("http") + "/"

		resp, body := getHost(t, url, "unknown.test")
		if resp.StatusCode != tc.status || !strings.Contains(body, tc.body) {
			t.Errorf("%s: unknown host: %d %.120q", name, resp.StatusCode, body)
		}
		// A site's own names always work, whatever the default is.
		if resp, body := getHost(t, url, "b.test"); resp.StatusCode != 200 || !strings.Contains(body, "second-site") {
			t.Errorf("%s: b.test: %d %.80q", name, resp.StatusCode, body)
		}
		if resp, body := getHost(t, url, "a.test"); resp.StatusCode != 200 || !strings.Contains(body, "first-site") {
			t.Errorf("%s: a.test: %d %.80q", name, resp.StatusCode, body)
		}
	}
}
