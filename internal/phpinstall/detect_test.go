package phpinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePHP makes a folder that looks like a PHP for Windows (a php-cgi.exe, an ext folder, a php.ini) and returns it.
func fakePHP(t *testing.T, root, name, ini string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, "ext"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{"php-cgi.exe": "stand-in", "ext/php_curl.dll": "x", "ext/php_gd.dll": "x"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f)), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if ini != "" {
		if err := os.WriteFile(filepath.Join(dir, "php.ini"), []byte(ini), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// detectInstaller finds PHP in root only; versions maps a php-cgi.exe's folder name to what `php-cgi -v` says.
func detectInstaller(t *testing.T, root string, says map[string]string) *Installer {
	t.Helper()
	return &Installer{
		Home: filepath.Join(t.TempDir(), "lotus-php"), anyOS: true,
		Runtime:     func() error { return nil },
		DetectGlobs: []string{filepath.Join(root, "*", "php-cgi.exe")},
		Writable:    func(dir string) bool { return strings.HasSuffix(filepath.ToSlash(dir), "/open") },
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			key := filepath.Base(filepath.Dir(name))
			out, ok := says[key]
			if !ok {
				return nil, errors.New("does not start")
			}
			if len(args) > 0 && args[0] == "-i" {
				return []byte("Loaded Configuration File => " + filepath.Join(filepath.Dir(name), "php.ini") + "\n"), nil
			}
			return []byte(out), nil
		},
	}
}

const cgiBanner = "PHP %s (cgi-fcgi) (built: Nov 21 2025 10:00:00) ( NTS Visual C++ 2019 x64 )\n"

func banner(v string) string { return strings.Replace(cgiBanner, "%s", v, 1) }

func TestDetectedFindsUsablePHPOnly(t *testing.T) {
	root := t.TempDir()
	fakePHP(t, root, "xampp82", "memory_limit = 128M\n")
	fakePHP(t, root, "open", "")
	fakePHP(t, root, "broken", "")
	fakePHP(t, root, "cli", "")
	in := detectInstaller(t, root, map[string]string{
		"xampp82": banner("8.2.12"), "open": banner("8.1.30"),
		"cli": "PHP 7.4.33 (cli) (built: Nov 21 2025)\n", // not a cgi program
	})
	list, err := in.Detected(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Version != "8.2.12" || list[1].Version != "8.1.30" {
		t.Fatalf("detected %+v, want 8.2.12 then 8.1.30 (the broken one and the cli one left out)", list)
	}
	if list[0].Writable || !list[1].Writable {
		t.Errorf("the write warning is wrong: %+v", list)
	}
	if len(list[0].Token) != 16 || list[0].Token == list[1].Token {
		t.Errorf("tokens: %q %q", list[0].Token, list[1].Token)
	}
}

func TestUseKeepsTheOtherPHPsFilesAndMakesItsOwnIni(t *testing.T) {
	root := t.TempDir()
	srcIni := "[PHP]\nmemory_limit = 128M\nextension_dir = \"ext\"\nextension=curl\n"
	dir := fakePHP(t, root, "xampp82", srcIni)
	in := detectInstaller(t, root, map[string]string{"xampp82": banner("8.2.12")})
	list, _ := in.Detected(context.Background())
	if len(list) != 1 {
		t.Fatalf("detected %+v", list)
	}
	var steps []int
	if err := in.Use(context.Background(), list[0].Token, func(p int, _ string) { steps = append(steps, p) }); err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 || steps[len(steps)-1] != 100 {
		t.Errorf("progress %v", steps)
	}

	// It is listed as installed, runs where it is, and has an ini of its own whose extension_dir is absolute.
	got, err := in.Get("8.2.12")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Found || got.PHPDir != dir || got.Exe != filepath.Join(dir, "php-cgi.exe") || got.Dir != filepath.Join(in.Home, "8.2.12") {
		t.Errorf("installed: %+v", got)
	}
	ini, _ := os.ReadFile(got.Ini)
	if !strings.Contains(string(ini), `extension_dir = "`+filepath.ToSlash(filepath.Join(dir, "ext"))+`"`) || !strings.Contains(string(ini), "memory_limit = 128M") {
		t.Errorf("the ini copy:\n%s", ini)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "php.ini")); string(after) != srcIni {
		t.Errorf("the other PHP's php.ini was changed:\n%s", after)
	}

	// Once used it is no longer offered, and a second Use of the same token is refused.
	if again, _ := in.Detected(context.Background()); len(again) != 0 {
		t.Errorf("still offered: %+v", again)
	}
	if err := in.Use(context.Background(), list[0].Token, nil); !errors.Is(err, ErrNotDetected) {
		t.Errorf("a second Use: %v", err)
	}

	// Its extensions come from the other PHP's ext folder, and switching one changes only the copy.
	st, err := in.IniState("8.2.12")
	if err != nil || strings.Join(st.Available, ",") != "curl,gd" {
		t.Fatalf("IniState: %+v %v", st, err)
	}
	if err := in.ApplyIni("8.2.12", map[string]string{"memory_limit": "256M"}, map[string]bool{"gd": true}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "php.ini")); string(after) != srcIni {
		t.Errorf("the other PHP's php.ini was changed by an edit:\n%s", after)
	}
	if edited, _ := os.ReadFile(got.Ini); !strings.Contains(string(edited), "memory_limit = 256M") || !strings.Contains(string(edited), "extension=gd") {
		t.Errorf("the copy was not edited:\n%s", edited)
	}

	// Forget removes LOTUS's folder only.
	if err := in.Remove("8.2.12"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "php-cgi.exe")); err != nil {
		t.Errorf("the other PHP's program was deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(in.Home, "8.2.12")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("LOTUS's folder is still there: %v", err)
	}
	if again, _ := in.Detected(context.Background()); len(again) != 1 {
		t.Errorf("it should be offered again after Forget: %+v", again)
	}
}

func TestUseWithoutAnIniStartsFromPhpIniProduction(t *testing.T) {
	root := t.TempDir()
	dir := fakePHP(t, root, "plain", "")
	if err := os.WriteFile(filepath.Join(dir, "php.ini-production"), []byte("[PHP]\nmemory_limit = 128M\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := detectInstaller(t, root, map[string]string{"plain": banner("8.3.1")})
	in.Run = func(_ context.Context, name string, args ...string) ([]byte, error) { // `-i` names no php.ini
		if len(args) > 0 && args[0] == "-i" {
			return []byte("Loaded Configuration File => (none)\n"), nil
		}
		return []byte(banner("8.3.1")), nil
	}
	list, _ := in.Detected(context.Background())
	if err := in.Use(context.Background(), list[0].Token, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := in.Get("8.3.1")
	ini, _ := os.ReadFile(got.Ini)
	if !strings.Contains(string(ini), "memory_limit = 128M") || !strings.Contains(string(ini), "extension_dir") {
		t.Errorf("ini:\n%s", ini)
	}
}

func TestNewInstallsGoToInstallDirAndEarlierOnesStayListed(t *testing.T) {
	z := buildZip(t, nil)
	in := newInstaller(t, feedServer(t, z, ""))
	in.InstallDir = filepath.Join(t.TempDir(), "php") // the new place
	locked := ""
	in.LockDir = func(dir string) error { locked = dir; return nil }

	// A version LOTUS installed earlier, in Home.
	old := filepath.Join(in.Home, "8.1.20")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{ExeName: "x", metaFile: `{"version":"8.1.20","source":"s","sha256":"x"}`, "php.ini": "[PHP]\n"} {
		os.WriteFile(filepath.Join(old, f), []byte(body), 0o644)
	}

	if err := in.Install(context.Background(), "8.3.99", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(in.InstallDir, "8.3.99", ExeName)); err != nil {
		t.Errorf("not installed in InstallDir: %v", err)
	}
	if got := leftovers(t, in.Home); len(got) != 1 || got[0] != "8.1.20" {
		t.Errorf("Home holds %v: a new install must not go there", got)
	}
	if locked != in.InstallDir {
		t.Errorf("the new folder was not locked down (got %q)", locked)
	}
	list, _ := in.List()
	if len(list) != 2 || list[0].Version != "8.3.99" || list[1].Version != "8.1.20" {
		t.Errorf("list: %+v", list)
	}
	if err := in.Install(context.Background(), "8.3.99", nil); !errors.Is(err, ErrInstalled) {
		t.Errorf("installing twice: %v", err)
	}

	// An InstallDir that exists already is somebody else's: it is not locked.
	locked = ""
	in2 := newInstaller(t, feedServer(t, z, ""))
	in2.InstallDir = t.TempDir()
	in2.LockDir = func(dir string) error { locked = dir; return nil }
	if err := in2.Install(context.Background(), "8.3.99", nil); err != nil {
		t.Fatal(err)
	}
	if locked != "" {
		t.Errorf("an existing folder was locked: %q", locked)
	}
}

func TestAFolderThatCannotBeLockedIsNotLeftOpen(t *testing.T) {
	z := buildZip(t, nil)
	in := newInstaller(t, feedServer(t, z, ""))
	in.InstallDir = filepath.Join(t.TempDir(), "php")
	in.LockDir = func(string) error { return errors.New("icacls failed") }
	if err := in.Install(context.Background(), "8.3.99", nil); err == nil || !strings.Contains(err.Error(), "icacls failed") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(in.InstallDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the open folder was left: %v", err)
	}
}

func TestIonCubeIsNotOfferedForAPHPFoundOnTheComputer(t *testing.T) {
	root := t.TempDir()
	dir := fakePHP(t, root, "xampp82", "[PHP]\n")
	in := detectInstaller(t, root, map[string]string{"xampp82": banner("8.2.12")})
	list, _ := in.Detected(context.Background())
	if err := in.Use(context.Background(), list[0].Token, nil); err != nil {
		t.Fatal(err)
	}
	st, err := in.IonCube("8.2.12")
	if err != nil || st.Available || !strings.Contains(st.Message, "found on this computer") {
		t.Errorf("state: %+v %v", st, err)
	}
	if err := in.InstallIonCube(context.Background(), "8.2.12", nil); err == nil {
		t.Error("the loader was installed into someone else's PHP")
	}
	if err := in.SetIonCube("8.2.12", true); err == nil {
		t.Error("the loader was switched on")
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*", "*ioncube*")); len(files) != 0 {
		t.Errorf("files were written into the other PHP: %v", files)
	}
}
