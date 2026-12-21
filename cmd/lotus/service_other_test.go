//go:build !windows

package main

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSystemdInstallAndUninstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux only")
	}
	old := systemdPath
	systemdPath = filepath.Join(t.TempDir(), "lotus.service")
	defer func() { systemdPath = old }()
	if code, out, errOut := runCLI("service", "install", "--binary", "/opt/lotus"); code != exitOK || !strings.Contains(out, "systemctl daemon-reload") {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if data, _ := os.ReadFile(systemdPath); !strings.Contains(string(data), "ExecStart=/opt/lotus start") {
		t.Errorf("%s", data)
	}
	if code, _, errOut := runCLI("service", "install"); code != exitUsage || !strings.Contains(errOut, "--force") {
		t.Errorf("must not overwrite: %d %s", code, errOut)
	}
	if code, _, _ := runCLI("service", "install", "--force"); code != exitOK {
		t.Errorf("--force: %d", code)
	}
	if code, _, _ := runCLI("service", "uninstall"); code != exitOK {
		t.Errorf("uninstall: %d", code)
	}
	if code, _, _ := runCLI("service", "uninstall"); code != exitNotFound {
		t.Errorf("second uninstall: %d", code)
	}
}

// The launchd property list is well-formed XML with the program, its arguments and the account.
func TestLaunchdPlist(t *testing.T) {
	text, err := serviceUnit("darwin", serviceParams{Config: "/usr/local/etc/lotus/main.conf", User: "_lotus", Binary: "/usr/local/bin/lotus & co"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Dict struct {
			Items []string `xml:",any"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("not well-formed XML: %v\n%s", err, text)
	}
	for _, want := range []string{"<string>dev.lotus.server</string>", "<string>/usr/local/bin/lotus &amp; co</string>", "<string>start</string>",
		"<string>/usr/local/etc/lotus/main.conf</string>", "<string>_lotus</string>", "<key>KeepAlive</key>", "<key>RunAtLoad</key>"} {
		if !strings.Contains(text, want) {
			t.Errorf("the plist lacks %s:\n%s", want, text)
		}
	}
}

// Installing the FreeBSD and macOS definitions writes the file with the right mode, refuses to overwrite and removes it.
func TestServiceInstallFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lotus")
	var out, errOut strings.Builder
	next := 0
	if code := serviceInstallFile(path, rcdScript(serviceParams{Config: "/c", User: "u", Binary: "/b"}), 0o755, false, &out, &errOut, func() { next++ }); code != exitOK || next != 1 {
		t.Fatalf("%d %s next=%d", code, errOut.String(), next)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("mode: %v %v", fi, err)
	}
	if code := serviceInstallFile(path, "x", 0o755, false, &out, &errOut, func() {}); code != exitUsage || !strings.Contains(errOut.String(), "--force") {
		t.Errorf("must not overwrite: %d %s", code, errOut.String())
	}
	if code := serviceInstallFile(path, "x", 0o755, true, &out, &errOut, func() {}); code != exitOK {
		t.Errorf("--force: %d", code)
	}
	if code := serviceUninstallFile(path, "hint", &out, &errOut); code != exitOK {
		t.Errorf("uninstall: %d", code)
	}
	if code := serviceUninstallFile(path, "hint", &out, &errOut); code != exitNotFound {
		t.Errorf("second uninstall: %d", code)
	}
}
