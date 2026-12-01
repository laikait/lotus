//go:build windows

package admin

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

// protectFile makes a file readable by SYSTEM, Administrators and the account that runs this process, and nobody else,
// and stops it taking permissions from its folder (the program folder lets ordinary users read). It is applied to the
// accounts file before the password hashes are written into it, on every replacement: a file made by a rename keeps
// the folder's permissions, not those of the file it replaces.
func protectFile(path string) error {
	grants := []string{"*S-1-5-18:F", "*S-1-5-32-544:F"}
	if u, err := user.Current(); err == nil && strings.HasPrefix(u.Uid, "S-1-") {
		grants = append(grants, "*"+u.Uid+":F")
	}
	// /reset drops every explicit entry, /inheritance:r the inherited ones; only the grants below remain.
	icacls := filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe")
	// two calls (icacls does not accept /reset together with /inheritance)
	if out, err := exec.Command(icacls, path, "/reset").CombinedOutput(); err != nil {
		return fmt.Errorf("could not reset the access to %s: %v %s", path, err, strings.TrimSpace(string(out)))
	}
	args := append([]string{path, "/inheritance:r", "/grant:r"}, grants...)
	out, err := exec.Command(icacls, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("could not restrict access to %s: %v %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}
