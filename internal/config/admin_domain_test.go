package config

import (
	"strings"
	"testing"
)

const adminDomainConf = `lotus_config_version 1
server {
    listen "http" { address "0.0.0.0:80" }
    %s
    admin {
        address "0.0.0.0:7080"
%s
    }
    site "example.com" { root "/srv/a" }
}`

func adminDomainSource(acme, admin string) string {
	return strings.Replace(strings.Replace(adminDomainConf, "%s", acme, 1), "%s", admin, 1)
}

const adminCertLines = `        certificate "/etc/lotus/admin.crt"
        certificate_key "/etc/lotus/admin.key"
`

func TestAdminDomainIsCompiled(t *testing.T) {
	src := adminDomainSource(`tls { acme { email "a@example.com" } }`, adminCertLines+`        domain "Panel.Example.com."`)
	c := compile(t, src)
	if c.Admin == nil || c.Admin.Domain != "panel.example.com" {
		t.Fatalf("admin: %+v", c.Admin)
	}
}

func TestAdminDomainIsRefusedWithoutItsParts(t *testing.T) {
	for name, src := range map[string]string{
		"no acme block":    adminDomainSource("", adminCertLines+`        domain "panel.example.com"`),
		"no certificate":   adminDomainSource(`tls { acme { email "a@example.com" } }`, `        domain "panel.example.com"`),
		"an IP address":    adminDomainSource(`tls { acme { email "a@example.com" } }`, adminCertLines+`        domain "203.0.113.5"`),
		"a name, no dot":   adminDomainSource(`tls { acme { email "a@example.com" } }`, adminCertLines+`        domain "panel"`),
		"a wildcard":       adminDomainSource(`tls { acme { email "a@example.com" } }`, adminCertLines+`        domain "*.example.com"`),
		"a name with port": adminDomainSource(`tls { acme { email "a@example.com" } }`, adminCertLines+`        domain "panel.example.com:7080"`),
	} {
		if res, _ := Check("main.conf", optsFor(map[string]string{"main.conf": portable(src)})); res != nil {
			t.Errorf("%s: the configuration was accepted", name)
		}
	}
}
