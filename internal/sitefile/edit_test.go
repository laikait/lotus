package sitefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// handSite writes a site file by hand (not through Add), the kind the editor is for, and returns its editor name.
func handSite(t *testing.T, st *Store, dir string) string {
	t.Helper()
	if err := os.MkdirAll(st.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	web := filepath.ToSlash(filepath.Join(dir, "web"))
	text := "site \"hand.test\" {\n    root \"" + web + "\"\n    tls off\n}\n"
	if err := os.WriteFile(st.File("hand"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return "sites.d/hand.conf"
}

func TestEditorOnlyOpensSiteFiles(t *testing.T) {
	st, dir := newStore(t)
	name := handSite(t, st, dir)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("x"), 0o600)
	for _, bad := range []string{"../secret.txt", "secret.txt", "sites.d/../main.conf", "sites.d/sub/a.conf", "/etc/passwd", `C:\Windows\win.ini`, "sites.d/a.conf.bak", "sites.d/.hidden.conf", ""} {
		if _, err := st.ReadFile(bad); !errors.Is(err, ErrBadName) {
			t.Errorf("ReadFile(%q): %v", bad, err)
		}
	}
	text, err := st.ReadFile(name)
	if err != nil || !strings.Contains(text, `site "hand.test"`) {
		t.Fatalf("%s: %v %q", name, err, text)
	}
}

// The main file and the managed server file hold what the typed pages manage (listeners, PHP programs, the admin and
// metrics settings), so the editor never opens them, in any spelling, for any of its calls.
func TestEditorRefusesTheMainFileAndTheServerFile(t *testing.T) {
	st, dir := newStore(t)
	if _, err := st.SaveServer(ServerSpec{Listeners: []ListenerSpec{{Name: "web", Address: "127.0.0.1:8081"}}}); err != nil {
		t.Fatal(err)
	}
	handSite(t, st, dir)
	before, _ := os.ReadFile(st.Config)
	for _, bad := range []string{
		"main.conf", "MAIN.CONF", "./main.conf", "sites.d/../main.conf",
		"sites.d/00-lotus-server.conf", "sites.d/00-LOTUS-Server.conf", "sites.d/00-lotus-server.CONF",
	} {
		if _, err := st.ReadFile(bad); !errors.Is(err, ErrBadName) {
			t.Errorf("ReadFile(%q): %v", bad, err)
		}
		if _, err := st.CheckFile(bad, "x"); !errors.Is(err, ErrBadName) {
			t.Errorf("CheckFile(%q): %v", bad, err)
		}
		if _, err := st.SaveFile(bad, "x"); !errors.Is(err, ErrBadName) {
			t.Errorf("SaveFile(%q): %v", bad, err)
		}
	}
	if after, _ := os.ReadFile(st.Config); string(after) != string(before) {
		t.Error("a refused call changed main.conf")
	}
	files, err := st.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name == "main.conf" || strings.Contains(strings.ToLower(f.Name), "00-lotus-server") {
			t.Errorf("the editor lists %q", f.Name)
		}
	}
}

func TestFilesListsOnlySites(t *testing.T) {
	st, dir := newStore(t)
	web := filepath.ToSlash(filepath.Join(dir, "web"))
	if _, err := st.Add(Spec{Name: "a.test", Root: web}, false); err != nil {
		t.Fatal(err)
	}
	handSite(t, st, dir)
	files, err := st.Files()
	if err != nil || len(files) != 2 || files[0].Name != "sites.d/a.test.conf" || !files[0].Managed || files[1].Name != "sites.d/hand.conf" || files[1].Managed {
		t.Fatalf("files: %+v %v", files, err)
	}
}

func TestCheckFileKeepsNothing(t *testing.T) {
	st, dir := newStore(t)
	name := handSite(t, st, dir)
	before, _ := st.ReadFile(name)

	if _, err := st.CheckFile(name, before+"\n# a comment\n"); err != nil {
		t.Fatalf("a valid file was refused: %v", err)
	}
	diags, err := st.CheckFile(name, before+"\nthis is not valid\n")
	var invalid *InvalidError
	if !errors.As(err, &invalid) || len(diags) == 0 {
		t.Fatalf("an invalid file was accepted: %v", err)
	}
	if after, _ := st.ReadFile(name); after != before {
		t.Error("checking changed the file")
	}
}

func TestSaveFileKeepsABackupAndRefusesAnInvalidFile(t *testing.T) {
	st, dir := newStore(t)
	name := handSite(t, st, dir)
	before, _ := st.ReadFile(name)

	next := before + "\n# edited in the admin\n"
	old, err := st.SaveFile(name, next)
	if err != nil || string(old) != before {
		t.Fatalf("save: %v", err)
	}
	if got, _ := st.ReadFile(name); got != next {
		t.Error("the new text was not saved")
	}
	if bak, _ := os.ReadFile(filepath.Join(dir, "sites.d", "hand.conf.bak")); string(bak) != before {
		t.Error("the old text was not kept as .bak")
	}

	if _, err := st.SaveFile(name, "nonsense {{{"); err == nil {
		t.Fatal("an invalid file was saved")
	}
	if got, _ := st.ReadFile(name); got != next {
		t.Error("a refused save changed the file")
	}

	st.RestoreFile(name, old)
	if got, _ := st.ReadFile(name); got != before {
		t.Error("restore did not put the old text back")
	}
}

func TestContentLimits(t *testing.T) {
	st, dir := newStore(t)
	name := handSite(t, st, dir)
	if _, err := st.SaveFile(name, strings.Repeat("#", MaxFileSize+1)); !errors.Is(err, ErrTooBig) {
		t.Errorf("too big: %v", err)
	}
	if _, err := st.SaveFile(name, "a\x00b"); !errors.Is(err, ErrBadContent) {
		t.Errorf("NUL: %v", err)
	}
	if _, err := st.SaveFile(name, "\xff\xfe"); !errors.Is(err, ErrBadContent) {
		t.Errorf("invalid UTF-8: %v", err)
	}
}
