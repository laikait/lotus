package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/admin"
)

func setupRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"setup"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func setupFixture(t *testing.T, password string) (cfg, pwFile, dir string) {
	t.Helper()
	dir = t.TempDir()
	cfg = filepath.Join(dir, "main.conf")
	if err := os.WriteFile(cfg, []byte(siteTestMain), 0o644); err != nil {
		t.Fatal(err)
	}
	pwFile = filepath.Join(t.TempDir(), "pw.txt")
	if err := os.WriteFile(pwFile, []byte(password+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, pwFile, dir
}

func TestSetupMakesTheAccountTheCertificateAndTheAdminSettings(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	code, out, errb := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17090", "--cert-ip", "203.0.113.7")
	if code != exitOK {
		t.Fatalf("setup: %d\n%s\n%s", code, out, errb)
	}

	// the account works with the password that was in the file (the trailing CR LF is not part of it)
	users := admin.Users{Path: filepath.Join(dir, "admin-users.txt")}
	if u, ok := users.Verify("owner", "correct horse battery"); !ok || u.Role != admin.RoleAdmin {
		t.Fatalf("the account does not verify: %+v %v", u, ok)
	}
	// the certificate loads, has the extra address, and the fingerprint is printed
	cf, err := admin.ReadCert(filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cf.Names, " "), "203.0.113.7") {
		t.Errorf("--cert-ip is not in the certificate: %v", cf.Names)
	}
	if !strings.Contains(out, cf.Fingerprint) {
		t.Errorf("the fingerprint is not printed:\n%s", out)
	}
	for _, want := range []string{"https://127.0.0.1:17090/", "YOUR-PUBLIC-IP:17090", "TCP 17090", "self-signed"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// the settings file has the admin, over HTTPS, and the whole configuration is valid
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	for _, want := range []string{"0.0.0.0:17090", "admin.crt", "admin.key"} {
		if !strings.Contains(string(server), want) {
			t.Errorf("the settings file lacks %q:\n%s", want, server)
		}
	}
	if code, _, e := runCLI("config", "validate", cfg); code != exitOK {
		t.Errorf("config validate: %d %s", code, e)
	}
	// the password is nowhere in what was written or printed
	for name, text := range map[string]string{"output": out + errb, "settings": string(server)} {
		if strings.Contains(text, "correct horse battery") {
			t.Errorf("the password is in the %s", name)
		}
	}
	if raw, _ := os.ReadFile(users.Path); strings.Contains(string(raw), "correct horse battery") {
		t.Error("the password is in the users file in clear")
	}
}

func TestSetupRefusesASecondRunUnlessReconfigureAndKeepsTheCertificate(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	args := []string{"--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:17091"}
	if code, _, e := setupRun(t, args...); code != exitOK {
		t.Fatalf("first: %d %s", code, e)
	}
	before, _ := admin.ReadCert(filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key"))

	if code, _, e := setupRun(t, args...); code == exitOK || !strings.Contains(e, "already") {
		t.Fatalf("a second run: %d %q", code, e)
	}
	code, out, e := setupRun(t, append(args, "--reconfigure", "--allow", "203.0.113.0/24")...)
	if code != exitOK {
		t.Fatalf("reconfigure: %d %s", code, e)
	}
	after, _ := admin.ReadCert(filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key"))
	if after.Fingerprint != before.Fingerprint {
		t.Error("--reconfigure replaced the certificate the owner may already have trusted")
	}
	server, _ := os.ReadFile(filepath.Join(dir, "sites.d", "00-lotus-server.conf"))
	if !strings.Contains(string(server), "203.0.113.0/24") || !strings.Contains(out, "203.0.113.0/24") {
		t.Errorf("the allow list was not written:\n%s", server)
	}
}

func TestSetupWithBadInputWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		password string
		args     []string
		want     string
	}{
		"a short password":        {"short", nil, "at least 10"},
		"a bad name":              {"correct horse battery", []string{"--username", "bad name!"}, "letters, digits"},
		"plain http off loopback": {"correct horse battery", []string{"--no-tls"}, "loopback"},
		"a bad cert ip":           {"correct horse battery", []string{"--cert-ip", "not-an-ip"}, "not an IP"},
		"a bad allow network":     {"correct horse battery", []string{"--allow", "10.0.0.0/99"}, "not a network"},
		"a bad address":           {"correct horse battery", []string{"--address", "nonsense"}, "HOST:PORT"},
	} {
		cfg, pw, dir := setupFixture(t, tc.password)
		args := append([]string{"--config", cfg, "--password-file", pw, "--address", "0.0.0.0:17092"}, tc.args...)
		code, _, e := setupRun(t, args...)
		if code == exitOK || !strings.Contains(e, tc.want) {
			t.Errorf("%s: %d %q (want %q)", name, code, e, tc.want)
		}
		for _, f := range []string{"admin-users.txt", "admin-tls", filepath.Join("sites.d", "00-lotus-server.conf")} {
			if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
				t.Errorf("%s: %s was written", name, f)
			}
		}
	}
}

// When the configuration is refused after the certificate and the account were made, both are taken away again.
func TestSetupUndoesItsFilesWhenTheConfigurationIsRefused(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	// port 99999 passes HOST:PORT but not the configuration check
	code, _, _ := setupRun(t, "--config", cfg, "--username", "owner", "--password-file", pw, "--address", "0.0.0.0:99999")
	if code == exitOK {
		t.Fatal("an invalid port was accepted")
	}
	for _, f := range []string{"admin-users.txt", filepath.Join("admin-tls", "admin.crt"), filepath.Join("admin-tls", "admin.key")} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was left behind", f)
		}
	}
}

func TestSetupDoesNotAskForAPasswordItCouldNotKeepSecret(t *testing.T) {
	cfg, _, dir := setupFixture(t, "x")
	// no --password-*: it must ask, and a test's standard input is not a terminal
	// An address of its own: the default one (port 7080) can be held by a LOTUS that runs on the machine.
	code, _, e := setupRun(t, "--config", cfg, "--address", "127.0.0.1:0")
	if code == exitOK || !strings.Contains(e, "not a terminal") {
		t.Fatalf("%d %q", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-users.txt")); err == nil {
		t.Error("an account was made without a password")
	}
}

func TestSetupLeavesHandWrittenAdminSettingsAlone(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	// an admin block written by hand in a file that the server block includes
	if err := os.MkdirAll(filepath.Join(dir, "sites.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	hand := "admin {\n    address \"127.0.0.1:7080\"\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "sites.d", "zz-hand.conf"), []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, e := setupRun(t, "--config", cfg, "--password-file", pw, "--reconfigure")
	if code == exitOK || !strings.Contains(e, "by hand") {
		t.Fatalf("%d %q", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "admin-tls")); err == nil {
		t.Error("a certificate was made")
	}
}

func TestAdminCertRotateMakesANewCertificateOnlyForOneLotusMade(t *testing.T) {
	cfg, pw, dir := setupFixture(t, "correct horse battery")
	if code, _, e := setupRun(t, "--config", cfg, "--password-file", pw, "--address", "0.0.0.0:17093"); code != exitOK {
		t.Fatalf("setup: %d %s", code, e)
	}
	crt, key := filepath.Join(dir, "admin-tls", "admin.crt"), filepath.Join(dir, "admin-tls", "admin.key")
	before, _ := admin.ReadCert(crt, key)
	code, out, e := runCLI("admin", "cert", "rotate", "--config", cfg, "--cert-ip", "198.51.100.4")
	if code != exitOK {
		t.Fatalf("rotate: %d %s", code, e)
	}
	after, _ := admin.ReadCert(crt, key)
	if after.Fingerprint == before.Fingerprint || !strings.Contains(out, after.Fingerprint) {
		t.Error("rotate did not make a new certificate")
	}
	if !strings.Contains(strings.Join(after.Names, " "), "198.51.100.4") {
		t.Errorf("the new address is missing: %v", after.Names)
	}
	// a certificate that someone else put there is not LOTUS's to replace
	server := filepath.Join(dir, "sites.d", "00-lotus-server.conf")
	raw, _ := os.ReadFile(server)
	other := strings.ReplaceAll(string(raw), "admin-tls/admin.crt", "elsewhere/own.crt")
	if err := os.WriteFile(server, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("admin", "cert", "rotate", "--config", cfg); code == exitOK {
		t.Errorf("rotated a foreign certificate: %s", e)
	}
}
