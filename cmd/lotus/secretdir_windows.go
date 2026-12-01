//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

// protectSecretDir makes dir readable by SYSTEM (the service), Administrators and the account that runs this command,
// and nobody else, and stops it taking permissions from its parent. The folder holds the private key of the web
// admin's certificate. The account that runs `lotus setup` is added so a person who is not elevated can still manage
// the folder they made.
func protectSecretDir(dir string) error {
	grants := []string{"*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F"}
	if u, err := user.Current(); err == nil && strings.HasPrefix(u.Uid, "S-1-") {
		grants = append(grants, "*"+u.Uid+":(OI)(CI)F")
	}
	// /reset drops every explicit entry (a restored folder may carry a grant to any user or group), /inheritance:r
	// drops the inherited ones, and only the grants below are set: the folder ends with exactly those.
	icacls := filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe")
	// two calls (icacls does not accept /reset together with /inheritance)
	if out, err := exec.Command(icacls, dir, "/reset").CombinedOutput(); err != nil {
		return fmt.Errorf("could not reset the access to %s: %v %s", dir, err, strings.TrimSpace(string(out)))
	}
	args := append([]string{dir, "/inheritance:r", "/grant:r"}, grants...)
	out, err := exec.Command(icacls, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("could not restrict access to %s: %v %s", dir, err, strings.TrimSpace(string(out)))
	}
	return nil
}
