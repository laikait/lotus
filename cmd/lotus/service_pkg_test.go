package main

import (
	"os"
	"strings"
	"testing"
)

// packaging/lotus.service is the unit the .deb and .rpm install. It must be what `lotus service unit` prints
// with the package's paths, so the two cannot drift apart. Regenerate it with:
//
//	lotus service unit --user lotus --binary /usr/bin/lotus --config /etc/lotus/main.conf > packaging/lotus.service
func TestPackageUnitIsTheGeneratedOne(t *testing.T) {
	want := systemdUnit(serviceParams{User: "lotus", Binary: "/usr/bin/lotus", Config: "/etc/lotus/main.conf"})
	got, err := os.ReadFile("../../packaging/lotus.service")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(got), "\r\n", "\n") != want {
		t.Error("packaging/lotus.service is out of date: regenerate it (see the comment of this test)")
	}
}

func TestUnitLetsTheAdminSaveTheConfiguration(t *testing.T) {
	u := systemdUnit(serviceParams{User: "lotus", Binary: "/usr/bin/lotus", Config: "/srv/lotus/main.conf"})
	if !strings.Contains(u, "ReadWritePaths=/srv/lotus -/var/www\n") {
		t.Errorf("the configuration folder is not writable for the service:\n%s", u)
	}
}

// The two units of the PHP install helper are installed by the packages from packaging/; they must be what the
// code (and `lotus service install`) writes.
func TestPackageHelperUnitsAreTheGeneratedOnes(t *testing.T) {
	for file, want := range map[string]string{
		"../../packaging/lotus-php-install.path":    phpHelperPathUnit(),
		"../../packaging/lotus-php-install.service": phpHelperServiceUnit("/usr/bin/lotus"),
	} {
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ReplaceAll(string(got), "\r\n", "\n") != want {
			t.Errorf("%s is out of date: it must be what service.go generates", file)
		}
	}
}
