//go:build linux || freebsd

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestQuickStartWalkthrough follows docs/quick-start.md with a real server process: a new install with no site,
// `lotus site add`, `lotus config validate`, `lotus reload`, a request with a Host header, `lotus config explain`
// and `lotus status`. The commands are the ones the document gives (it is read, so a changed command in the
// document that this test does not follow fails here), with paths and the port made fit for a test.
func TestQuickStartWalkthrough(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "quick-start.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		"lotus site add example.com --root /var/www/example.com --aliases www.example.com",
		"lotus reload",
		"curl -i -H 'Host: example.com' http://127.0.0.1/",
		"lotus config validate /path/to/main.conf",
		"lotus config explain main.conf http://example.com/path",
		"lotus status",
	} {
		if !strings.Contains(string(doc), cmd) {
			t.Errorf("docs/quick-start.md no longer contains %q: update this test with it", cmd)
		}
	}

	dir := socketDir(t)
	conf := filepath.Join(dir, "main.conf")
	sock := filepath.Join(dir, "control.sock")
	port := freePort(t)
	// What the packages install: a main.conf that only includes sites.d/*.conf (docs/architecture/packaging.md).
	main := "lotus_config_version 1\n\nserver {\n    control { socket \"" + filepath.ToSlash(sock) + "\" }\n    include \"sites.d/*.conf\"\n}\n"
	must := func(code int, out, errOut string, what string) string {
		t.Helper()
		if code != 0 {
			t.Fatalf("%s: exit %d\nstdout: %s\nstderr: %s", what, code, out, errOut)
		}
		return out
	}
	if err := os.WriteFile(conf, []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sites.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The installer's step: the first listener.
	c, o, e := runCLI("listener", "add", "--config", conf, "http", fmt.Sprintf("127.0.0.1:%d", port))
	must(c, o, e, "listener add")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(self, "start", "-config", conf)
	cmd.Env = lotusEnv()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		runCLI("stop", "--now", "--control", sock)
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		if t.Failed() {
			b, _ := os.ReadFile(logFile.Name())
			t.Logf("server output:\n%s", b)
		}
	})
	get := func(host, path string) (int, string) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Host = host
		req.Header.Set("Accept", "text/plain")
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if st, _ := get("example.com", "/"); st != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// "A new install has no site. Until you add one, every request gets the plain 404 page."
	if st, _ := get("example.com", "/"); st != 404 {
		t.Errorf("before adding a site: status %d, want 404", st)
	}

	root := filepath.Join(dir, "www", "example.com")
	c, o, e = runCLI("site", "add", "example.com", "--root", root, "--aliases", "www.example.com", "--config", conf)
	must(c, o, e, "site add")
	if _, err := os.Stat(root); err != nil {
		t.Errorf("site add did not make the web directory: %v", err)
	}
	// "writes a welcome page into an empty web directory"
	if entries, _ := os.ReadDir(root); len(entries) == 0 {
		t.Errorf("the web directory is empty: no welcome page was written")
	}
	c, o, e = runCLI("config", "validate", conf)
	must(c, o, e, "config validate")
	c, o, e = runCLI("reload", "--control", sock)
	must(c, o, e, "reload")

	for _, host := range []string{"example.com", "www.example.com"} {
		if st, body := get(host, "/"); st != 200 || !strings.Contains(strings.ToLower(body), "<") {
			t.Errorf("GET / with Host %s: %d %.80q", host, st, body)
		}
	}
	// Without `default_site` nobody answers a host name no site has (the 404 page); `lotus site default first` gives
	// that to the first site (docs/architecture/admin.md, "Default site"), `none` writes the default down.
	if st, _ := get("other.example", "/"); st != 404 {
		t.Errorf("a host no site has, by default: status %d, want 404", st)
	}
	c, o, e = runCLI("site", "default", "first", "--config", conf)
	must(c, o, e, "site default first")
	c, o, e = runCLI("reload", "--control", sock)
	must(c, o, e, "reload")
	if st, _ := get("other.example", "/"); st != 200 {
		t.Errorf("a host no site has, default site first: status %d, want 200", st)
	}
	c, o, e = runCLI("site", "default", "none", "--config", conf)
	must(c, o, e, "site default none")
	c, o, e = runCLI("reload", "--control", sock)
	must(c, o, e, "reload")
	if st, _ := get("other.example", "/"); st != 404 {
		t.Errorf("a host no site has, default site none: status %d, want 404", st)
	}
	if st, _ := get("example.com", "/"); st != 200 {
		t.Errorf("the site itself after default none: status %d, want 200", st)
	}
	c, o, e = runCLI("config", "explain", conf, "http://example.com/path")
	if out := must(c, o, e, "config explain"); !strings.Contains(out, "example.com") {
		t.Errorf("explain does not name the site:\n%s", out)
	}
	c, o, e = runCLI("status", "--control", sock)
	if out := must(c, o, e, "status"); !strings.Contains(strings.ToLower(out), "pid") && !strings.Contains(strings.ToLower(out), "running") {
		t.Errorf("status output looks empty:\n%s", out)
	}
}
