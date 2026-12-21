package admin

import (
	"strings"
	"testing"
)

func TestTheDefaultSiteIsChosenOnTheSettingsPage(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	for _, name := range []string{"a.example.com", "b.example.com"} {
		body := `{"name":"` + name + `","template":"proxy","proxy_url":"http://127.0.0.1:3000","tls":"off"}`
		if rec := e.do("POST", "/v1/site-files", body, csrf, cookie); rec.Code != 200 && rec.Code != 201 {
			t.Fatalf("site %s: %d %s", name, rec.Code, rec.Body)
		}
	}

	// The page is told the sites, and the group starts at the default (none: the 404 page).
	a, raw := getSettings(t, e, cookie)
	if a.Sources["default_site"] != "default" || !strings.Contains(raw, `"sites":["a.example.com","b.example.com"]`) {
		t.Fatalf("settings: %s", raw)
	}

	// None: unknown host names get the 404 page.
	if rec := e.do("PUT", "/v1/settings/default_site", `{"default_site":"none"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("none: %d %s", rec.Code, rec.Body)
	}
	if text := serverFileText(e); !strings.Contains(text, "\ndefault_site none\n") {
		t.Errorf("file:\n%s", text)
	}
	if rec := e.do("GET", "/v1/settings", "", "", cookie); !strings.Contains(rec.Body.String(), `"default_site":"none"`) || !strings.Contains(rec.Body.String(), `"default_site":"managed"`) {
		t.Errorf("settings: %s", rec.Body)
	}

	// A site by name (the case does not matter).
	if rec := e.do("PUT", "/v1/settings/default_site", `{"default_site":"first"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	if text := serverFileText(e); !strings.Contains(text, "\ndefault_site first\n") {
		t.Errorf("file:\n%s", text)
	}
	if rec := e.do("PUT", "/v1/settings/default_site", `{"default_site":"B.example.com"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("a site: %d %s", rec.Code, rec.Body)
	}
	if text := serverFileText(e); !strings.Contains(text, "\ndefault_site \"b.example.com\"\n") {
		t.Errorf("file:\n%s", text)
	}

	// A site that does not exist is refused, and nothing changes.
	for name, body := range map[string]string{
		"an unknown site": `{"default_site":"c.example.com"}`,
		"not a name":      `{"default_site":"a b"}`,
	} {
		if rec := e.do("PUT", "/v1/settings/default_site", body, csrf, cookie); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if text := serverFileText(e); !strings.Contains(text, `default_site "b.example.com"`) {
		t.Errorf("a refused change altered the file:\n%s", text)
	}

	// Deleting the site that is the default is refused, with the reason.
	rec := e.do("DELETE", "/v1/site-files/b.example.com", "", csrf, cookie)
	if rec.Code < 400 || !strings.Contains(rec.Body.String(), "default_site") {
		t.Errorf("deleting the default site: %d %s", rec.Code, rec.Body)
	}

	// Reset: the 404 page is the default again, and the line is gone.
	if rec := e.do("DELETE", "/v1/settings/default_site", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	if text := serverFileText(e); strings.Contains(text, "default_site") {
		t.Errorf("file still has the setting:\n%s", text)
	}
}
