package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSiteDefaultChoosesWhoAnswersUnknownHosts(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte(siteTestMain), 0o644); err != nil {
		t.Fatal(err)
	}
	do := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(append([]string{"site"}, append(args, "--config", cfg)...), &out, &errb)
		return code, out.String(), errb.String()
	}
	for _, n := range []string{"a.example.com", "b.example.com"} {
		if code, _, e := do("add", n, "--root", filepath.Join(dir, n)); code != exitOK {
			t.Fatalf("add %s: %d %s", n, code, e)
		}
	}
	serverFile := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
		return string(b)
	}

	if code, out, e := do("default", "none"); code != exitOK || !strings.Contains(out, "none") {
		t.Fatalf("none: %d %q %q", code, out, e)
	}
	if !strings.Contains(serverFile(), "default_site none") {
		t.Errorf("file:\n%s", serverFile())
	}
	if code, _, e := do("default", "B.example.com"); code != exitOK {
		t.Fatalf("a site: %d %q", code, e)
	}
	if !strings.Contains(serverFile(), `default_site "b.example.com"`) {
		t.Errorf("file:\n%s", serverFile())
	}
	// A site that does not exist is refused and the file stays as it was.
	if code, _, _ := do("default", "nope.example.com"); code == exitOK {
		t.Error("an unknown site was accepted")
	}
	if !strings.Contains(serverFile(), `default_site "b.example.com"`) {
		t.Errorf("a refused change altered the file:\n%s", serverFile())
	}
	if code, out, e := do("default", "auto"); code != exitOK || !strings.Contains(out, "the default") {
		t.Fatalf("auto: %d %q %q", code, out, e)
	}
	if strings.Contains(serverFile(), "default_site") {
		t.Errorf("file still has the setting:\n%s", serverFile())
	}
	if code, out, e := do("default", "first"); code != exitOK || !strings.Contains(out, "first site") {
		t.Fatalf("first: %d %q %q", code, out, e)
	}
	if !strings.Contains(serverFile(), "default_site first") {
		t.Errorf("file:\n%s", serverFile())
	}
	if code, _, _ := do("default"); code != exitUsage {
		t.Errorf("no argument: %d", code)
	}
}
