package sitefile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWelcomePagesShowNoPathAndRunNothing(t *testing.T) {
	for name, page := range map[string]string{
		"installer": WelcomePage(WelcomeInstaller, "", false),
		"site":      WelcomePage(WelcomeSite, "example.com", false),
		"php site":  WelcomePage(WelcomeSite, "example.com", true),
	} {
		for _, bad := range []string{`C:\`, `C:/`, "main.conf", "/etc/", "/var/", "Program Files", ".conf", "<script", "http://localhost", `href="http`, "src=", "@import", "url(http", `url("`} {
			if strings.Contains(page, bad) {
				t.Errorf("%s: the page contains %q", name, bad)
			}
		}
		for _, want := range []string{"<!DOCTYPE html>", `name="viewport"`, "Online", "Powered by"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page lacks %q", name, want)
			}
		}
		if len(page) > 9000 {
			t.Errorf("%s: %d bytes", name, len(page))
		}
	}
	if p := WelcomePage(WelcomeInstaller, "", false); !strings.Contains(p, "<title>LOTUS is running</title>") || strings.Contains(p, "<?php") {
		t.Error("the installer page")
	}
	if p := WelcomePage(WelcomeSite, "example.com", true); !strings.Contains(p, "<title>example.com is ready</title>") || !strings.Contains(p, "<?php echo htmlspecialchars(PHP_VERSION); ?>") {
		t.Error("the PHP site page")
	}
}

func TestTheSiteNameCannotInjectMarkup(t *testing.T) {
	page := WelcomePage(WelcomeSite, `"><script>alert(1)</script>`, false)
	if strings.Contains(page, "<script>alert") || !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("the name was not escaped:\n%.400s", page)
	}
}

// installer/index.html is written by `go run ./tools/mkwelcome`.
func TestTheInstallersSamplePageIsTheGeneratedOne(t *testing.T) {
	got, err := os.ReadFile(filepath.Join("..", "..", "installer", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may turn the line endings into CRLF; the text is what counts.
	if strings.ReplaceAll(string(got), "\r\n", "\n") != WelcomePage(WelcomeInstaller, "", false) {
		t.Error("installer/index.html is out of date: run `go run ./tools/mkwelcome`")
	}
}

func TestANewSiteGetsAWelcomePageAndAnExistingOneIsKept(t *testing.T) {
	dir := t.TempDir()
	root := filepath.ToSlash(filepath.Join(dir, "www", "shop"))
	store := &Store{Config: filepath.Join(dir, "main.conf")}
	if err := os.WriteFile(store.Config, []byte("lotus_config_version 1\nserver {\n    listen \"http\" {\n        address \"127.0.0.1:18999\"\n    }\n    include \"sites.d/*.conf\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(Spec{Name: "shop.example.com", Root: root}, true); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil || string(page) != WelcomePage(WelcomeSite, "shop.example.com", false) {
		t.Fatalf("index.html: %v\n%.200s", err, page)
	}
	if strings.Contains(string(page), strings.ReplaceAll(root, "/", `\`)) || strings.Contains(string(page), root) {
		t.Error("the page shows the web directory")
	}

	// A web directory that has a page already is left alone.
	root2 := filepath.ToSlash(filepath.Join(dir, "www", "old"))
	if err := os.MkdirAll(filepath.FromSlash(root2), 0o755); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(filepath.FromSlash(root2), "index.html")
	if err := os.WriteFile(mine, []byte("my own page"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(Spec{Name: "old.example.com", Root: root2}, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(mine); string(got) != "my own page" {
		t.Errorf("an existing page was overwritten: %q", got)
	}
}
