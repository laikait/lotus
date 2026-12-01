package phpinstall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// RuntimeURL is where the person gets the Visual C++ runtime that PHP for Windows needs.
const RuntimeURL = "https://aka.ms/vs/17/release/vc_redist.x64.exe"

// RuntimeCheck looks for the Visual C++ runtime DLLs in the system folder. Without them php-cgi.exe does not start.
func RuntimeCheck() error {
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	for _, dll := range []string{"vcruntime140.dll", "vcruntime140_1.dll"} {
		if _, err := os.Stat(filepath.Join(sys, dll)); err != nil {
			return &RuntimeError{Missing: dll}
		}
	}
	return nil
}

// lockDir makes dir writable by SYSTEM and Administrators only, and readable by ordinary users, and stops it taking
// permissions from its parent (a folder made in C:\ is otherwise open to every user). The service runs php-cgi.exe as
// SYSTEM: if a user could replace it, that user would run code as SYSTEM.
func lockDir(dir string) error {
	out, err := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe"), dir, "/inheritance:r",
		"/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F", "*S-1-5-32-545:(OI)(CI)RX").CombinedOutput()
	if err != nil {
		return fmt.Errorf("could not restrict access to %s: %v %s", dir, err, strings.TrimSpace(string(out)))
	}
	return nil
}

var writableAce = regexp.MustCompile(`(?i)(Everyone|BUILTIN\\Users|NT AUTHORITY\\Authenticated Users):\S*(\((F|M|W|WD|AD)\))`)

// writableByOthers says whether Users, Authenticated Users or Everyone may write in dir (from icacls). It is a warning
// only: if icacls can't be run the answer is false.
func writableByOthers(dir string) bool {
	out, err := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe"), dir).CombinedOutput()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if writableAce.MatchString(line) {
			return true
		}
	}
	return false
}

// DefaultInstallDir is where new PHP versions are installed: C:\php (on the system drive), the usual place on Windows.
func DefaultInstallDir() string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return drive + `\php`
}
