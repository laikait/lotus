package server

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/config/model"
	"golang.org/x/crypto/bcrypt"
)

func basicHeader(user, pass string) map[string]string {
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))}
}

func writeUsers(t *testing.T, path string, users map[string]string) {
	t.Helper()
	var b []byte
	for u, p := range users {
		h, err := bcrypt.GenerateFromPassword([]byte(p), 4)
		must(t, err)
		b = append(b, []byte(u+":"+string(h)+"\n")...)
	}
	must(t, os.WriteFile(path, b, 0o600))
}

func authServer(t *testing.T, paths []string) (base string, usersFile string) {
	t.Helper()
	usersFile = filepath.Join(t.TempDir(), "htpasswd")
	writeUsers(t, usersFile, map[string]string{"alice": "s3cret"})
	cfg := routedConfig(t, func(s *model.Site) {
		must(t, os.MkdirAll(filepath.Join(s.Root, "admin"), 0o755))
		must(t, os.MkdirAll(filepath.Join(s.Root, "administrator"), 0o755))
		must(t, os.MkdirAll(filepath.Join(s.Root, "public"), 0o755))
		must(t, os.WriteFile(filepath.Join(s.Root, "admin", "x.txt"), []byte("secret-x"), 0o644))
		must(t, os.WriteFile(filepath.Join(s.Root, "administrator", "x.txt"), []byte("open-x"), 0o644))
		s.BasicAuth = &model.BasicAuth{UsersFile: usersFile, Realm: "Staff", Paths: paths}
	}, []model.Route{{Kind: model.RoutePrefix, Path: "/", Actions: model.Actions{TryFiles: []string{"{uri}", "{uri}/"}}}})
	h := start(t, cfg)
	return "http://" + h.addr("http"), usersFile
}

func TestSiteBasicAuthWholeSite(t *testing.T) {
	base, _ := authServer(t, nil)
	resp, _ := do(t, "GET", base+"/page.html", nil, "")
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != `Basic realm="Staff", charset="UTF-8"` {
		t.Errorf("no credentials: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	for name, h := range map[string]map[string]string{"wrong password": basicHeader("alice", "nope"), "unknown user": basicHeader("bob", "s3cret"), "unknown user, the old dummy password": basicHeader("bob", "lotus-no-such-user"), "empty": basicHeader("alice", "")} {
		if resp, _ := do(t, "GET", base+"/page.html", h, ""); resp.StatusCode != 401 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if resp, body := do(t, "GET", base+"/page.html", basicHeader("alice", "s3cret"), ""); resp.StatusCode != 200 || body != "page" {
		t.Errorf("right password: %d %q", resp.StatusCode, body)
	}
	// An error page does not leak past the password either.
	if resp, _ := do(t, "GET", base+"/missing", nil, ""); resp.StatusCode != 401 {
		t.Errorf("a missing file without a password: %d, want 401", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", base+"/.well-known/acme-challenge/token", nil, ""); resp.StatusCode == 401 {
		t.Errorf("the ACME challenge path asked for a password")
	}
}

func TestSecuritySiteBasicAuthPaths(t *testing.T) {
	base, _ := authServer(t, []string{"/admin/", "/Public/../hidden"})
	open := []string{"/page.html", "/administrator/x.txt", "/adminx"}
	for _, p := range open {
		if resp, _ := do(t, "GET", base+p, nil, ""); resp.StatusCode == 401 {
			t.Errorf("%s asked for a password", p)
		}
	}
	// Every spelling of the protected path needs the password.
	for _, p := range []string{"/admin", "/admin/", "/admin/x.txt", "//admin/x.txt", "/ADMIN/x.txt", "/admin/./x.txt", "/public/../admin/x.txt", "/a/../admin/x.txt", "/hidden/y"} {
		resp, body := do(t, "GET", base+p, nil, "")
		if resp.StatusCode != 401 || body == "secret-x" {
			t.Errorf("%s: %d %q, want 401", p, resp.StatusCode, body)
		}
	}
	if resp, body := do(t, "GET", base+"/admin/x.txt", basicHeader("alice", "s3cret"), ""); resp.StatusCode != 200 || body != "secret-x" {
		t.Errorf("with the password: %d %q", resp.StatusCode, body)
	}
}

func TestSecuritySiteBasicAuthLockout(t *testing.T) {
	base, _ := authServer(t, nil)
	for i := 0; i < siteAuthFailures; i++ {
		do(t, "GET", base+"/page.html", basicHeader("alice", "wrong"), "")
	}
	resp, _ := do(t, "GET", base+"/page.html", basicHeader("alice", "s3cret"), "")
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Errorf("after %d wrong passwords, the right one: %d, want 429 with Retry-After", siteAuthFailures, resp.StatusCode)
	}
}

func TestSiteBasicAuthFileChangesAndErrors(t *testing.T) {
	base, file := authServer(t, nil)
	if resp, _ := do(t, "GET", base+"/page.html", basicHeader("carol", "pw"), ""); resp.StatusCode != 401 {
		t.Fatalf("carol before: %d", resp.StatusCode)
	}
	writeUsers(t, file, map[string]string{"alice": "s3cret", "carol": "pw"})
	time.Sleep(2200 * time.Millisecond)
	if resp, _ := do(t, "GET", base+"/page.html", basicHeader("carol", "pw"), ""); resp.StatusCode != 200 {
		t.Errorf("carol after the file changed: %d", resp.StatusCode)
	}
	// A file that disappears keeps the last good copy: users are not locked out by an editor's save.
	must(t, os.Remove(file))
	time.Sleep(2200 * time.Millisecond)
	if resp, _ := do(t, "GET", base+"/page.html", basicHeader("alice", "s3cret"), ""); resp.StatusCode != 200 {
		t.Errorf("alice with the file gone: %d, want the last copy to serve", resp.StatusCode)
	}

	// At start a missing file stops the server (a protected site must not come up open).
	cfg := routedConfig(t, func(s *model.Site) {
		s.BasicAuth = &model.BasicAuth{UsersFile: filepath.Join(t.TempDir(), "nope"), Realm: "x"}
	}, nil)
	if _, err := New(cfg, Options{}); err == nil {
		t.Errorf("a server started with a missing password file")
	}
}
