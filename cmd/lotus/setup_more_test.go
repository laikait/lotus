package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/admin"
)

// A reconfigure changes only what it is told to: the address and the allow list stay when they are not given.
func TestSetupReconfigureKeepsWhatItIsNotToldToChange(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw}
	if code, _, e := setupRun(t, append(base, "--address", "0.0.0.0:17110", "--allow", "203.0.113.0/24", "--allow", "198.51.100.0/24")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	// a new password only: the address and both networks must stay
	if code, _, e := setupRun(t, append(base, "--reconfigure")...); code != exitOK {
		t.Fatalf("reconfigure: %d %s", code, e)
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	for _, want := range []string{"0.0.0.0:17110", "203.0.113.0/24", "198.51.100.0/24"} {
		if !strings.Contains(string(server), want) {
			t.Errorf("a reconfigure that did not mention it lost %q:\n%s", want, server)
		}
	}
	// giving --allow replaces the list
	if code, _, e := setupRun(t, append(base, "--reconfigure", "--allow", "192.0.2.0/24")...); code != exitOK {
		t.Fatalf("reconfigure allow: %d %s", code, e)
	}
	server, _ = os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if strings.Contains(string(server), "203.0.113.0/24") || !strings.Contains(string(server), "192.0.2.0/24") {
		t.Errorf("--allow did not replace the list:\n%s", server)
	}
}

// A certificate that somebody else put there is kept by a reconfigure, not replaced by a generated one.
func TestSetupReconfigureKeepsACertificateThatIsNotLotuss(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17111"}
	if code, _, e := setupRun(t, base...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	// move the pair to another place and point the settings at it, as a real certificate would be
	elsewhere := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"admin.crt", "admin.key"} {
		b, _ := os.ReadFile(filepath.Join(dir, "admin-tls", n))
		if err := os.WriteFile(filepath.Join(elsewhere, "own-"+n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	serverFile := filepath.Join(dir, "sites.d", "00-lotus-server.conf")
	raw, _ := os.ReadFile(serverFile)
	text := strings.ReplaceAll(string(raw), filepath.ToSlash(filepath.Join(dir, "admin-tls", "admin.crt")), filepath.ToSlash(filepath.Join(elsewhere, "own-admin.crt")))
	text = strings.ReplaceAll(text, filepath.ToSlash(filepath.Join(dir, "admin-tls", "admin.key")), filepath.ToSlash(filepath.Join(elsewhere, "own-admin.key")))
	if err := os.WriteFile(serverFile, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, e := setupRun(t, append(base, "--reconfigure")...); code != exitOK {
		t.Fatalf("reconfigure: %d %s", code, e)
	}
	after, _ := os.ReadFile(serverFile)
	if !strings.Contains(string(after), "own-admin.crt") {
		t.Errorf("the certificate of the owner was replaced:\n%s", after)
	}
}

func TestSetupWorksWithARelativeConfigPath(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	code, _, e := setupRun(t, "--config", filepath.Base(cfg), "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17112")
	if code != exitOK {
		t.Fatalf("a relative --config: %d %s", code, e)
	}
	if c, _, e := runCLI("config", "validate", cfg); c != exitOK {
		t.Errorf("config validate: %d %s", c, e)
	}
}

// An address that cannot be bound is refused before anything is written: the service would not start.
func TestSetupRefusesAPortThatIsInUse(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", addr)
	if code == exitOK || !strings.Contains(e, "cannot be used") {
		t.Fatalf("%d %q", code, e)
	}
	for _, f := range []string{"admin-users.txt", "admin-tls"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was written for an address that cannot be used", f)
		}
	}
}

func TestSetupRefusesToRunTwiceAtOnce(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	if err := os.WriteFile(cfg+".setup.lock", []byte("123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17113")
	if code == exitOK || !strings.Contains(e, "another `lotus setup`") {
		t.Fatalf("%d %q", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-users.txt")); err == nil {
		t.Error("an account was made while another setup holds the lock")
	}
	// a leftover lock from long ago is replaced, and the lock is gone afterwards
	old := cfg + ".setup.lock"
	past := testTimeAgo()
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17113"); code != exitOK {
		t.Fatalf("with a stale lock: %d %s", code, e)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the lock file was left behind")
	}
}

// When the configuration is refused, the users file is put back exactly as it was, with the accounts of before.
func TestSetupRestoresTheUsersFileExactlyWhenItFails(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	users := admin.Users{Path: filepath.Join(dir, "admin-users.txt")}
	if err := users.Set("old", admin.RoleAdmin, "an older account pw"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(users.Path)
	// no admin settings yet, an account exists: refused without --reconfigure; with it, a bad port fails after the account was added
	code, _, _ := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:99999", "--reconfigure")
	if code == exitOK {
		t.Fatal("an invalid port was accepted")
	}
	after, _ := os.ReadFile(users.Path)
	if string(after) != string(before) {
		t.Errorf("the users file changed:\nbefore: %q\nafter:  %q", before, after)
	}
}

func testTimeAgo() time.Time { return time.Now().Add(-3 * time.Hour) }
