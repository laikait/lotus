package server

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/config/model"
)

func TestEveryErrorStatusHasAPageThatShowsOnlyFixedText(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 405, 408, 413, 414, 421, 429, 431, 500, 501, 502, 503, 504, 418, 599} {
		page := string(errorPage(code))
		for _, want := range []string{">" + strconv.Itoa(code) + "</h1>", "Proudly powered by", "<!DOCTYPE html>", `name="viewport"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%d: the page lacks %q", code, want)
			}
		}
		// Nothing active, nothing fetched from elsewhere, nothing of the server's own.
		for _, bad := range []string{"<script", `href="http`, "src=", "@import", "url(", ".conf", `C:\`, "/etc/", "Go-http", "lotus_config"} {
			if strings.Contains(page, bad) {
				t.Errorf("%d: the page contains %q", code, bad)
			}
		}
		if len(page) > 3000 {
			t.Errorf("%d: the page is %d bytes", code, len(page))
		}
	}
	if !strings.Contains(string(errorPage(404)), "The resource requested could not be found on this server!") {
		t.Error("the 404 sentence")
	}
	if !strings.Contains(string(errorPage(599)), errorDefaultText) {
		t.Error("an unknown status gets the default sentence")
	}
}

func TestWhoIsGivenAPage(t *testing.T) {
	for accept, want := range map[string]bool{
		"": true, "*/*": true, "text/html,application/xhtml+xml,*/*;q=0.8": true, "text/HTML": true,
		"application/json": false, "text/plain": false, "application/json, text/plain": false,
	} {
		r, _ := http.NewRequest("GET", "http://a.test/", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		if got := wantsHTML(r); got != want {
			t.Errorf("Accept %q: %v, want %v", accept, got, want)
		}
	}
}

func TestMissingFilesAreAnsweredWithThePageForBrowsersAndPlainTextForAPIs(t *testing.T) {
	_, base := routedSite(t, nil)

	// A browser (and curl, which sends */*) gets the page.
	for _, accept := range []string{"text/html,application/xhtml+xml", "*/*"} {
		resp, body := do(t, "GET", base+"/api/nothing-here", map[string]string{"Accept": accept}, "")
		if resp.StatusCode != 404 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") ||
			!strings.Contains(body, ">404</h1>") || !strings.Contains(body, "Proudly powered by") {
			t.Errorf("Accept %q: %d %q %.80q", accept, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		if strings.Contains(body, "nothing-here") {
			t.Error("the page echoes the request")
		}
		if resp.Header.Get("Content-Length") != strconv.Itoa(len(body)) || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("headers: %v", resp.Header)
		}
	}
	// A client that wants JSON gets the short text.
	resp, body := do(t, "GET", base+"/api/nothing-here", map[string]string{"Accept": "application/json"}, "")
	if resp.StatusCode != 404 || strings.Contains(body, "<html") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("json client: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	// HEAD has the headers and no body.
	resp, body = do(t, "HEAD", base+"/api/nothing-here", map[string]string{"Accept": "text/html"}, "")
	if resp.StatusCode != 404 || body != "" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("HEAD: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
}

func TestPagesNamedInTheConfigurationStillWin(t *testing.T) {
	_, base := routedSiteWith(t, func(s *model.Site) { s.ErrorPages = map[int]string{404: "/404.html"} }, nil)
	resp, body := do(t, "GET", base+"/missing", map[string]string{"Accept": "text/html"}, "")
	if resp.StatusCode != 404 || strings.TrimSpace(body) != "custom-404" {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
}
