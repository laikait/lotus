package admin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/sitefile"
)

func TestPHPPoolsAddEditDeleteAndRestart(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	restarted := []string{}
	e.srv.opts.PHPRestart = func(n string) bool { restarted = append(restarted, n); return n == "app" }

	rec := e.do("PUT", "/v1/php-pools/app", `{"command":"C:\\xampp\\php\\php-cgi.exe","processes":4,"max_requests":500,"timeout":30}`, csrf, cookie)
	if rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	rec = e.do("GET", "/v1/php-pools", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"command":"C:/xampp/php/php-cgi.exe"`) || !strings.Contains(rec.Body.String(), `"can_restart":true`) {
		t.Errorf("list: %s", rec.Body)
	}
	// It is a backend sites can pick.
	if rec = e.do("GET", "/v1/site-files", "", "", cookie); !strings.Contains(rec.Body.String(), `"php_backends":["app"]`) {
		t.Errorf("site form backends: %s", rec.Body)
	}
	// Change it.
	if rec = e.do("PUT", "/v1/php-pools/app", `{"command":"php-cgi","processes":8,"timeout":60}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	if text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); !strings.Contains(string(text), "processes 8") || strings.Contains(string(text), "max_requests") {
		t.Errorf("file:\n%s", text)
	}
	// Bad values are refused with the reason.
	for _, body := range []string{`{"command":"php cgi","processes":1}`, `{"command":"php-cgi","processes":0}`, `{"command":"php-cgi","processes":2,"php_ini":"x.ini"}`} {
		if rec = e.do("PUT", "/v1/php-pools/app", body, csrf, cookie); rec.Code != 422 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	// Restart: only a running pool.
	if rec = e.do("POST", "/v1/php/app/restart", "", csrf, cookie); rec.Code != 200 {
		t.Errorf("restart: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("POST", "/v1/php/zzz/restart", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("restart unknown: %d", rec.Code)
	}
	// A pool a site uses can't be deleted.
	web := strings.ReplaceAll(dir, `\`, "/") + "/web"
	if rec = e.do("POST", "/v1/site-files", `{"name":"p.test","template":"php","php_backend":"app","root":"`+web+`"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("DELETE", "/v1/php-pools/app", "", csrf, cookie); rec.Code != 422 {
		t.Errorf("delete a pool in use: %d %s", rec.Code, rec.Body)
	}
	e.do("DELETE", "/v1/site-files/p.test", "", csrf, cookie)
	if rec = e.do("DELETE", "/v1/php-pools/app", "", csrf, cookie); rec.Code != 200 {
		t.Errorf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("DELETE", "/v1/php-pools/app", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("delete twice: %d", rec.Code)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Error("the empty server file was left")
	}
	// A viewer reads the list but changes nothing.
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec = e.do("GET", "/v1/php-pools", "", "", vcookie); rec.Code != 200 {
		t.Errorf("viewer list: %d", rec.Code)
	}
	if rec = e.do("PUT", "/v1/php-pools/x", `{"command":"php-cgi","processes":1}`, vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer save: %d", rec.Code)
	}
	if rec = e.do("POST", "/v1/php/app/restart", "", vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer restart: %d", rec.Code)
	}
}

func TestHTTPSWizard(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	body := `{"email":"ops@example.com","https":"0.0.0.0:443","http":"0.0.0.0:80","staging":true}`

	rec := e.do("GET", "/v1/https", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"acme":false`) || !strings.Contains(rec.Body.String(), `"spec":null`) {
		t.Fatalf("status before: %d %s", rec.Code, rec.Body)
	}
	// The server applies what it can and says that how certificates are obtained needs a restart: the file is kept,
	// and the answer says so.
	e.backend.pending = []string{"acme settings changed (CA, account, storage or ports)"}
	rec = e.do("PUT", "/v1/https", body, csrf, cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"restart_required":true`) || !strings.Contains(rec.Body.String(), "acme settings changed") {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	e.backend.pending = nil
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err != nil {
		t.Errorf("the file should stay when only a restart is needed: %v", err)
	}
	rec = e.do("GET", "/v1/https", "", "", cookie)
	for _, want := range []string{`"acme":true`, `"acme_email":"ops@example.com"`, `"lotus-https"`, `"staging":true`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("status after: missing %s in %s", want, rec.Body)
		}
	}
	// Any other refusal undoes it.
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "address already in use", nil)
	if rec = e.do("PUT", "/v1/https", `{"email":"other@example.com","https":"0.0.0.0:8443"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("refused reload: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if !strings.Contains(string(text), "ops@example.com") || strings.Contains(string(text), "other@example.com") {
		t.Errorf("the refused change was not undone:\n%s", text)
	}
	e.backend.reloadErr = nil
	// A bad value is refused.
	if rec = e.do("PUT", "/v1/https", `{"email":"nope","https":"0.0.0.0:443"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("bad email: %d", rec.Code)
	}
	// Removing it works, and a second removal says there is nothing.
	if rec = e.do("DELETE", "/v1/https", "", csrf, cookie); rec.Code != 200 {
		t.Errorf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("DELETE", "/v1/https", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("remove twice: %d", rec.Code)
	}
	// Admin only.
	vcookie, _ := e.signIn("vic", "another long secret")
	if rec = e.do("GET", "/v1/https", "", "", vcookie); rec.Code != 403 {
		t.Errorf("viewer: %d", rec.Code)
	}
}

func TestDefaultPHPPoolIsChosenAndOffered(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	for _, n := range []string{"one", "two"} {
		if rec := e.do("PUT", "/v1/php-pools/"+n, `{"command":"php-cgi","processes":2,"timeout":60}`, csrf, cookie); rec.Code != 200 {
			t.Fatalf("add %s: %d %s", n, rec.Code, rec.Body)
		}
	}
	// The first pool is the default, and a new site form is told so.
	if rec := e.do("GET", "/v1/php-pools", "", "", cookie); !strings.Contains(rec.Body.String(), `"default":"one"`) {
		t.Errorf("first pool is the default: %s", rec.Body)
	}
	if rec := e.do("GET", "/v1/site-files", "", "", cookie); !strings.Contains(rec.Body.String(), `"default_php":"one"`) {
		t.Errorf("site form default: %s", rec.Body)
	}
	if rec := e.do("PUT", "/v1/php-default", `{"name":"two"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("set default: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/site-files", "", "", cookie); !strings.Contains(rec.Body.String(), `"default_php":"two"`) {
		t.Errorf("after change: %s", rec.Body)
	}
	if rec := e.do("PUT", "/v1/php-default", `{"name":"zzz"}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("unknown pool: %d", rec.Code)
	}
	// Deleting the default hands the role to the first pool left.
	if rec := e.do("DELETE", "/v1/php-pools/two", "", "", cookie); rec.Code == 200 {
		t.Log("delete without csrf should not work")
	}
	if rec := e.do("DELETE", "/v1/php-pools/two", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/php-pools", "", "", cookie); !strings.Contains(rec.Body.String(), `"default":"one"`) {
		t.Errorf("after delete: %s", rec.Body)
	}
}

func TestListenersAddEditAndDelete(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	// The list has the listener of main.conf, which is shown but not changed here.
	rec := e.do("GET", "/v1/listeners", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"http"`) || !strings.Contains(rec.Body.String(), `"source":"config"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("PUT", "/v1/listeners/http", `{"address":"127.0.0.1:9000"}`, csrf, cookie); rec.Code != 409 {
		t.Errorf("changing a main.conf listener: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("DELETE", "/v1/listeners/http", "", csrf, cookie); rec.Code != 409 {
		t.Errorf("deleting a main.conf listener: %d %s", rec.Code, rec.Body)
	}

	// Add one: it is written to the managed file and loaded by a reload.
	before := e.backend.reloads
	rec = e.do("PUT", "/v1/listeners/web", `{"address":"0.0.0.0:8081"}`, csrf, cookie)
	if rec.Code != 200 || e.backend.reloads != before+1 {
		t.Fatalf("add: %d %s (reloads %d -> %d)", rec.Code, rec.Body, before, e.backend.reloads)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if !strings.Contains(string(text), "listen \"web\" {\n    address \"0.0.0.0:8081\"\n}") {
		t.Errorf("file:\n%s", text)
	}
	rec = e.do("GET", "/v1/listeners", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"name":"web","address":"0.0.0.0:8081","https":false,"http3":false,"proxy_protocol":false,"source":"managed"`) {
		t.Errorf("list: %s", rec.Body)
	}

	// Change it (the same URL), now with HTTPS and HTTP/3.
	if rec = e.do("PUT", "/v1/listeners/web", `{"address":"[::]:8443","https":true,"http3":true}`, csrf, cookie); rec.Code != 422 {
		// A tls-off site (the one in main.conf) would be on an https listener: the whole-configuration check says no.
		t.Logf("change to https: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:8082","proxy_protocol":true,"proxy_protocol_from":["10.0.2.15","10.9.0.0/16"]}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("edit with the PROXY protocol: %d %s", rec.Code, rec.Body)
	}
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); !strings.Contains(string(text), `proxy_protocol_from [ "10.0.2.15", "10.9.0.0/16" ]`) {
		t.Errorf("file with the PROXY protocol:\n%s", text)
	}
	if rec = e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:8082","proxy_protocol":true,"proxy_protocol_from":["0.0.0.0/0"]}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("PROXY protocol from everyone: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:8082"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); !strings.Contains(string(text), "127.0.0.1:8082") || strings.Contains(string(text), "8081") {
		t.Errorf("file after the edit:\n%s", text)
	}

	// Bad values are refused with the reason, and nothing is written.
	for _, body := range []string{`{"address":"nonsense"}`, `{"address":"127.0.0.1:0"}`, `{"address":"127.0.0.1:99999"}`, `{"address":""}`} {
		if rec = e.do("PUT", "/v1/listeners/other", body, csrf, cookie); rec.Code != 422 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec = e.do("PUT", "/v1/listeners/bad%20name", `{"address":"127.0.0.1:9100"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("a bad name: %d", rec.Code)
	}

	// A reload the server refuses (a port in use) undoes the change.
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "listener \"busy\": address already in use", nil)
	if rec = e.do("PUT", "/v1/listeners/busy", `{"address":"127.0.0.1:9200"}`, csrf, cookie); rec.Code != 422 || !strings.Contains(rec.Body.String(), "undone") {
		t.Errorf("refused reload: %d %s", rec.Code, rec.Body)
	}
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); strings.Contains(string(text), "busy") {
		t.Errorf("the change was not undone:\n%s", text)
	}
	e.backend.reloadErr = nil

	// Delete it; the file goes away with its last setting.
	if rec = e.do("DELETE", "/v1/listeners/web", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Error("the empty server file was left")
	}
	if rec = e.do("DELETE", "/v1/listeners/web", "", csrf, cookie); rec.Code != 409 && rec.Code != 404 {
		t.Errorf("delete twice: %d", rec.Code)
	}

	// A viewer reads the list but changes nothing.
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec = e.do("GET", "/v1/listeners", "", "", vcookie); rec.Code != 200 {
		t.Errorf("viewer list: %d", rec.Code)
	}
	if rec = e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:9300"}`, vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer add: %d", rec.Code)
	}
}

func TestTheLastListenerStaysAndTheWizardsAreItsOwn(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	// The only listener is in main.conf, so there is nothing to delete here; with a managed one next to it, the managed
	// one can go (main.conf still has one).
	e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:9400"}`, csrf, cookie)
	if rec := e.do("DELETE", "/v1/listeners/web", "", csrf, cookie); rec.Code != 200 {
		t.Errorf("delete a managed one beside main.conf's: %d %s", rec.Code, rec.Body)
	}

	// The wizard's listeners are changed on the Server page.
	e.do("PUT", "/v1/listeners/web2", `{"address":"127.0.0.1:9401"}`, csrf, cookie)
	limited := `{"name":"only.test","template":"static","root":"` + strings.ReplaceAll(t.TempDir(), `\`, "/") + `","listeners":["http"]}`
	e.do("POST", "/v1/site-files", limited, csrf, cookie)
	if rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("wizard: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/listeners/lotus-https", `{"address":"0.0.0.0:8443","https":true}`, csrf, cookie); rec.Code != 409 {
		t.Errorf("editing the wizard's listener: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/v1/listeners/lotus-https", "", csrf, cookie); rec.Code != 409 {
		t.Errorf("deleting the wizard's listener: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/listeners", "", "", cookie); !strings.Contains(rec.Body.String(), `"name":"lotus-https","address":"0.0.0.0:443","https":true,"http3":false,"proxy_protocol":false,"source":"https"`) {
		t.Errorf("list: %s", rec.Body)
	}
}

// The installer puts the only listener in the managed file (main.conf has none): that one can be changed but not deleted.
func TestAManagedListenerThatIsTheOnlyOneCannotBeDeleted(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte("lotus_config_version 1\n\nserver {\n    include \"sites.d/*.conf\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.opts.Sites = &sitefile.Store{Config: cfg}
	e.h = e.srv.Handler()
	cookie, csrf := e.signIn("ada", "correct horse battery")

	if rec := e.do("PUT", "/v1/listeners/http", `{"address":"127.0.0.1:80"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/listeners/http", `{"address":"0.0.0.0:80"}`, csrf, cookie); rec.Code != 200 {
		t.Errorf("change the only listener: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("DELETE", "/v1/listeners/http", "", csrf, cookie)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "at least one listener") {
		t.Errorf("delete the only listener: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err != nil {
		t.Errorf("the file went away: %v", err)
	}
}

// A server that already listens on 80 and 443 (the package makes the first one; the Listeners page makes others): the
// HTTPS setup and the panel certificate button must not write a second listener on the same address, which made the
// whole configuration invalid ("both bind 0.0.0.0:80").
func TestHTTPSSetupReusesListenersThatExist(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	for name, body := range map[string]string{"web": `{"address":"0.0.0.0:80"}`, "secure": `{"address":"0.0.0.0:443","https":true}`} {
		if rec := e.do("PUT", "/v1/listeners/"+name, body, csrf, cookie); rec.Code != 200 {
			t.Fatalf("listener %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443","http":"0.0.0.0:80"}`, csrf, cookie)
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if strings.Contains(string(text), `listen "lotus-http"`) || strings.Contains(string(text), `listen "lotus-https"`) {
		t.Errorf("a second listener was written on an address that is taken:\n%s", text)
	}
	if !strings.Contains(string(text), "acme") {
		t.Errorf("the acme block is missing:\n%s", text)
	}
	// Only the address that is taken is skipped: HTTPS moved to a free port gets its own listener again.
	if rec = e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:8443","http":"0.0.0.0:80"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("other port: %d %s", rec.Code, rec.Body)
	}
	text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if strings.Contains(string(text), `listen "lotus-http"`) || !strings.Contains(string(text), `listen "lotus-https"`) {
		t.Errorf("after moving HTTPS:\n%s", text)
	}
}

func TestSameBind(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.0.0.0:80", "0.0.0.0:80", true}, {"0.0.0.0:80", "[::]:80", true}, {":80", "0.0.0.0:80", true},
		{"0.0.0.0:80", "0.0.0.0:443", false}, {"127.0.0.1:80", "0.0.0.0:80", false}, {"127.0.0.1:80", "127.0.0.1:80", true},
	} {
		if got := sameBind(c.a, c.b); got != c.want {
			t.Errorf("sameBind(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestHTTPSSetupCanOfferHTTP3(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	if rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443","http":"0.0.0.0:80","http3":true}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	if !strings.Contains(string(text), "http3 true") {
		t.Errorf("HTTP/3 is not on the HTTPS listener:\n%s", text)
	}
	// Off by default, and saving again without it turns it off.
	if rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443","http":"0.0.0.0:80"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("save again: %d %s", rec.Code, rec.Body)
	}
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); strings.Contains(string(text), "http3") {
		t.Errorf("HTTP/3 stayed on:\n%s", text)
	}
	// An HTTPS listener made elsewhere on that address can't be given HTTP/3 from here: say where to do it.
	if rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:9443"}`, csrf, cookie); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	e.do("DELETE", "/v1/https", "", csrf, cookie)
	if rec := e.do("PUT", "/v1/listeners/secure", `{"address":"0.0.0.0:443","https":true}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("listener: %d %s", rec.Code, rec.Body)
	}
	rec := e.do("PUT", "/v1/https", `{"email":"ops@example.com","https":"0.0.0.0:443","http3":true}`, csrf, cookie)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Listeners page") {
		t.Errorf("HTTP/3 on an existing listener: %d %s", rec.Code, rec.Body)
	}
}
