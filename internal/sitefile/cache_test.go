package sitefile

import (
	"strings"
	"testing"
)

func TestCacheZonesRenderAndParseBack(t *testing.T) {
	sp := NormalizeServer(ServerSpec{Caches: []CacheSpec{
		{Name: "pages", MaxSize: "256MiB", MaxEntrySize: "2mib"},
		{Name: "plain"},
	}})
	if err := ValidateServer(sp); err != nil {
		t.Fatal(err)
	}
	text := RenderServer(sp)
	for _, want := range []string{"cache \"pages\" {\n    max_size 256mib\n    max_entry_size 2mib\n}\n", "\ncache \"plain\"\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	back, ok := parseServer(text)
	if !ok || RenderServer(back) != text {
		t.Fatalf("the rendered file is not read back as its own (ok=%v)", ok)
	}
	if _, ok := parseServer(strings.Replace(text, "256mib", "512mib", 1)); ok {
		t.Error("a hand-edited file was accepted")
	}
}

func TestCacheZoneChecks(t *testing.T) {
	for name, c := range map[string]CacheSpec{
		"no name":             {},
		"a space in a name":   {Name: "a b"},
		"a quote in a name":   {Name: `a"b`},
		"a bad size":          {Name: "a", MaxSize: "lots"},
		"under 1 MiB":         {Name: "a", MaxSize: "512kib"},
		"entry over the zone": {Name: "a", MaxSize: "4mib", MaxEntrySize: "8mib"},
		"entry over default":  {Name: "a", MaxSize: "1mib", MaxEntrySize: "2mib"},
	} {
		if err := ValidateServer(NormalizeServer(ServerSpec{Caches: []CacheSpec{c}})); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	twice := ServerSpec{Caches: []CacheSpec{{Name: "a"}, {Name: "a"}}}
	if err := ValidateServer(NormalizeServer(twice)); err == nil {
		t.Error("a zone listed twice was accepted")
	}
}

func TestASiteKeepsItsAnswersInAZone(t *testing.T) {
	proxy := Normalize(Spec{Name: "app.example.com", Template: "proxy", ProxyURL: "http://127.0.0.1:3000", TLS: "off", CacheZone: "pages", CacheTTL: "5m", CacheStale: "1h"})
	if err := Validate(proxy); err != nil {
		t.Fatal(err)
	}
	text := render(proxy)
	if !strings.Contains(text, "proxy \"site-app.example.com\"\n        cache \"pages\" {\n            ttl 5m\n            stale_if_error 1h\n        }\n") {
		t.Errorf("proxy site:\n%s", text)
	}
	if back, ok := parseV2(text); !ok || back.CacheZone != "pages" {
		t.Errorf("the file is not read back (ok=%v)", ok)
	}

	php := Normalize(Spec{Name: "blog.example.com", Root: "/var/www/blog", Template: "wordpress", PHPBackend: "php83", TLS: "off", CacheZone: "pages"})
	if err := Validate(php); err != nil {
		t.Fatal(err)
	}
	if text := render(php); !strings.Contains(text, "php \"php83\"\n        cache \"pages\"\n    }\n") {
		t.Errorf("php site:\n%s", text)
	}

	// A static site has nothing to cache: the setting is dropped, not written.
	static := Normalize(Spec{Name: "s.example.com", Root: "/var/www/s", TLS: "off", CacheZone: "pages", CacheTTL: "5m"})
	if static.CacheZone != "" || static.CacheTTL != "" || strings.Contains(render(static), "cache") {
		t.Errorf("a static site kept the cache setting: %+v", static)
	}
	// Without a zone, a time is dropped too.
	if s := Normalize(Spec{Name: "a.example.com", Template: "proxy", ProxyURL: "http://127.0.0.1:1", TLS: "off", CacheTTL: "5m"}); s.CacheTTL != "" {
		t.Error("a time without a zone was kept")
	}
	for name, sp := range map[string]Spec{
		"a bad zone name": {CacheZone: `a"b`},
		"a bad time":      {CacheZone: "pages", CacheTTL: "soon"},
		"a bad stale":     {CacheZone: "pages", CacheStale: "9999d"},
	} {
		sp.Name, sp.Template, sp.ProxyURL, sp.TLS = "a.example.com", "proxy", "http://127.0.0.1:1", "off"
		if err := Validate(Normalize(sp)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
