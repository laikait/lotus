package admin

import (
	"os"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/sitefile"
)

func TestCacheZonesAddUseAndDelete(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	rec := e.do("GET", "/v1/cache-zones", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"zones":[]`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	for name, body := range map[string]string{
		"a bad size":    `{"max_size":"lots"}`,
		"too small":     `{"max_size":"100kib"}`,
		"entry too big": `{"max_size":"4mib","max_entry_size":"8mib"}`,
	} {
		if rec := e.do("PUT", "/v1/cache-zones/pages", body, csrf, cookie); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Error("the server file was written by refused requests")
	}

	before := e.backend.reloads
	if rec := e.do("PUT", "/v1/cache-zones/pages", `{"max_size":"128mib"}`, csrf, cookie); rec.Code != 200 || e.backend.reloads != before+1 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if !strings.Contains(string(text), "cache \"pages\" {\n    max_size 128mib\n}\n") {
		t.Errorf("file:\n%s", text)
	}
	rec = e.do("GET", "/v1/cache-zones", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"name":"pages","source":"managed"`) || !strings.Contains(rec.Body.String(), `"max_size":"128mib"`) {
		t.Errorf("list: %s", rec.Body)
	}
	if rec = e.do("GET", "/v1/site-files", "", "", cookie); !strings.Contains(rec.Body.String(), `"cache_zones":["pages"]`) {
		t.Errorf("the site form is not offered the zone: %s", rec.Body)
	}

	// A proxy site uses the zone; the zone is then in use and can't be deleted.
	site := `{"name":"app.example.com","template":"proxy","proxy_url":"http://127.0.0.1:3000","tls":"off","cache_zone":"pages","cache_ttl":"5m"}`
	if rec := e.do("POST", "/v1/site-files", site, csrf, cookie); rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	siteText, _ := os.ReadFile(e.srv.opts.Sites.File("app.example.com"))
	if !strings.Contains(string(siteText), "cache \"pages\" {\n            ttl 5m\n") {
		t.Errorf("site file:\n%s", siteText)
	}
	if rec := e.do("GET", "/v1/cache-zones", "", "", cookie); !strings.Contains(rec.Body.String(), `"used_by":["app.example.com"]`) {
		t.Errorf("used_by: %s", rec.Body)
	}
	if rec := e.do("DELETE", "/v1/cache-zones/pages", "", csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "app.example.com") {
		t.Errorf("a zone in use was deleted: %d %s", rec.Code, rec.Body)
	}
	// A site that names a zone that does not exist is refused by the whole-config check.
	bad := `{"name":"b.example.com","template":"proxy","proxy_url":"http://127.0.0.1:3001","tls":"off","cache_zone":"nope"}`
	if rec := e.do("POST", "/v1/site-files", bad, csrf, cookie); rec.Code < 400 {
		t.Errorf("an unknown zone was accepted: %d %s", rec.Code, rec.Body)
	}

	if rec := e.do("DELETE", "/v1/site-files/app.example.com", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete site: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/v1/cache-zones/pages", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Error("the server file should be gone when it says nothing")
	}
}
