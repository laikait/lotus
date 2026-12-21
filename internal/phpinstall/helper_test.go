package phpinstall

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// helperRig is a manager that is not root, with a request folder, a status folder and fake unit files, and a "root
// helper" that is the real RunHelper over the same folders with a fake package manager.
type helperRig struct {
	t      *testing.T
	m      *LinuxManager // the service side
	root   *LinuxManager // the helper side (what `lotus php-helper` builds)
	reqDir string
	stDir  string

	mu   sync.Mutex
	runs [][]string
}

func newHelperRig(t *testing.T) *helperRig {
	t.Helper()
	dir := t.TempDir()
	r := &helperRig{t: t, reqDir: filepath.Join(dir, "requests"), stDir: filepath.Join(dir, "status")}
	for _, d := range []string{r.reqDir, r.stDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unit := filepath.Join(dir, "lotus-php-install.path")
	if err := os.WriteFile(unit, []byte("[Path]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	which := func(name string) (string, error) {
		if name == "apt-get" {
			return "/usr/bin/apt-get", nil
		}
		return "", os.ErrNotExist
	}
	run := func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		r.mu.Lock()
		r.runs = append(r.runs, append([]string{name}, args...))
		r.mu.Unlock()
		if name == "apt-cache" { // every extension package exists
			return []byte("Candidate: 1.0\n"), nil
		}
		return nil, nil
	}
	r.m = &LinuxManager{anyOS: true, Root: func() bool { return false }, Which: which, Run: run,
		RequestDir: r.reqDir, StatusDir: r.stDir, UnitPaths: []string{unit}, SystemdRunning: func() bool { return true },
		PollEvery: 10 * time.Millisecond, StartWait: 2 * time.Second}
	r.root = &LinuxManager{anyOS: true, Root: func() bool { return true }, Which: which, Run: run}
	return r
}

func (r *helperRig) installs() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out [][]string
	for _, c := range r.runs {
		if c[0] == "apt-get" && len(c) > 1 && c[1] == "install" {
			out = append(out, c)
		}
	}
	return out
}

// serve runs the helper whenever a request file shows up, as the path unit would.
func (r *helperRig) serve(ctx context.Context) {
	go func() {
		for ctx.Err() == nil {
			if names, _ := filepath.Glob(filepath.Join(r.reqDir, "*.req")); len(names) > 0 {
				_ = RunHelper(ctx, r.reqDir, r.stDir, r.root)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func TestHelperInstallsThroughARequest(t *testing.T) {
	r := newHelperRig(t)
	if !r.m.CanInstall() {
		t.Fatal("with the helper set up and systemd running, the service can install")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.serve(ctx)

	var last int
	err := r.m.viaHelper(ctx, "php8.3", func(pct int, msg string) { last = pct })
	if err != nil {
		t.Fatal(err)
	}
	ins := r.installs()
	if len(ins) != 1 {
		t.Fatalf("apt-get install ran %d times: %v", len(ins), r.runs)
	}
	joined := strings.Join(ins[0], " ")
	if !strings.Contains(joined, "php8.3-cgi") || !strings.Contains(joined, "php8.3-mbstring") {
		t.Errorf("wrong packages: %s", joined)
	}
	if left, _ := filepath.Glob(filepath.Join(r.reqDir, "*")); len(left) != 0 {
		t.Errorf("the request folder still has %v", left)
	}
	if last > 79 {
		t.Errorf("progress %d would pass the 80%% that the caller reports itself", last)
	}
}

func TestHelperRefusesWhatIsNotAPHPPrefix(t *testing.T) {
	for _, prefix := range []string{"", "php", "phpmyadmin", "php8.3-cgi", "php8.3 openssh-server", "../etc", "php8.3; id", "PHP8.3", "php8.3\n-y", "bash", "php8.999"} {
		r := newHelperRig(t)
		ctx, cancel := context.WithCancel(context.Background())
		r.serve(ctx)
		err := r.m.viaHelper(ctx, prefix, nil)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%q: want a refusal, got %v", prefix, err)
		}
		if n := len(r.installs()); n != 0 {
			t.Errorf("%q: the package manager ran: %v", prefix, r.runs)
		}
	}
}

func TestHelperDnfPrefixes(t *testing.T) {
	r := newHelperRig(t)
	which := func(name string) (string, error) {
		if name == "dnf" {
			return "/usr/bin/dnf", nil
		}
		return "", os.ErrNotExist
	}
	r.root.Which = which
	for _, c := range []struct {
		prefix string
		ok     bool
	}{{"php", true}, {"php83-php", true}, {"php83", false}, {"php-cli", false}, {"httpd", false}} {
		r.runs = nil
		ctx, cancel := context.WithCancel(context.Background())
		id := "00000000000000" + map[bool]string{true: "01", false: "02"}[c.ok]
		b, _ := json.Marshal(helperRequest{ID: id, Prefix: c.prefix})
		_ = os.WriteFile(filepath.Join(r.reqDir, id+".req"), b, 0o600)
		if err := RunHelper(ctx, r.reqDir, r.stDir, r.root); err != nil {
			t.Fatal(err)
		}
		cancel()
		got := false
		for _, run := range r.runs {
			if run[0] == "dnf" && len(run) > 1 && run[1] == "install" {
				got = true
			}
		}
		if got != c.ok {
			t.Errorf("%q: installed=%v, want %v (%v)", c.prefix, got, c.ok, r.runs)
		}
	}
}

func TestHelperRemovesEveryRequestFileItSees(t *testing.T) {
	r := newHelperRig(t)
	// A link to a file the helper must never read, a name of the wrong shape, a big file, junk, an id that does not
	// match its name, and an unknown field.
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte(`{"id":"1111111111111111","prefix":"php8.3"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(secret, filepath.Join(r.reqDir, "1111111111111111.req")))
	must(os.WriteFile(filepath.Join(r.reqDir, "not-an-id.req"), []byte("x"), 0o600))
	must(os.WriteFile(filepath.Join(r.reqDir, "2222222222222222.req"), []byte(strings.Repeat("a", 10000)), 0o600))
	must(os.WriteFile(filepath.Join(r.reqDir, "3333333333333333.req"), []byte("not json"), 0o600))
	must(os.WriteFile(filepath.Join(r.reqDir, "4444444444444444.req"), []byte(`{"id":"5555555555555555","prefix":"php8.3"}`), 0o600))
	must(os.WriteFile(filepath.Join(r.reqDir, "6666666666666666.req"), []byte(`{"id":"6666666666666666","prefix":"php8.3","extra":"x"}`), 0o600))

	if err := RunHelper(context.Background(), r.reqDir, r.stDir, r.root); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(r.reqDir, "*.req")); len(left) != 0 {
		t.Errorf("request files left behind (they would start the helper again): %v", left)
	}
	if n := len(r.installs()); n != 0 {
		t.Errorf("a bad request ran the package manager: %v", r.runs)
	}
	if b, _ := os.ReadFile(secret); !strings.Contains(string(b), "php8.3") {
		t.Error("the file behind the link was changed")
	}
	// The link target must not have been read as a request: no status for its id says "done".
	if b, err := os.ReadFile(filepath.Join(r.stDir, "1111111111111111.json")); err == nil && strings.Contains(string(b), `"done"`) {
		t.Errorf("a request behind a link was followed: %s", b)
	}
}

func TestHelperIsNotAvailableWithoutItsPieces(t *testing.T) {
	r := newHelperRig(t)
	r.m.SystemdRunning = func() bool { return false }
	if r.m.CanInstall() {
		t.Error("without systemd there is nobody to start the helper")
	}
	r = newHelperRig(t)
	r.m.UnitPaths = []string{filepath.Join(t.TempDir(), "missing.path")}
	if r.m.CanInstall() {
		t.Error("without the path unit installed there is nobody to start the helper")
	}
	r = newHelperRig(t)
	r.m.RequestDir = filepath.Join(t.TempDir(), "nope")
	if r.m.CanInstall() {
		t.Error("without a request folder the service can't ask")
	}
	r = newHelperRig(t)
	if err := os.Chmod(r.reqDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(r.reqDir, 0o700)
	// Windows has no root and its chmod does not stop writes, so the case cannot be made there.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 && r.m.CanInstall() {
		t.Error("a request folder the service can't write to is no help")
	}
}

func TestViaHelperGivesUpWhenNobodyAnswers(t *testing.T) {
	r := newHelperRig(t)
	r.m.StartWait = 100 * time.Millisecond
	err := r.m.viaHelper(context.Background(), "php8.3", nil)
	if err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("want a helper-did-not-start error, got %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(r.reqDir, "*.req")); len(left) != 0 {
		t.Errorf("the unanswered request was left in place: %v", left)
	}
}

func TestHelperReportsAFailure(t *testing.T) {
	r := newHelperRig(t)
	r.root.Run = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		if name == "apt-get" && len(args) > 0 && args[0] == "install" {
			return []byte("E: Unable to locate package php8.3-cgi\n"), os.ErrInvalid
		}
		return []byte("Candidate: 1.0\n"), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.serve(ctx)
	err := r.m.viaHelper(ctx, "php8.3", nil)
	if err == nil || !strings.Contains(err.Error(), "Unable to locate package") {
		t.Fatalf("the package manager's message should reach the panel: %v", err)
	}
}

func TestInstallWithoutHelperNamesTheCommand(t *testing.T) {
	r := newHelperRig(t)
	r.m.SystemdRunning = func() bool { return false }
	_, err := r.m.installPackages(context.Background(), &Release{Version: "8.3.1", Path: "php8.3"}, nil)
	if err == nil || !strings.Contains(err.Error(), "apt-get install -y php8.3-cgi") {
		t.Fatalf("the error should say what to run by hand: %v", err)
	}
}
