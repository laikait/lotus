package sitefile

import (
	"strings"
	"testing"
)

func intp(n int) *int { return &n }

func TestUpstreamsRenderAndParseBack(t *testing.T) {
	no := false
	sp := NormalizeServer(ServerSpec{Upstreams: []UpstreamSpec{
		{Name: "api", Balance: "round_robin", Backends: []BackendSpec{{Address: "http://127.0.0.1:9001/", Weight: 1}, {Address: "https://b.internal:8443", Weight: 4, MaxConns: 10}},
			Retries: intp(0), MaxFails: intp(5), FailTimeout: "30s", MaxConns: 200, TLSVerify: &no, TLSCA: `C:\certs\ca.pem`,
			Health: &HealthSpec{Path: "/healthz", Interval: "5s", Timeout: "2s", Healthy: 2, Unhealthy: 3}},
		{Name: "files", Backends: []BackendSpec{{Address: "unix:/run/files.sock"}}, Health: &HealthSpec{}},
	}})
	if err := ValidateServer(sp); err != nil {
		t.Fatal(err)
	}
	text := RenderServer(sp)
	for _, want := range []string{
		"backend \"http://127.0.0.1:9001\"\n", "weight 4", "max_conns 10", "retries 0\n", "max_fails 5\n", "tls_verify false\n",
		"tls_ca \"C:/certs/ca.pem\"\n", "health_check {\n        path \"/healthz\"", "    health_check {\n    }\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "balance") {
		t.Errorf("round_robin is the default and is not written:\n%s", text)
	}
	back, ok := parseServer(text)
	if !ok || RenderServer(back) != text {
		t.Fatalf("the rendered file is not read back as its own (ok=%v)", ok)
	}
	// Changing the text by hand makes the file read-only for the admin.
	if _, ok := parseServer(strings.Replace(text, "retries 0", "retries 3", 1)); ok {
		t.Error("a hand-edited file was accepted")
	}
}

func TestUpstreamChecks(t *testing.T) {
	ok := BackendSpec{Address: "http://127.0.0.1:9001"}
	for name, u := range map[string]UpstreamSpec{
		"no name":             {Backends: []BackendSpec{ok}},
		"a space in a name":   {Name: "a b", Backends: []BackendSpec{ok}},
		"a site's name":       {Name: "site-x", Backends: []BackendSpec{ok}},
		"no backends":         {Name: "a"},
		"user in the url":     {Name: "a", Backends: []BackendSpec{{Address: "http://u:p@h:1"}}},
		"a quote in the url":  {Name: "a", Backends: []BackendSpec{{Address: `http://h:1"x`}}},
		"ftp":                 {Name: "a", Backends: []BackendSpec{{Address: "ftp://h:1"}}},
		"unix with braces":    {Name: "a", Backends: []BackendSpec{{Address: "unix:/run/${x}.sock"}}},
		"retries 11":          {Name: "a", Backends: []BackendSpec{ok}, Retries: intp(11)},
		"timeout in years":    {Name: "a", Backends: []BackendSpec{ok}, IdleTimeout: "2y"},
		"probe path no slash": {Name: "a", Backends: []BackendSpec{ok}, Health: &HealthSpec{Path: "x"}},
		"ca with a quote":     {Name: "a", Backends: []BackendSpec{ok}, TLSCA: `/etc/a"b.pem`},
	} {
		if err := ValidateServer(NormalizeServer(ServerSpec{Upstreams: []UpstreamSpec{u}})); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := ValidateServer(NormalizeServer(ServerSpec{Upstreams: []UpstreamSpec{{Name: "a", Backends: []BackendSpec{ok}}, {Name: "a", Backends: []BackendSpec{ok}}}})); err == nil {
		t.Error("the same name twice was accepted")
	}
}

func TestAProxySiteCanUseAGroupInsteadOfOneURL(t *testing.T) {
	sp := Spec{Name: "app.example.com", Template: "proxy", ProxyGroup: "api", ProxyURL: "http://127.0.0.1:1"}
	sp = Normalize(sp)
	if err := Validate(sp); err != nil {
		t.Fatal(err)
	}
	if sp.ProxyURL != "" {
		t.Errorf("the URL was kept next to the group: %q", sp.ProxyURL)
	}
	text := render(sp)
	if strings.Contains(text, "upstream ") || !strings.Contains(text, "proxy \"api\"") {
		t.Errorf("site file:\n%s", text)
	}
	if err := Validate(Normalize(Spec{Name: "x.example.com", Template: "proxy", ProxyGroup: "a b"})); err == nil {
		t.Error("a bad group name was accepted")
	}
}
