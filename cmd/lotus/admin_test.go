package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/admin"
)

func TestAdminUsersPath(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "main.conf")
	if got := adminUsersPath(cfg, nil); got != filepath.Join(filepath.Dir(cfg), "admin-users.txt") {
		t.Errorf("default: %s", got)
	}
}

func TestDecodeText(t *testing.T) {
	utf16le := []byte{'p', 0, 'w', 0, '\r', 0, '\n', 0}
	for name, in := range map[string][]byte{
		"plain":        []byte("pw\r\n"),
		"utf8 bom":     append([]byte{0xEF, 0xBB, 0xBF}, "pw\n"...),
		"utf16 bom":    append([]byte{0xFF, 0xFE}, utf16le...),
		"utf16 no bom": utf16le,
	} {
		if got := firstLine(decodeText(in)); got != "pw" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAdminPasswdFromStdinAndUsers(t *testing.T) {
	dir := t.TempDir()
	users := filepath.Join(dir, "u.txt")

	r, w, _ := os.Pipe()
	_, _ = w.WriteString("a long enough password\n")
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()

	var out, errb bytes.Buffer
	if code := run([]string{"admin", "passwd", "ada", "--password-stdin", "--users", users}, &out, &errb); code != exitOK {
		t.Fatalf("passwd: %d %s", code, errb.String())
	}
	if _, ok := (admin.Users{Path: users}).Verify("ada", "a long enough password"); !ok {
		t.Error("the account does not accept its password")
	}

	out.Reset()
	if code := run([]string{"admin", "users", "--users", users}, &out, &errb); code != exitOK || !strings.Contains(out.String(), "ada\tadmin") {
		t.Errorf("users: %d %q", code, out.String())
	}
	if code := run([]string{"admin", "passwd", "../x", "--users", users}, &out, &errb); code == exitOK {
		t.Error("a bad name was accepted")
	}
}

func TestAdminTokenCreateListRevoke(t *testing.T) {
	users := filepath.Join(t.TempDir(), "u.txt")
	var out, errb bytes.Buffer
	if code := run([]string{"admin", "token", "create", "--users", users, "--label", "ci deploy", "--role", "admin", "--expires", "30d", "--allow", "10.0.0.0/8"}, &out, &errb); code != exitOK {
		t.Fatalf("create: %d %s", code, errb.String())
	}
	token := strings.TrimSpace(out.String())
	if !strings.HasPrefix(token, "lotus_v1.") || strings.Count(token, "\n") != 0 {
		t.Fatalf("standard output must be the token alone: %q", out.String())
	}
	if strings.Contains(errb.String(), token) {
		t.Error("the token is printed twice")
	}
	data, err := os.ReadFile(admin.TokensPathFor(users))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token[len(token)-43:]) {
		t.Error("the secret is in the tokens file")
	}
	out.Reset()
	if code := run([]string{"admin", "token", "list", "--users", users}, &out, &errb); code != exitOK || !strings.Contains(out.String(), "ci deploy") || !strings.Contains(out.String(), "10.0.0.0/8") || strings.Contains(out.String(), token) {
		t.Errorf("list: %d %q", code, out.String())
	}
	id := strings.Split(token, ".")[1]
	out.Reset()
	if code := run([]string{"admin", "token", "revoke", id, "--users", users}, &out, &errb); code != exitOK || !strings.Contains(out.String(), "revoked") {
		t.Errorf("revoke: %d %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"admin", "token", "revoke", id, "--users", users}, &out, &errb); code != exitOK || !strings.Contains(out.String(), "nothing to do") {
		t.Errorf("second revoke: %d %q", code, out.String())
	}
	for name, args := range map[string][]string{
		"no label":    {"admin", "token", "create", "--users", users},
		"bad expiry":  {"admin", "token", "create", "--users", users, "--label", "x", "--expires", "soon"},
		"bad address": {"admin", "token", "create", "--users", users, "--label", "x", "--allow", "nope"},
	} {
		if code := run(args, &out, &errb); code == exitOK {
			t.Errorf("%s: accepted", name)
		}
	}
}
