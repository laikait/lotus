package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// client_auth must not compile into a policy that silently does not protect the site.
func TestClientAuthIsChecked(t *testing.T) {
	const fp = "aa:bb:cc:dd:ee:ff:00:11:22:33:44:55:66:77:88:99:aa:bb:cc:dd:ee:ff:00:11:22:33:44:55:66:77:88:99"
	listeners := func(extra string) string {
		return "listen \"https\" {\n  address \"127.0.0.1:8443\"\n  protocol https\n" + extra + "}\n" +
			"listen \"plain\" {\n  address \"127.0.0.1:8080\"\n}\n"
	}
	site := func(body string) string {
		return "site \"a.test\" {\n  root \"/x\"\n  tls manual\n  certificate \"/c.pem\"\n  certificate_key \"/k.pem\"\n" + body + "}\n"
	}
	for name, tc := range map[string]struct {
		listen, body, wantErr string
	}{
		"required with an authority": {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n", ""},
		"depth and fingerprint":      {listeners(""), `listeners [ "https" ]` + "\n  client_auth optional\n  client_ca [ \"/ca.pem\" ]\n  client_verify_depth 1\n  client_allow_fingerprints [ \"" + fp + "\" ]\n", ""},
		"no authority":               {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n", "no client_ca"},
		"authority without the mode": {listeners(""), `listeners [ "https" ]` + "\n  client_ca [ \"/ca.pem\" ]\n", "client_auth is off"},
		"plain HTTP listener":        {listeners(""), "client_auth required\n  client_ca [ \"/ca.pem\" ]\n", "plain-HTTP listener"},
		"HTTP/3 listener":            {listeners("  http3 true\n"), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n", ""},
		"with revocation lists":      {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_crl [ \"/ca.crl\" ]\n", ""},
		"ocsp soft":                  {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_ocsp soft\n", ""},
		"ocsp without the mode":      {listeners(""), `listeners [ "https" ]` + "\n  client_ocsp hard\n", "client_auth is off"},
		"lists without the mode":     {listeners(""), `listeners [ "https" ]` + "\n  client_crl [ \"/ca.crl\" ]\n", "client_auth is off"},
		"names":                      {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_allow_subjects [ \"CN=a,O=b\" ]\n  client_allow_sans [ \"dns:*.x.example\", \"ip:192.0.2.1\" ]\n", ""},
		"bad subject":                {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_allow_subjects [ \"alice\" ]\n", "not a distinguished name"},
		"bad san":                    {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_allow_sans [ \"dns:*\" ]\n", "wildcard"},
		"names without the mode":     {listeners(""), `listeners [ "https" ]` + "\n  client_allow_sans [ \"dns:a.example\" ]\n", "client_auth is off"},
		"bad fingerprint":            {listeners(""), `listeners [ "https" ]` + "\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n  client_allow_fingerprints [ \"abc\" ]\n", "not a SHA-256 fingerprint"},
	} {
		res, diags := Check("main.conf", optsFor(map[string]string{"main.conf": cfg(tc.listen + site(tc.body))}))
		switch {
		case tc.wantErr == "" && res == nil:
			t.Errorf("%s: refused:\n%s", name, format(diags))
		case tc.wantErr == "" && name == "with revocation lists":
			if ca := res.Config.Sites[0].ClientAuth; ca == nil || len(ca.CRLFiles) != 1 || !strings.HasSuffix(ca.CRLFiles[0], "ca.crl") {
				t.Errorf("compiled policy: %+v", ca)
			}
		case tc.wantErr == "" && name == "depth and fingerprint":
			ca := res.Config.Sites[0].ClientAuth
			if ca == nil || ca.Mode != "optional" || ca.VerifyDepth != 1 || len(ca.CAFiles) != 1 ||
				len(ca.Fingerprints) != 1 || ca.Fingerprints[0] != strings.ReplaceAll(fp, ":", "") {
				t.Errorf("compiled policy: %+v", ca)
			}
		case tc.wantErr != "" && (res != nil || !strings.Contains(format(diags), tc.wantErr)):
			t.Errorf("%s: want an error containing %q (res=%v):\n%s", name, tc.wantErr, res != nil, format(diags))
		}
	}
}

func TestBasicAuthIsChecked(t *testing.T) {
	site := func(body string) string {
		return "listen \"plain\" {\n  address \"127.0.0.1:8080\"\n}\n" +
			"site \"a.test\" {\n  root \"/x\"\n  tls off\n" + body + "}\n"
	}
	for name, tc := range map[string]struct{ body, wantErr string }{
		"users only":         {"  auth_basic_users \"/etc/lotus/htpasswd\"\n", ""},
		"all three":          {"  auth_basic_users \"/etc/lotus/htpasswd\"\n  auth_basic_realm \"Staff\"\n  auth_basic_paths [ \"/admin/\" ]\n", ""},
		"realm without file": {"  auth_basic_realm \"Staff\"\n", "not auth_basic_users"},
		"paths without file": {"  auth_basic_paths [ \"/admin/\" ]\n", "not auth_basic_users"},
		"path without slash": {"  auth_basic_users \"/etc/lotus/htpasswd\"\n  auth_basic_paths [ \"admin\" ]\n", "does not start with /"},
	} {
		res, diags := Check("main.conf", optsFor(map[string]string{"main.conf": cfg(site(tc.body))}))
		switch {
		case tc.wantErr == "" && res == nil:
			t.Errorf("%s: refused:\n%s", name, format(diags))
		case tc.wantErr == "" && name == "all three":
			ba := res.Config.Sites[0].BasicAuth
			if ba == nil || ba.Realm != "Staff" || len(ba.Paths) != 1 || !strings.HasSuffix(filepath.ToSlash(ba.UsersFile), "/etc/lotus/htpasswd") {
				t.Errorf("compiled: %+v", ba)
			}
		case tc.wantErr != "" && (res != nil || !strings.Contains(format(diags), tc.wantErr)):
			t.Errorf("%s: want an error containing %q:\n%s", name, tc.wantErr, format(diags))
		}
	}
}

func TestAdminClientAuthIsChecked(t *testing.T) {
	admin := func(body string) string {
		return "admin {\n  address \"127.0.0.1:7080\"\n" + body + "}\n" +
			"listen \"plain\" {\n  address \"127.0.0.1:8080\"\n}\nsite \"a.test\" {\n  root \"/x\"\n  tls off\n}\n"
	}
	for name, tc := range map[string]struct{ body, wantErr string }{
		"required":            {"  certificate \"/c.pem\"\n  certificate_key \"/k.pem\"\n  client_auth required\n  client_ca [ \"/ca.pem\" ]\n", ""},
		"off":                 {"  client_auth off\n", ""},
		"no authority":        {"  certificate \"/c.pem\"\n  certificate_key \"/k.pem\"\n  client_auth required\n", "no client_ca"},
		"no tls":              {"  client_auth required\n  client_ca [ \"/ca.pem\" ]\n", "no certificate"},
		"authority, mode off": {"  certificate \"/c.pem\"\n  certificate_key \"/k.pem\"\n  client_ca [ \"/ca.pem\" ]\n", "client_auth is off"},
	} {
		res, diags := Check("main.conf", optsFor(map[string]string{"main.conf": cfg(admin(tc.body))}))
		switch {
		case tc.wantErr == "" && res == nil:
			t.Errorf("%s: refused:\n%s", name, format(diags))
		case tc.wantErr != "" && (res != nil || !strings.Contains(format(diags), tc.wantErr)):
			t.Errorf("%s: want %q:\n%s", name, tc.wantErr, format(diags))
		}
	}
}
