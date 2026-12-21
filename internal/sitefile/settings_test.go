package sitefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func allSettings() SettingsSpec {
	return SettingsSpec{
		DefaultSite: "none",
		Limits: &LimitsSpec{
			MaxConnections: 5000, MaxConnectionsPerIP: 50, MaxRequestBody: "20mib", MaxHeaderBytes: "32kib",
			HeaderTimeout: "10s", ReadTimeout: "2m", WriteTimeout: "90s", IdleTimeout: "5m",
		},
		Runtime:        &RuntimeSpec{MaxProcs: 4, MemoryLimit: "512mib"},
		TrustedProxies: []string{"10.0.0.0/8", "192.168.1.5"},
		TLSMinVersion:  "1.3",
		Compression:    &CompressionSpec{Algorithms: []string{"br", "gzip"}, Types: []string{"text/*", "application/json"}, MinSize: "2kib", Level: "fast", Precompressed: true},
		Admin:          &AdminSpec{Address: "127.0.0.1:7080", SessionTTL: "4h", Allow: []string{"127.0.0.1/32"}},
		Metrics:        &MetricsSpec{Address: "127.0.0.1:9100", Path: "/metrics", BearerToken: "s3cret-token-1", Allow: []string{"10.0.0.0/8"}},
	}
}

func saveOK(t *testing.T, st *Store, sp ServerSpec) {
	t.Helper()
	if _, err := st.SaveServer(sp); err != nil {
		var inv *InvalidError
		if errors.As(err, &inv) {
			t.Fatalf("%v %+v\n%s", err, inv.Diagnostics, st.Read(ServerFile))
		}
		t.Fatal(err)
	}
}

// Every group is written, read back as the same spec, and the whole configuration loads with the values in effect.
func TestSettingsRoundTripAndAreInEffect(t *testing.T) {
	st, _ := newStore(t)
	saveOK(t, st, ServerSpec{SettingsSpec: allSettings()})

	text := string(st.Read(ServerFile))
	for _, want := range []string{
		"limits {\n    max_connections 5000\n    max_connections_per_ip 50\n    max_request_body 20mib\n    max_header_bytes 32kib\n    header_timeout 10s\n    read_timeout 2m\n    write_timeout 90s\n    idle_timeout 5m\n}",
		"runtime {\n    max_procs 4\n    memory_limit 512mib\n}",
		`trusted_proxies [ "10.0.0.0/8", "192.168.1.5/32" ]`,
		"tls {\n    min_version \"1.3\"\n}",
		"compression {\n    algorithms [ \"br\", \"gzip\" ]\n    types [ \"text/*\", \"application/json\" ]\n    min_size 2kib\n    level \"fast\"\n    precompressed true\n}",
		"admin {\n    address \"127.0.0.1:7080\"\n    session_ttl 4h\n    allow [ \"127.0.0.1/32\" ]\n}",
		"metrics {\n    address \"127.0.0.1:9100\"\n    path \"/metrics\"\n    bearer_token \"s3cret-token-1\"\n    allow [ \"10.0.0.0/8\" ]\n}",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}

	got, editable, err := st.Server()
	if err != nil || !editable {
		t.Fatalf("read back: editable=%v %v", editable, err)
	}
	if got.Limits == nil || *got.Limits != *allSettings().Limits || got.TLSMinVersion != "1.3" || got.DefaultSite != "none" || got.Metrics == nil || got.Metrics.BearerToken != "s3cret-token-1" ||
		strings.Join(got.TrustedProxies, ",") != "10.0.0.0/8,192.168.1.5/32" || got.Admin == nil || got.Admin.SessionTTL != "4h" {
		t.Errorf("read back: %+v", got.SettingsSpec)
	}

	v := st.SettingsView()
	if !v.Valid {
		t.Fatal("the files do not load")
	}
	for _, g := range SettingGroups {
		if v.Source[g] != "managed" {
			t.Errorf("source of %s = %q", g, v.Source[g])
		}
	}
	e := v.Effective
	if e.Limits.MaxConnections != 5000 || e.Limits.ReadTimeout != "2m" || e.Limits.MaxHeaderBytes != "32kib" || e.Runtime.MemoryLimit != "512mib" ||
		e.TLSMinVersion != "1.3" || e.DefaultSite != "none" || e.Compression == nil || e.Compression.Level != "fast" || e.Admin.SessionTTL != "4h" || e.Metrics.Path != "/metrics" {
		t.Errorf("effective: %+v %+v %+v", e.Limits, e.Runtime, e.Compression)
	}
	if e.Metrics.BearerToken != "" {
		t.Error("the effective view carries the bearer token")
	}

	// Resetting a group removes it; the last one removes the file.
	for _, g := range SettingGroups {
		got = got.WithoutSetting(g)
	}
	saveOK(t, st, got)
	if _, err := os.Stat(st.File(ServerFile)); !os.IsNotExist(err) {
		t.Errorf("the file stayed with no settings: %v", err)
	}
}

// The lowest TLS version and the HTTPS wizard's acme block share one tls block (a directive can be written once).
func TestMinVersionAndTheHTTPSSetupShareOneTLSBlock(t *testing.T) {
	st, dir := newStore(t)
	web := strings.ReplaceAll(dir, `\`, "/") + "/web"
	if _, err := st.Add(Spec{Name: "plain.test", Root: web, Listeners: []string{"http"}}, true); err != nil {
		t.Fatal(err)
	}
	saveOK(t, st, ServerSpec{HTTPS: &HTTPSSpec{Email: "ops@example.com"}, SettingsSpec: SettingsSpec{TLSMinVersion: "1.3"}})
	text := string(st.Read(ServerFile))
	if strings.Count(text, "\ntls {") != 1 || !strings.Contains(text, "tls {\n    min_version \"1.3\"\n    acme {\n        email \"ops@example.com\"\n    }\n}") {
		t.Errorf("tls:\n%s", text)
	}
	if got, ok := parseServer(text); !ok || got.TLSMinVersion != "1.3" || got.HTTPS == nil {
		t.Errorf("read back: %+v %v", got, ok)
	}
	// Without the version, the block is what the wizard alone wrote before (the exact text of files made earlier).
	saveOK(t, st, ServerSpec{HTTPS: &HTTPSSpec{Email: "ops@example.com"}})
	if text = string(st.Read(ServerFile)); !strings.Contains(text, "\ntls {\n    acme {\n        email \"ops@example.com\"\n    }\n}\n") {
		t.Errorf("the wizard's own text changed:\n%s", text)
	}
}

func TestSettingValuesAreChecked(t *testing.T) {
	st, _ := newStore(t)
	bad := map[string]SettingsSpec{
		"a timeout that is not a time":    {Limits: &LimitsSpec{ReadTimeout: "soon"}},
		"a timeout under a second":        {Limits: &LimitsSpec{IdleTimeout: "10ms"}},
		"a timeout over a day":            {Limits: &LimitsSpec{IdleTimeout: "9d"}},
		"a size that is not a size":       {Limits: &LimitsSpec{MaxHeaderBytes: "big"}},
		"a header limit under 1 kib":      {Limits: &LimitsSpec{MaxHeaderBytes: "100b"}},
		"too many connections":            {Limits: &LimitsSpec{MaxConnections: 5_000_000}},
		"a negative count":                {Limits: &LimitsSpec{MaxConnectionsPerIP: -1}},
		"a memory limit under 16 mib":     {Runtime: &RuntimeSpec{MemoryLimit: "1mib"}},
		"a bad network":                   {TrustedProxies: []string{"not-a-network"}},
		"the same network twice":          {TrustedProxies: []string{"10.0.0.0/8", "10.0.0.0/8"}},
		"TLS 1.0":                         {TLSMinVersion: "1.0"},
		"an unknown coding":               {Compression: &CompressionSpec{Algorithms: []string{"deflate"}}},
		"a coding twice":                  {Compression: &CompressionSpec{Algorithms: []string{"br", "br"}}},
		"a bad media type":                {Compression: &CompressionSpec{Types: []string{"text"}}},
		"a bad level":                     {Compression: &CompressionSpec{Level: "extreme"}},
		"an admin with no port":           {Admin: &AdminSpec{Address: "127.0.0.1"}},
		"an admin session of one second":  {Admin: &AdminSpec{Address: "127.0.0.1:7080", SessionTTL: "1s"}},
		"a certificate without its key":   {Admin: &AdminSpec{Address: "127.0.0.1:7080", Certificate: "/etc/a.pem"}},
		"a certificate path with a quote": {Admin: &AdminSpec{Address: "127.0.0.1:7080", Certificate: `/etc/"a.pem`, CertificateKey: "/etc/a.key"}},
		"a relative certificate path":     {Admin: &AdminSpec{Address: "127.0.0.1:7080", Certificate: "a.pem", CertificateKey: "a.key"}},
		"metrics with a bad path":         {Metrics: &MetricsSpec{Address: "127.0.0.1:9100", Path: "metrics"}},
		"a token with a quote":            {Metrics: &MetricsSpec{Address: "127.0.0.1:9100", BearerToken: `abc"defghij`}},
		"a token that is too short":       {Metrics: &MetricsSpec{Address: "127.0.0.1:9100", BearerToken: "abc"}},
	}
	for name, sp := range bad {
		if _, err := st.SaveServer(ServerSpec{SettingsSpec: sp}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := os.Stat(st.File(ServerFile)); !os.IsNotExist(err) {
		t.Errorf("a refused change left a file: %v", err)
	}
	// Units are accepted in any case, and the text kept is the lower-case one.
	n := NormalizeServer(ServerSpec{SettingsSpec: SettingsSpec{Limits: &LimitsSpec{ReadTimeout: " 2M ", MaxHeaderBytes: "64KiB"}, TLSMinVersion: " 1.2 "}})
	if n.Limits.ReadTimeout != "2m" || n.Limits.MaxHeaderBytes != "64kib" || n.TLSMinVersion != "1.2" {
		t.Errorf("normalize: %+v", n.SettingsSpec)
	}
	// A group that says nothing is not written (no empty block).
	if n := NormalizeServer(ServerSpec{SettingsSpec: SettingsSpec{Limits: &LimitsSpec{}, Runtime: &RuntimeSpec{}}}); n.Limits != nil || n.Runtime != nil || !n.SettingsSpec.IsEmpty() {
		t.Errorf("empty groups stayed: %+v", n.SettingsSpec)
	}
}

// The whole-configuration check still judges what the field checks cannot: an admin on the network needs HTTPS.
func TestTheWholeCheckJudgesTheAdminAddress(t *testing.T) {
	st, _ := newStore(t)
	_, err := st.SaveServer(ServerSpec{SettingsSpec: SettingsSpec{Admin: &AdminSpec{Address: "0.0.0.0:7080"}}})
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("an admin on every address without a certificate was accepted: %v", err)
	}
	if _, statErr := os.Stat(st.File(ServerFile)); !os.IsNotExist(statErr) {
		t.Error("the refused change stayed")
	}
}

// A group that a configuration file already writes is reported as such, and the managed file can't write it too.
func TestSettingsWrittenInAConfigurationFile(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	text := "lotus_config_version 1\n\nserver {\n    listen \"http\" {\n        address \"127.0.0.1:8080\"\n    }\n\n    limits {\n        max_connections 123\n        read_timeout 30s\n    }\n\n    trusted_proxies [ \"10.1.0.0/16\" ]\n\n    include \"sites.d/*.conf\"\n}\n"
	if err := os.WriteFile(cfg, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &Store{Config: cfg}
	saveOK(t, st, ServerSpec{SettingsSpec: SettingsSpec{Compression: &CompressionSpec{Level: "best"}}})

	v := st.SettingsView()
	if v.Source[GroupLimits] != "config" || v.Source[GroupProxies] != "config" || v.Source[GroupCompression] != "managed" || v.Source[GroupAdmin] != "default" || v.Source[GroupTLS] != "default" {
		t.Errorf("sources: %v", v.Source)
	}
	if v.Effective.Limits.MaxConnections != 123 || v.Effective.Limits.ReadTimeout != "30s" || strings.Join(v.Effective.TrustedProxies, ",") != "10.1.0.0/16" {
		t.Errorf("effective: %+v %v", v.Effective.Limits, v.Effective.TrustedProxies)
	}
	// Writing it a second time is refused by the whole check (a directive can be written once).
	_, err := st.SaveServer(ServerSpec{SettingsSpec: SettingsSpec{Compression: &CompressionSpec{Level: "best"}, Limits: &LimitsSpec{MaxConnections: 5}}})
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Errorf("limits written twice was accepted: %v", err)
	}
	if got, _, _ := st.Server(); got.Limits != nil {
		t.Error("the refused change stayed")
	}
}

func TestDefaultSettingsAreWhatTheServerDoes(t *testing.T) {
	d := DefaultSettings()
	if d.Limits.MaxConnections != 10000 || d.Limits.HeaderTimeout != "15s" || d.Limits.IdleTimeout != "2m" || d.Limits.MaxHeaderBytes != "64kib" || d.Limits.MaxRequestBody != "10mib" {
		t.Errorf("limits: %+v", d.Limits)
	}
	if d.TLSMinVersion != "1.2" || d.Admin.SessionTTL != "8h" || d.Compression.Level != "default" || len(d.Compression.Algorithms) != 3 {
		t.Errorf("defaults: %+v", d)
	}
	for in, want := range map[time.Duration]string{15 * time.Second: "15s", 2 * time.Minute: "2m", 8 * time.Hour: "8h", 48 * time.Hour: "2d", 1500 * time.Millisecond: "1500ms"} {
		if got := FormatDuration(in); got != want {
			t.Errorf("FormatDuration(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{64 << 10: "64kib", 10 << 20: "10mib", 2 << 30: "2gib", 1500: "1500b"} {
		if got := FormatSize(in); got != want {
			t.Errorf("FormatSize(%d) = %q, want %q", in, got, want)
		}
	}
}

// The admin's domain is written, read back, and refused when it cannot get a public certificate or has no fallback files.
func TestAdminDomainSetting(t *testing.T) {
	st, _ := newStore(t)
	if _, err := st.SaveServer(ServerSpec{SettingsSpec: SettingsSpec{Admin: &AdminSpec{Address: "0.0.0.0:7080", Domain: "panel.example.com"}}}); err == nil {
		t.Error("a domain without the certificate files was accepted")
	}
	bad := AdminSpec{Address: "127.0.0.1:7080", Certificate: "/etc/lotus/admin.crt", CertificateKey: "/etc/lotus/admin.key", Domain: "203.0.113.5"}
	if _, err := st.SaveServer(ServerSpec{SettingsSpec: SettingsSpec{Admin: &bad}}); err == nil {
		t.Error("an IP address as the domain was accepted")
	}
	// Without the acme block (the HTTPS card) the whole check refuses it.
	good := AdminSpec{Address: "0.0.0.0:7080", Certificate: "/etc/lotus/admin.crt", CertificateKey: "/etc/lotus/admin.key", Domain: " Panel.Example.com. "}
	if _, err := st.SaveServer(ServerSpec{SettingsSpec: SettingsSpec{Admin: &good}}); err == nil {
		t.Error("a domain without an acme block was accepted")
	}
	saveOK(t, st, ServerSpec{HTTPS: &HTTPSSpec{Email: "a@example.com", HTTP: "0.0.0.0:80", HTTPS: "0.0.0.0:443"}, SettingsSpec: SettingsSpec{Admin: &good}})
	got, _, _ := st.Server()
	if got.Admin == nil || got.Admin.Domain != "panel.example.com" {
		t.Fatalf("read back: %+v", got.Admin)
	}
	if !strings.Contains(string(st.Read(ServerFile)), `domain "panel.example.com"`) {
		t.Errorf("not written:\n%s", st.Read(ServerFile))
	}
}
