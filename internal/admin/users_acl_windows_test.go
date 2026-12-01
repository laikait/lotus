//go:build windows

package admin

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// On Windows a file made by a rename takes the permissions of its folder, which in the program folder let every user
// read it. Every write of the accounts file must leave it private (SYSTEM, Administrators and the account that ran
// it), also after a password change.
func TestUsersFileStaysPrivateOnWindowsAfterEveryWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin-users.txt")
	u := Users{Path: path}
	for i, pw := range []string{"first password here", "a second password"} {
		if err := u.Set("owner", RoleAdmin, pw); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("icacls", path).CombinedOutput()
		if err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
		text := strings.ToLower(string(out))
		for _, bad := range []string{"builtin\\users", "everyone", "authenticated users"} {
			if strings.Contains(text, bad) {
				t.Errorf("write %d: the accounts file is open to %q:\n%s", i, bad, out)
			}
		}
	}
}
