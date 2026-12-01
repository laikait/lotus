package config

import (
	"strings"
	"testing"
)

func TestDefaultSiteDirective(t *testing.T) {
	sites := `site "a.test" { root "/x" }
site "b.test" { root "/x" }
`
	for name, tc := range map[string]struct {
		body string
		want string // default_site in the model
		bad  string // a message the check must give
	}{
		"absent: the first site (as before)": {body: sites},
		"none":                               {body: sites + "default_site none", want: "none"},
		"a quoted none is the same":          {body: sites + `default_site "none"`, want: "none"},
		"a site":                             {body: sites + `default_site "b.test"`, want: "b.test"},
		"the case does not matter":           {body: sites + `default_site "B.test"`, want: "b.test"},
		"a site that does not exist":         {body: sites + `default_site "c.test"`, bad: "not defined"},
		"twice": {body: sites + `default_site none
default_site "a.test"`, bad: "more than once"},
	} {
		res, diags := Check("main.conf", optsFor(map[string]string{"main.conf": cfg(tc.body)}))
		if tc.bad != "" {
			if res != nil || !strings.Contains(format(diags), tc.bad) {
				t.Errorf("%s: expected %q, got res=%v\n%s", name, tc.bad, res != nil, format(diags))
			}
			continue
		}
		if res == nil {
			t.Errorf("%s: refused:\n%s", name, format(diags))
			continue
		}
		if res.Config.DefaultSite != tc.want {
			t.Errorf("%s: DefaultSite = %q, want %q", name, res.Config.DefaultSite, tc.want)
		}
	}
}
