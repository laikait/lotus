package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/control"
)

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// editorEnv is a siteEnv with a hand-written site file, the kind the editor is for. name is its editor name.
func editorEnv(t *testing.T) (e *env, name string, cookie *http.Cookie, csrf string) {
	t.Helper()
	e, dir, cookie, csrf := siteEnv(t)
	if err := os.MkdirAll(e.srv.opts.Sites.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	web := filepath.ToSlash(filepath.Join(dir, "web"))
	text := "site \"hand.test\" {\n    root \"" + web + "\"\n    tls off\n}\n"
	if err := os.WriteFile(e.srv.opts.Sites.File("hand"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return e, "sites.d/hand.conf", cookie, csrf
}

func TestTheEditorReadsAndSavesFiles(t *testing.T) {
	e, name, cookie, csrf := editorEnv(t)

	rec := e.do("GET", "/v1/config/files", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"`+name+`"`) {
		t.Fatalf("files: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "main.conf") {
		t.Errorf("the list shows main.conf: %s", rec.Body)
	}
	rec = e.do("GET", "/v1/config/file?name="+name, "", "", cookie)
	var got struct{ Content string }
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != 200 || !strings.Contains(got.Content, `site "hand.test"`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}

	next := got.Content + "\n# a comment\n"
	if rec = e.do("POST", "/v1/config/validate", `{"name":"`+name+`","content":`+jsonString(next)+`}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
	if e.backend.reloads != 0 {
		t.Error("validating reloaded the server")
	}
	if on, _ := e.srv.opts.Sites.ReadFile(name); on != got.Content {
		t.Error("validating changed the file")
	}

	if rec = e.do("PUT", "/v1/config/file", `{"name":"`+name+`","content":`+jsonString(next)+`}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if on, _ := e.srv.opts.Sites.ReadFile(name); on != next || e.backend.reloads != 1 {
		t.Errorf("after save: reloads=%d", e.backend.reloads)
	}
}

func TestAnInvalidFileIsRefusedWithItsProblems(t *testing.T) {
	e, name, cookie, csrf := editorEnv(t)
	before, _ := e.srv.opts.Sites.ReadFile(name)

	for _, path := range []struct{ method, url string }{{"POST", "/v1/config/validate"}, {"PUT", "/v1/config/file"}} {
		rec := e.do(path.method, path.url, `{"name":"`+name+`","content":"this is not valid\n"}`, csrf, cookie)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"diagnostics"`) || !strings.Contains(rec.Body.String(), "would not be valid") {
			t.Errorf("%s: %d %s", path.url, rec.Code, rec.Body)
		}
	}
	if on, _ := e.srv.opts.Sites.ReadFile(name); on != before {
		t.Error("an invalid file changed the file")
	}
	if e.backend.reloads != 0 {
		t.Error("an invalid file was loaded")
	}
}

func TestARefusedReloadUndoesAnEdit(t *testing.T) {
	e, name, cookie, csrf := editorEnv(t)
	before, _ := e.srv.opts.Sites.ReadFile(name)
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "cannot bind", nil)

	rec := e.do("PUT", "/v1/config/file", `{"name":"`+name+`","content":`+jsonString(before+"\n# x\n")+`}`, csrf, cookie)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "undone") {
		t.Errorf("save: %d %s", rec.Code, rec.Body)
	}
	if on, _ := e.srv.opts.Sites.ReadFile(name); on != before {
		t.Error("the edit stayed after the server refused it")
	}
}

// main.conf and the managed server file are not for the raw editor: the Settings, Listeners, PHP and Server pages
// change what they hold. The API answers "not found" for them, as for any other name that is not an editor file.
func TestTheEditorDoesNotRevealTheMainFileOrTheServerFile(t *testing.T) {
	e, _, cookie, csrf := editorEnv(t)
	if rec := e.do("PUT", "/v1/listeners/web", `{"address":"127.0.0.1:9000"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("a listener (to make the server file): %d %s", rec.Code, rec.Body)
	}
	mainPath := filepath.Join(filepath.Dir(e.srv.opts.Sites.Dir()), "main.conf")
	before, _ := os.ReadFile(mainPath)
	for _, name := range []string{"main.conf", "MAIN.CONF", "sites.d/00-lotus-server.conf", "sites.d/00-LOTUS-SERVER.conf"} {
		for _, c := range [][3]string{
			{"GET", "/v1/config/file?name=" + name, ""},
			{"POST", "/v1/config/validate", `{"name":"` + name + `","content":"x"}`},
			{"PUT", "/v1/config/file", `{"name":"` + name + `","content":"x"}`},
			{"GET", "/v1/config/history?name=" + name, ""},
		} {
			if rec := e.do(c[0], c[1], c[2], csrf, cookie); rec.Code != 404 {
				t.Errorf("%s %s: %d %s", c[0], c[1], rec.Code, rec.Body)
			}
		}
	}
	if after, _ := os.ReadFile(mainPath); string(after) != string(before) {
		t.Error("main.conf changed")
	}
	if rec := e.do("GET", "/v1/config/files", "", "", cookie); strings.Contains(rec.Body.String(), "main.conf") || strings.Contains(rec.Body.String(), "00-lotus-server") {
		t.Errorf("the list shows them: %s", rec.Body)
	}
}

func TestTheEditorOnlyOpensItsOwnFilesAndOnlyForAdmins(t *testing.T) {
	e, name, cookie, csrf := editorEnv(t)
	dir := filepath.Dir(e.srv.opts.Sites.Dir())
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("x"), 0o600)
	for _, bad := range []string{"../secret.txt", "secret.txt", "sites.d/../main.conf", "/etc/passwd"} {
		if rec := e.do("GET", "/v1/config/file?name="+bad, "", "", cookie); rec.Code != 404 {
			t.Errorf("read %q: %d", bad, rec.Code)
		}
		if rec := e.do("PUT", "/v1/config/file", `{"name":`+jsonString(bad)+`,"content":"x"}`, csrf, cookie); rec.Code != 404 {
			t.Errorf("save %q: %d", bad, rec.Code)
		}
	}
	if rec := e.do("PUT", "/v1/config/file", `{"name":"`+name+`","content":"a\u0000b"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("NUL: %d", rec.Code)
	}

	vcookie, vcsrf := e.signIn("vic", "another long secret")
	for _, c := range [][3]string{
		{"GET", "/v1/config/files", ""}, {"GET", "/v1/config/file?name=" + name, ""},
		{"POST", "/v1/config/validate", `{"name":"` + name + `","content":"x"}`}, {"PUT", "/v1/config/file", `{"name":"` + name + `","content":"x"}`},
		{"GET", "/v1/logs", ""},
	} {
		if rec := e.do(c[0], c[1], c[2], vcsrf, vcookie); rec.Code != 403 {
			t.Errorf("viewer %s %s: %d", c[0], c[1], rec.Code)
		}
	}
}

func TestLogsAreShownByIDWithAFilter(t *testing.T) {
	e := newEnv(t)
	cookie, _ := e.signIn("ada", "correct horse battery")
	logFile := filepath.Join(t.TempDir(), "access.log")
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&b, "line %d GET /page%d\n", i, i)
	}
	if err := os.WriteFile(logFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.opts.Logs = func() []LogSource {
		return []LogSource{{ID: "site.a.test.access", Name: "a.test access log", Path: logFile}}
	}

	rec := e.do("GET", "/v1/logs", "", "", cookie)
	if !strings.Contains(rec.Body.String(), "site.a.test.access") || strings.Contains(rec.Body.String(), logFile) {
		t.Errorf("list (the path must not be sent): %s", rec.Body)
	}

	var out struct{ Lines []string }
	rec = e.do("GET", "/v1/logs/site.a.test.access?lines=5", "", "", cookie)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Lines) != 5 || out.Lines[4] != "line 50 GET /page50" {
		t.Errorf("tail: %v", out.Lines)
	}
	rec = e.do("GET", "/v1/logs/site.a.test.access?filter=PAGE4", "", "", cookie)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Lines) != 11 { // page4, page40 ... page49
		t.Errorf("filter: %d lines %v", len(out.Lines), out.Lines)
	}

	// An id that is not in the list, or a path, is not found: the page never names a file.
	for _, id := range []string{"nope", "..%2Fmain.conf", "C%3A%5Cwindows%5Cwin.ini"} {
		if rec = e.do("GET", "/v1/logs/"+id, "", "", cookie); rec.Code != 404 {
			t.Errorf("log %q: %d", id, rec.Code)
		}
	}
}

func TestTailFileOfALargeFileReadsOnlyTheEnd(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.log")
	var b strings.Builder
	for i := 0; i < 40000; i++ {
		fmt.Fprintf(&b, "entry number %06d with some padding to make the line longer\n", i)
	}
	_ = os.WriteFile(p, []byte(b.String()), 0o644)
	lines, size, err := tailFile(p, 3, "")
	if err != nil || size != int64(b.Len()) || len(lines) != 3 || !strings.Contains(lines[2], "039999") {
		t.Fatalf("tail: %v %d %v", err, size, lines)
	}
	if long, _, _ := tailFile(p, 5, ""); len(long) != 5 || strings.HasPrefix(long[0], "ntry") {
		t.Errorf("a cut line was returned: %q", long)
	}
}
