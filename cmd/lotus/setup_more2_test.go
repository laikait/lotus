package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/admin"
)

func TestSetupRefusesAnAddressThatASiteListenerUses(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	// the fixture has a listener; find its address and try to put the admin on the same port
	if code, out, _ := runCLI("listener", "list", "--config", cfg); code != exitOK {
		t.Fatalf("listener list: %d %s", code, out)
	}
	if code, _, e := runCLI("listener", "add", "web", "0.0.0.0:17120", "--config", cfg); code != exitOK {
		t.Fatalf("listener add: %d %s", code, e)
	}
	code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "127.0.0.1:17120")
	if code == exitOK || !strings.Contains(e, "address of the listener") {
		t.Fatalf("%d %q", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-users.txt")); err == nil {
		t.Error("an account was made for an address that collides with a listener")
	}
	if !sameBind("0.0.0.0:80", "127.0.0.1:80") || sameBind("127.0.0.1:80", "127.0.0.1:81") || sameBind("127.0.0.1:80", "127.0.0.2:80") || !sameBind("[::]:443", "10.0.0.1:443") {
		t.Error("sameBind")
	}
}

func TestSetupAllowAnyTakesTheLimitAway(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17121"}
	if code, _, e := setupRun(t, append(base, "--allow", "203.0.113.0/24")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	if code, _, e := setupRun(t, append(base, "--reconfigure", "--allow", "any")...); code != exitOK {
		t.Fatalf("any: %d %s", code, e)
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if strings.Contains(string(server), "203.0.113.0/24") || strings.Contains(string(server), "allow") {
		t.Errorf("--allow any did not clear the limit:\n%s", server)
	}
}

// A --cert-ip that the certificate does not have makes a new certificate (the owner asked for it); one it has keeps it.
func TestSetupCertIPNotInTheCertificateMakesANewOne(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17122"}
	if code, _, e := setupRun(t, append(base, "--cert-ip", "203.0.113.7")...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	crt, key := filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key")
	first, _ := admin.ReadCert(crt, key)
	// the same address again: the certificate stays
	if code, _, e := setupRun(t, append(base, "--reconfigure", "--cert-ip", "203.0.113.7")...); code != exitOK {
		t.Fatalf("same ip: %d %s", code, e)
	}
	same, _ := admin.ReadCert(crt, key)
	if same.Fingerprint != first.Fingerprint {
		t.Error("the certificate changed although it already named the address")
	}
	// another address: a new certificate, with both
	code, out, e := setupRun(t, append(base, "--reconfigure", "--cert-ip", "198.51.100.9")...)
	if code != exitOK {
		t.Fatalf("new ip: %d %s", code, e)
	}
	second, _ := admin.ReadCert(crt, key)
	if second.Fingerprint == first.Fingerprint || !strings.Contains(strings.Join(second.Names, " "), "198.51.100.9") {
		t.Errorf("the new address is not in a new certificate: %v", second.Names)
	}
	if !strings.Contains(out, "new one was made") {
		t.Errorf("the owner is not told that the fingerprint changed:\n%s", out)
	}
}

// Only one of the two paths is the standard one: it is a pair somebody else made, and both paths are kept.
func TestSetupReconfigureKeepsAPairWhereOnlyOnePathIsStandard(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17123"}
	if code, _, e := setupRun(t, base...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	otherKey := filepath.Join(t.TempDir(), "own.key")
	raw, _ := os.ReadFile(filepath.Join(dir, "admin-tls", "admin.key"))
	if err := os.WriteFile(otherKey, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	serverFile := filepath.Join(dir, "sites.d", "00-lotus-server.conf")
	text, _ := os.ReadFile(serverFile)
	changed := strings.ReplaceAll(string(text), filepath.ToSlash(filepath.Join(dir, "admin-tls", "admin.key")), filepath.ToSlash(otherKey))
	if err := os.WriteFile(serverFile, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, e := setupRun(t, append(base, "--reconfigure")...); code != exitOK {
		t.Fatalf("reconfigure: %d %s", code, e)
	}
	after, _ := os.ReadFile(serverFile)
	if !strings.Contains(string(after), filepath.ToSlash(otherKey)) {
		t.Errorf("the custom key path was replaced:\n%s", after)
	}
}

// A retained pair that does not load is refused before anything changes, so a restart cannot fail on it.
func TestSetupReconfigureRefusesARetainedPairThatDoesNotLoad(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	base := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17124"}
	if code, _, e := setupRun(t, base...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	serverFile := filepath.Join(dir, "sites.d", "00-lotus-server.conf")
	text, _ := os.ReadFile(serverFile)
	changed := strings.ReplaceAll(string(text), filepath.ToSlash(filepath.Join(dir, "admin-tls", "admin.crt")), filepath.ToSlash(filepath.Join(dir, "missing.crt")))
	changed = strings.ReplaceAll(changed, filepath.ToSlash(filepath.Join(dir, "admin-tls", "admin.key")), filepath.ToSlash(filepath.Join(dir, "missing.key")))
	if err := os.WriteFile(serverFile, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	usersBefore, _ := os.ReadFile(filepath.Join(dir, "admin-users.txt"))
	code, _, e := setupRun(t, append(base, "--reconfigure")...)
	if code == exitOK || !strings.Contains(e, "does not load") {
		t.Fatalf("%d %q", code, e)
	}
	usersAfter, _ := os.ReadFile(filepath.Join(dir, "admin-users.txt"))
	if string(usersAfter) != string(usersBefore) {
		t.Error("the accounts changed although setup refused")
	}
}

func TestRotateUsesTheSameLockAsSetup(t *testing.T) {
	cfg, pw, _ := setupFixture(t, "correct horse battery")
	if code, _, e := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17125"); code != exitOK {
		t.Fatalf("setup: %d %s", code, e)
	}
	if err := os.WriteFile(cfg+".setup.lock", []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("admin", "cert", "rotate", "--config", cfg); code == exitOK || !strings.Contains(e, "is running") {
		t.Errorf("rotate ignored the lock: %d %q", code, e)
	}
}
