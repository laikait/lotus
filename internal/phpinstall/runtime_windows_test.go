package phpinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The real icacls: a folder LOTUS makes must not be writable by ordinary users, and the check must see the difference
// between such a folder and an open one. It changes permissions, so it runs only when asked:
//
//	set LOTUS_TEST_ICACLS=1 && go test ./internal/phpinstall -run TestRealICACLS
func TestRealICACLS(t *testing.T) {
	if os.Getenv("LOTUS_TEST_ICACLS") == "" {
		t.Skip("set LOTUS_TEST_ICACLS=1 to run (it changes the ACL of a folder it makes in the temp folder)")
	}
	open := filepath.Join(t.TempDir(), "open")
	locked := filepath.Join(t.TempDir(), "locked")
	for _, d := range []string{open, locked} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Give the "open" one an explicit write right for Users, so the answer does not depend on the temp folder's ACL.
	icacls := filepath.Join(os.Getenv("SystemRoot"), "System32", "icacls.exe")
	if out, err := exec.Command(icacls, open, "/grant", "*S-1-5-32-545:(OI)(CI)M").CombinedOutput(); err != nil {
		t.Fatalf("icacls grant: %v %s", err, out)
	}
	t.Cleanup(func() { // give the folder back to the test's cleanup
		for _, d := range []string{open, locked} {
			exec.Command(icacls, d, "/reset", "/T").Run()
		}
	})
	if err := lockDir(locked); err != nil {
		t.Fatal(err)
	}
	if !writableByOthers(open) {
		t.Error("a folder Users can modify was not reported")
	}
	if writableByOthers(locked) {
		t.Error("the locked folder is still writable by ordinary users")
	}
	out, _ := exec.Command(icacls, locked).CombinedOutput()
	t.Logf("%s", strings.ReplaceAll(string(out), locked, "<locked>"))
	for _, want := range []string{"NT AUTHORITY\\SYSTEM:(OI)(CI)(F)", "BUILTIN\\Administrators:(OI)(CI)(F)", "BUILTIN\\Users:(OI)(CI)(RX)"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("icacls does not show %q", want)
		}
	}
}
