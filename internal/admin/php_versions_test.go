package admin

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/phpinstall"
)

type fakeInstaller struct {
	mu        sync.Mutex
	home      string
	supported bool
	runtime   error
	installed map[string]bool
	gate      chan struct{} // when set, Install waits on it
	failWith  error
	ini       map[string]string
	ext       map[string]bool
	removed   []string
	ionFile   bool
	ionOn     bool
}

func newFake(home string) *fakeInstaller {
	return &fakeInstaller{home: home, supported: true, installed: map[string]bool{}, ini: map[string]string{"memory_limit": "128M"}, ext: map[string]bool{"curl": true, "mbstring": false}}
}

func (f *fakeInstaller) Supported() bool          { return f.supported }
func (f *fakeInstaller) Kind() string             { return "zip" }
func (f *fakeInstaller) CanInstall() bool         { return true }
func (f *fakeInstaller) ExtensionsEditable() bool { return true }
func (f *fakeInstaller) CheckRuntime() error      { return f.runtime }
func (f *fakeInstaller) Releases(context.Context) ([]phpinstall.Release, error) {
	return []phpinstall.Release{{Branch: "8.4", Version: "8.4.28", Size: 40 << 20}, {Branch: "8.3", Version: "8.3.99", Size: 35 << 20}}, nil
}
func (f *fakeInstaller) inst(v string) phpinstall.Installed {
	dir := filepath.Join(f.home, v)
	return phpinstall.Installed{Version: v, Dir: dir, Exe: filepath.Join(dir, "php-cgi.exe"), Ini: filepath.Join(dir, "php.ini")}
}
func (f *fakeInstaller) List() ([]phpinstall.Installed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []phpinstall.Installed{}
	for v := range f.installed {
		out = append(out, f.inst(v))
	}
	return out, nil
}
func (f *fakeInstaller) Get(v string) (phpinstall.Installed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.installed[v] {
		return phpinstall.Installed{}, phpinstall.ErrNotInstalled
	}
	return f.inst(v), nil
}
func (f *fakeInstaller) Install(ctx context.Context, v string, p phpinstall.Progress) error {
	p(10, "Downloading")
	if f.gate != nil {
		<-f.gate
	}
	if f.failWith != nil {
		return f.failWith
	}
	f.mu.Lock()
	f.installed[v] = true
	f.mu.Unlock()
	return nil
}
func (f *fakeInstaller) Remove(v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.installed, v)
	f.removed = append(f.removed, v)
	return nil
}
func (f *fakeInstaller) IniState(v string) (phpinstall.IniState, error) {
	return phpinstall.IniState{Settings: f.ini, Enabled: []string{"curl"}, Available: []string{"curl", "mbstring"}}, nil
}
func (f *fakeInstaller) ApplyIni(v string, s map[string]string, e map[string]bool) error {
	for k, val := range s {
		if strings.Contains(val, "\n") {
			return &phpinstall.ValueError{Msg: "bad value"}
		}
		f.ini[k] = val
	}
	for k, on := range e {
		f.ext[k] = on
	}
	return nil
}

func TestPHPVersionsInstallPoolAndRemove(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	fake := newFake(filepath.Join(dir, "php"))
	e.srv.opts.PHPInstall = fake
	restarted := []string{}
	e.srv.opts.PHPRestart = func(n string) bool { restarted = append(restarted, n); return true }

	rec := e.do("GET", "/v1/php-versions", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"supported":true`) || !strings.Contains(rec.Body.String(), `"version":"8.3.99"`) || !strings.Contains(rec.Body.String(), `"installed":[]`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	// Install: 202 with a job; the job is polled until it is done.
	fake.gate = make(chan struct{})
	rec = e.do("POST", "/v1/php-versions", `{"version":"8.3.99"}`, csrf, cookie)
	if rec.Code != 202 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	id := between(rec.Body.String(), `"job":"`, `"`)
	if rec = e.do("POST", "/v1/php-versions", `{"version":"8.4.28"}`, csrf, cookie); rec.Code != 409 {
		t.Errorf("a second install while one runs: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("GET", "/v1/php-jobs/"+id, "", "", cookie); !strings.Contains(rec.Body.String(), `"state":"running"`) {
		t.Errorf("job: %s", rec.Body)
	}
	close(fake.gate)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = e.do("GET", "/v1/php-jobs/"+id, "", "", cookie)
		if strings.Contains(rec.Body.String(), `"state":"done"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job never finished: %s", rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec = e.do("GET", "/v1/php-jobs/nope", "", "", cookie); rec.Code != 404 {
		t.Errorf("unknown job: %d", rec.Code)
	}

	// Make a pool for it; the site form then labels it by version.
	rec = e.do("POST", "/v1/php-versions/8.3.99/pool", `{}`, csrf, cookie)
	if rec.Code != 200 {
		t.Fatalf("pool: %d %s", rec.Code, rec.Body)
	}
	rec = e.do("GET", "/v1/php-versions", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"pools":["php83"]`) {
		t.Errorf("the version should list its pool: %s", rec.Body)
	}
	if rec = e.do("GET", "/v1/site-files", "", "", cookie); !strings.Contains(rec.Body.String(), `"php_labels":{"php83":"PHP 8.3.99 (php83)"}`) {
		t.Errorf("labels: %s", rec.Body)
	}
	if rec = e.do("POST", "/v1/php-versions/8.3.99/pool", `{"name":"php83"}`, csrf, cookie); rec.Code != 409 {
		t.Errorf("duplicate pool name: %d", rec.Code)
	}
	if rec = e.do("POST", "/v1/php-versions/8.3.99/pool", `{}`, csrf, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("second pool gets a new name: %d %s", rec.Code, rec.Body)
	}

	// Settings: read, change, and the pools that use the version are restarted.
	if rec = e.do("GET", "/v1/php-versions/8.3.99/ini", "", "", cookie); !strings.Contains(rec.Body.String(), `"memory_limit":"128M"`) || !strings.Contains(rec.Body.String(), `"setting_info"`) {
		t.Errorf("ini: %s", rec.Body)
	}
	rec = e.do("PUT", "/v1/php-versions/8.3.99/ini", `{"settings":{"memory_limit":"512M"},"extensions":{"mbstring":true}}`, csrf, cookie)
	if rec.Code != 200 || fake.ini["memory_limit"] != "512M" || !fake.ext["mbstring"] || len(restarted) == 0 {
		t.Errorf("ini save: %d %s restarted=%v", rec.Code, rec.Body, restarted)
	}
	if rec = e.do("PUT", "/v1/php-versions/8.3.99/ini", `{"settings":{"memory_limit":"1\n2"}}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("bad value: %d", rec.Code)
	}
	if rec = e.do("PUT", "/v1/php-versions/9.9.9/ini", `{}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("unknown version: %d", rec.Code)
	}

	// Remove: refused while a pool uses it, allowed after the pools are deleted.
	if rec = e.do("DELETE", "/v1/php-versions/8.3.99", "", csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "php83") {
		t.Errorf("remove in use: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"php83", "php83-99"} {
		if rec = e.do("DELETE", "/v1/php-pools/"+p, "", csrf, cookie); rec.Code != 200 {
			t.Fatalf("delete pool %s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec = e.do("DELETE", "/v1/php-versions/8.3.99", "", csrf, cookie); rec.Code != 200 || len(fake.removed) != 1 {
		t.Errorf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("DELETE", "/v1/php-versions/8.3.99", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("remove twice: %d", rec.Code)
	}
}

func TestPHPInstallRefusals(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	fake := newFake(filepath.Join(dir, "php"))
	e.srv.opts.PHPInstall = fake

	for _, bad := range []string{`{"version":"../8.3.99"}`, `{"version":"latest"}`, `{"version":""}`, `{"version":"8.3.99","extra":1}`} {
		if rec := e.do("POST", "/v1/php-versions", bad, csrf, cookie); rec.Code != 422 && rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	// A missing runtime is said before anything starts, and the page can show the message.
	fake.runtime = &phpinstall.RuntimeError{Missing: "vcruntime140.dll"}
	if rec := e.do("POST", "/v1/php-versions", `{"version":"8.3.99"}`, csrf, cookie); rec.Code != 422 || !strings.Contains(rec.Body.String(), "Visual C++") {
		t.Errorf("runtime missing: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/php-versions", "", "", cookie); !strings.Contains(rec.Body.String(), `"runtime_ok":false`) || !strings.Contains(rec.Body.String(), "vc_redist.x64.exe") {
		t.Errorf("list with a missing runtime: %s", rec.Body)
	}
	fake.runtime = nil
	// A failed install shows its reason.
	fake.failWith = errors.New("the downloaded file does not match the checksum")
	rec := e.do("POST", "/v1/php-versions", `{"version":"8.3.99"}`, csrf, cookie)
	id := between(rec.Body.String(), `"job":"`, `"`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = e.do("GET", "/v1/php-jobs/"+id, "", "", cookie)
		if strings.Contains(rec.Body.String(), `"state":"failed"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never failed: %s", rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(rec.Body.String(), "checksum") {
		t.Errorf("reason lost: %s", rec.Body)
	}
	// Not Windows: nothing to install.
	fake.supported = false
	if rec := e.do("GET", "/v1/php-versions", "", "", cookie); !strings.Contains(rec.Body.String(), `"supported":false`) {
		t.Errorf("unsupported: %s", rec.Body)
	}
	if rec := e.do("POST", "/v1/php-versions", `{"version":"8.3.99"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("install when unsupported: %d", rec.Code)
	}
	// Viewers can look, not change.
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec := e.do("GET", "/v1/php-versions", "", "", vcookie); rec.Code != 200 {
		t.Errorf("viewer list: %d", rec.Code)
	}
	for _, c := range [][3]string{{"POST", "/v1/php-versions", `{"version":"8.3.99"}`}, {"DELETE", "/v1/php-versions/8.3.99", ""}, {"PUT", "/v1/php-versions/8.3.99/ini", `{}`}, {"POST", "/v1/php-versions/8.3.99/pool", `{}`}} {
		if rec := e.do(c[0], c[1], c[2], vcsrf, vcookie); rec.Code != 403 {
			t.Errorf("viewer %s %s: %d", c[0], c[1], rec.Code)
		}
	}
}

func TestDefaultPoolNames(t *testing.T) {
	if got := defaultPoolName("8.3.37", map[string]bool{}); got != "php83" {
		t.Errorf("got %q", got)
	}
	if got := defaultPoolName("8.3.37", map[string]bool{"php83": true}); got != "php83-37" {
		t.Errorf("got %q", got)
	}
}

func (f *fakeInstaller) IonCube(v string) (phpinstall.IonCubeState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return phpinstall.IonCubeState{Available: true, Downloaded: f.ionFile, Enabled: f.ionOn}, nil
}
func (f *fakeInstaller) InstallIonCube(ctx context.Context, v string, p phpinstall.Progress) error {
	p(30, "Downloading")
	if f.failWith != nil {
		return f.failWith
	}
	f.mu.Lock()
	f.ionFile, f.ionOn = true, true
	f.mu.Unlock()
	return nil
}
func (f *fakeInstaller) SetIonCube(v string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if on && !f.ionFile {
		return errors.New("the ionCube Loader is not downloaded yet")
	}
	f.ionOn = on
	return nil
}

func TestIonCubeThroughTheAPI(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	fake := newFake(filepath.Join(dir, "php"))
	fake.installed["8.3.99"] = true
	e.srv.opts.PHPInstall = fake
	restarted := []string{}
	e.srv.opts.PHPRestart = func(n string) bool { restarted = append(restarted, n); return true }
	e.do("POST", "/v1/php-versions/8.3.99/pool", `{}`, csrf, cookie)

	if rec := e.do("GET", "/v1/php-versions/8.3.99/ioncube", "", "", cookie); !strings.Contains(rec.Body.String(), `"available":true`) || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("state: %s", rec.Body)
	}
	// Turning it on before the download is refused with the reason.
	if rec := e.do("POST", "/v1/php-versions/8.3.99/ioncube", `{"action":"enable"}`, csrf, cookie); rec.Code != 422 || !strings.Contains(rec.Body.String(), "not downloaded") {
		t.Errorf("enable first: %d %s", rec.Code, rec.Body)
	}
	// Install is a job, like a PHP install, and restarts the pools that use the version.
	rec := e.do("POST", "/v1/php-versions/8.3.99/ioncube", `{"action":"install"}`, csrf, cookie)
	if rec.Code != 202 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	id := between(rec.Body.String(), `"job":"`, `"`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = e.do("GET", "/v1/php-jobs/"+id, "", "", cookie)
		if strings.Contains(rec.Body.String(), `"state":"done"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never finished: %s", rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(rec.Body.String(), "Installing the ionCube Loader for PHP 8.3.99") || len(restarted) != 1 {
		t.Errorf("job: %s restarted=%v", rec.Body, restarted)
	}
	if rec = e.do("GET", "/v1/php-versions/8.3.99/ioncube", "", "", cookie); !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Errorf("state after: %s", rec.Body)
	}
	if rec = e.do("POST", "/v1/php-versions/8.3.99/ioncube", `{"action":"disable"}`, csrf, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "php83") {
		t.Errorf("disable: %d %s", rec.Code, rec.Body)
	}
	if rec = e.do("POST", "/v1/php-versions/8.3.99/ioncube", `{"action":"explode"}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("bad action: %d", rec.Code)
	}
	if rec = e.do("POST", "/v1/php-versions/9.9.9/ioncube", `{"action":"install"}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("unknown version: %d", rec.Code)
	}
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	if rec = e.do("GET", "/v1/php-versions/8.3.99/ioncube", "", "", vcookie); rec.Code != 200 {
		t.Errorf("viewer read: %d", rec.Code)
	}
	if rec = e.do("POST", "/v1/php-versions/8.3.99/ioncube", `{"action":"enable"}`, vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer change: %d", rec.Code)
	}
}

// fakeDetector is a fakeInstaller that also finds a PHP on the computer.
type fakeDetector struct {
	*fakeInstaller
	found []phpinstall.Detected
	used  []string
}

func (f *fakeDetector) Detected(context.Context) ([]phpinstall.Detected, error) { return f.found, nil }
func (f *fakeDetector) Use(_ context.Context, token string, p phpinstall.Progress) error {
	p(50, "Making a php.ini of its own")
	for _, d := range f.found {
		if d.Token == token {
			f.mu.Lock()
			f.installed[d.Version] = true
			f.used = append(f.used, token)
			f.mu.Unlock()
			return nil
		}
	}
	return phpinstall.ErrNotDetected
}

func TestAPHPAlreadyOnTheComputerIsListedAndUsedByToken(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	det := &fakeDetector{fakeInstaller: newFake(filepath.Join(dir, "php")), found: []phpinstall.Detected{
		{Token: "0123456789abcdef", Version: "8.2.12", Exe: `C:\xampp\php\php-cgi.exe`, Dir: `C:\xampp\php`, Source: "XAMPP", Writable: true},
	}}
	e.srv.opts.PHPInstall = det

	rec := e.do("GET", "/v1/php-versions", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"detected":[{"token":"0123456789abcdef","version":"8.2.12"`) || !strings.Contains(rec.Body.String(), `"writable":true`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	// Only a token from the list is accepted: a path, a short or odd token, a viewer and a missing CSRF token are not.
	for name, body := range map[string]string{
		"a path":         `{"token":"C:/xampp/php/php-cgi.exe"}`,
		"a short token":  `{"token":"abc"}`,
		"upper case":     `{"token":"0123456789ABCDEF"}`,
		"no token":       `{}`,
		"another number": `{"token":"ffffffffffffffff"}`,
	} {
		rec := e.do("POST", "/v1/php-versions/use", body, csrf, cookie)
		if name == "another number" {
			// A well-formed token that is not in the list starts a job that fails with "not found any more".
			if rec.Code != 202 {
				t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(det.used) != 0 {
		t.Fatalf("something was used by a bad request: %v", det.used)
	}
	waitJobs(t, e, cookie)

	if rec := e.do("POST", "/v1/php-versions/use", `{"token":"0123456789abcdef"}`, "", cookie); rec.Code == 202 {
		t.Errorf("accepted without a CSRF token: %d", rec.Code)
	}
	for i := 0; i < 200; i++ { // the job of the unknown token may still be running: one install at a time
		if rec = e.do("POST", "/v1/php-versions/use", `{"token":"0123456789abcdef"}`, csrf, cookie); rec.Code != 409 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec.Code != 202 {
		t.Fatalf("use: %d %s", rec.Code, rec.Body)
	}
	// Jobs run in the background; the fake clock gives them all one start time, so the page's "latest job" can't tell
	// them apart. Wait for what the job does instead.
	deadline := time.Now().Add(5 * time.Second)
	for {
		det.mu.Lock()
		n := len(det.used)
		det.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the PHP was never used: %d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec := e.do("GET", "/v1/php-versions", "", "", cookie); !strings.Contains(rec.Body.String(), `"installed":[{"version":"8.2.12"`) {
		t.Errorf("after use: %s", rec.Body)
	}
}

func TestUseIsNotOfferedWhereThereIsNothingToFind(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	e.srv.opts.PHPInstall = newFake(filepath.Join(dir, "php")) // no PHPDetector
	if rec := e.do("POST", "/v1/php-versions/use", `{"token":"0123456789abcdef"}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/php-versions", "", "", cookie); !strings.Contains(rec.Body.String(), `"detected":[]`) {
		t.Errorf("list: %s", rec.Body)
	}
}

// waitJobs waits until no PHP job is running (the page polls one job; a test waits for all).
func waitJobs(t *testing.T, e *env, cookie *http.Cookie) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := e.do("GET", "/v1/php-versions", "", "", cookie)
		if !strings.Contains(rec.Body.String(), `"state":"running"`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a job never finished: %s", rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type fakeRepo struct {
	*fakeInstaller
	info  phpinstall.RepoInfo
	added int
}

func (f *fakeRepo) PHPRepo(context.Context) phpinstall.RepoInfo { return f.info }
func (f *fakeRepo) AddPHPRepo(_ context.Context, p phpinstall.Progress) error {
	p(50, "adding")
	f.mu.Lock()
	f.added++
	f.mu.Unlock()
	return nil
}

func TestPHPRepoThroughTheAPI(t *testing.T) {
	e, dir, cookie, csrf := siteEnv(t)
	fake := &fakeRepo{fakeInstaller: newFake(filepath.Join(dir, "php")), info: phpinstall.RepoInfo{Name: "x", Distro: "Ubuntu 24.04 (noble)", Available: true, CanAdd: true}}
	e.srv.opts.PHPInstall = fake

	if rec := e.do("GET", "/v1/php-repo", "", "", cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"available":true`) {
		t.Errorf("get: %d %s", rec.Code, rec.Body)
	}
	// Changing the server needs the admin role and the CSRF token, like every other change.
	if rec := e.do("POST", "/v1/php-repo", `{}`, "", cookie); rec.Code == 202 {
		t.Errorf("added without a CSRF token: %d", rec.Code)
	}
	rec := e.do("POST", "/v1/php-repo", `{}`, csrf, cookie)
	if rec.Code != 202 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	waitJobs(t, e, cookie)
	if fake.added != 1 {
		t.Errorf("added %d times", fake.added)
	}
	// An installer without the capability (Windows) says so, and nothing runs.
	e.srv.opts.PHPInstall = newFake(filepath.Join(dir, "php"))
	if rec := e.do("POST", "/v1/php-repo", `{}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("no repo on this installer: %d", rec.Code)
	}
}
