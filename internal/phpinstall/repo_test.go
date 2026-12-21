package phpinstall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRig is a root manager with a fake system: an os-release file, an apt folder, a probe that answers by URL and a
// recording runner.
type repoRig struct {
	m      *LinuxManager
	apt    string
	status map[string]int // URL -> status the probe returns
	cmds   [][]string
	hasAAR bool // add-apt-repository exists
}

func newRepoRig(t *testing.T, osRelease string) *repoRig {
	t.Helper()
	dir := t.TempDir()
	r := &repoRig{apt: filepath.Join(dir, "apt"), status: map[string]int{}, hasAAR: true}
	if err := os.MkdirAll(filepath.Join(r.apt, "sources.list.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(dir, "os-release")
	if err := os.WriteFile(rel, []byte(osRelease), 0o644); err != nil {
		t.Fatal(err)
	}
	r.m = &LinuxManager{
		anyOS: true, Root: func() bool { return true }, OSRelease: rel, AptDir: r.apt,
		Which: func(name string) (string, error) {
			if name == "apt-get" || (name == "add-apt-repository" && r.hasAAR) {
				return "/usr/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
		Run: func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
			r.cmds = append(r.cmds, append([]string{name}, args...))
			return nil, nil
		},
		Probe: func(ctx context.Context, url string) (int, error) {
			if c, ok := r.status[url]; ok {
				return c, nil
			}
			return 404, nil
		},
		Fetch: func(ctx context.Context, url string, limit int64) ([]byte, error) {
			if url != suryKeyringURL {
				t.Errorf("fetched %s", url)
			}
			return []byte("deb"), nil
		},
	}
	return r
}

const ubuntuNoble = "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\nUBUNTU_CODENAME=noble\n"
const debianBookworm = "ID=debian\nVERSION_ID=\"12\"\nVERSION_CODENAME=bookworm\n"

const nobleRelease = "https://ppa.launchpadcontent.net/ondrej/php/ubuntu/dists/noble/Release"
const bookwormRelease = "https://packages.sury.org/php/dists/bookworm/Release"

func (r *repoRig) ran(prefix ...string) bool {
	for _, c := range r.cmds {
		if len(c) >= len(prefix) && strings.Join(c[:len(prefix)], " ") == strings.Join(prefix, " ") {
			return true
		}
	}
	return false
}

func noProgress(int, string) {}

func TestRepoOfferedWhenTheReleaseHasPackages(t *testing.T) {
	r := newRepoRig(t, ubuntuNoble)
	r.status[nobleRelease] = 200
	info := r.m.PHPRepo(context.Background())
	if !info.Available || !info.CanAdd || info.Enabled || info.Distro != "Ubuntu 24.04 (noble)" {
		t.Errorf("%+v", info)
	}
}

// A new Ubuntu (like 26.10 at the time of writing) has no build in the PPA: nothing is added, and the page says why.
func TestRepoRefusedWhenTheReleaseHasNoPackages(t *testing.T) {
	r := newRepoRig(t, "ID=ubuntu\nVERSION_ID=\"26.10\"\nVERSION_CODENAME=stonking\n")
	info := r.m.PHPRepo(context.Background())
	if info.Available || !strings.Contains(info.Reason, "no packages for Ubuntu 26.10 (stonking)") {
		t.Errorf("%+v", info)
	}
	if err := r.m.AddPHPRepo(context.Background(), noProgress); err == nil {
		t.Error("the repository was added for a release it has no packages for")
	}
	if len(r.cmds) != 0 {
		t.Errorf("commands ran: %v", r.cmds)
	}
}

func TestRepoNotOfferedOnOtherSystems(t *testing.T) {
	r := newRepoRig(t, "ID=fedora\nVERSION_ID=40\n")
	if info := r.m.PHPRepo(context.Background()); info.Available || info.Reason == "" {
		t.Errorf("%+v", info)
	}
	r = newRepoRig(t, "ID=linuxmint\nVERSION_CODENAME=wilma\n")
	if info := r.m.PHPRepo(context.Background()); info.Available {
		t.Errorf("%+v", info)
	}
}

func TestRepoAlreadyThere(t *testing.T) {
	for name, content := range map[string]string{
		"ondrej-ubuntu-php-noble.sources": "Types: deb\nURIs: https://ppa.launchpadcontent.net/ondrej/php/ubuntu/\nSuites: noble\n",
		"php.list":                        "deb https://packages.sury.org/php/ bookworm main\n",
	} {
		r := newRepoRig(t, ubuntuNoble)
		if err := os.WriteFile(filepath.Join(r.apt, "sources.list.d", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if info := r.m.PHPRepo(context.Background()); !info.Enabled || info.Available {
			t.Errorf("%s: %+v", name, info)
		}
		if err := r.m.AddPHPRepo(context.Background(), noProgress); err == nil {
			t.Errorf("%s: added twice", name)
		}
	}
	// A commented line is not the repository.
	r := newRepoRig(t, ubuntuNoble)
	r.status[nobleRelease] = 200
	_ = os.WriteFile(filepath.Join(r.apt, "sources.list.d", "x.list"), []byte("# deb https://ppa.launchpadcontent.net/ondrej/php/ubuntu noble main\n"), 0o644)
	if info := r.m.PHPRepo(context.Background()); info.Enabled {
		t.Errorf("a comment counted: %+v", info)
	}
}

func TestAddRepoOnUbuntu(t *testing.T) {
	r := newRepoRig(t, ubuntuNoble)
	r.status[nobleRelease] = 200
	if err := r.m.AddPHPRepo(context.Background(), noProgress); err != nil {
		t.Fatal(err)
	}
	if !r.ran("add-apt-repository", "-y", "ppa:ondrej/php") || !r.ran("apt-get", "update") {
		t.Errorf("commands: %v", r.cmds)
	}
	if r.ran("apt-get", "install") {
		t.Errorf("installed something when add-apt-repository existed: %v", r.cmds)
	}
}

func TestAddRepoOnUbuntuInstallsAddAptRepositoryFirst(t *testing.T) {
	r := newRepoRig(t, ubuntuNoble)
	r.status[nobleRelease] = 200
	r.hasAAR = false
	if err := r.m.AddPHPRepo(context.Background(), noProgress); err != nil {
		t.Fatal(err)
	}
	if !r.ran("apt-get", "install", "-y", "--no-install-recommends", "software-properties-common") {
		t.Errorf("commands: %v", r.cmds)
	}
}

func TestAddRepoOnDebian(t *testing.T) {
	r := newRepoRig(t, debianBookworm)
	r.status[bookwormRelease] = 200
	if err := r.m.AddPHPRepo(context.Background(), noProgress); err != nil {
		t.Fatal(err)
	}
	if !r.ran("dpkg", "-i") || !r.ran("apt-get", "update") {
		t.Errorf("commands: %v", r.cmds)
	}
	b, err := os.ReadFile(filepath.Join(r.apt, "sources.list.d", "php.sources"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"URIs: https://packages.sury.org/php/", "Suites: bookworm", "Signed-By: " + suryKeyringGPG} {
		if !strings.Contains(string(b), want) {
			t.Errorf("source file lacks %q:\n%s", want, b)
		}
	}
}

func TestAddRepoReportsAFailedStep(t *testing.T) {
	r := newRepoRig(t, ubuntuNoble)
	r.status[nobleRelease] = 200
	r.m.Run = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		if name == "add-apt-repository" {
			return []byte("Cannot reach launchpad\n"), os.ErrInvalid
		}
		return nil, nil
	}
	err := r.m.AddPHPRepo(context.Background(), noProgress)
	if err == nil || !strings.Contains(err.Error(), "Cannot reach launchpad") {
		t.Errorf("error: %v", err)
	}
}

// Through the helper: the service is not root, the request names only the action, and the helper does the work.
func TestAddRepoThroughTheHelper(t *testing.T) {
	r := newHelperRig(t)
	dir := t.TempDir()
	rel := filepath.Join(dir, "os-release")
	_ = os.WriteFile(rel, []byte(ubuntuNoble), 0o644)
	apt := filepath.Join(dir, "apt")
	for _, m := range []*LinuxManager{r.m, r.root} {
		m.OSRelease, m.AptDir = rel, apt
		m.Probe = func(ctx context.Context, url string) (int, error) {
			if url == nobleRelease {
				return 200, nil
			}
			return 404, nil
		}
	}
	oldWhich := r.root.Which
	r.root.Which = func(name string) (string, error) {
		if name == "add-apt-repository" {
			return "/usr/bin/add-apt-repository", nil
		}
		return oldWhich(name)
	}
	r.m.Which = r.root.Which
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.serve(ctx)
	if err := r.m.AddPHPRepo(ctx, noProgress); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	found := false
	for _, c := range r.runs {
		if c[0] == "add-apt-repository" && len(c) == 3 && c[2] == "ppa:ondrej/php" {
			found = true
		}
	}
	if !found {
		t.Errorf("the helper did not add the repository: %v", r.runs)
	}
}

// The request can't carry a repository: an add request with a prefix, an unknown action, and a system without apt are refused.
func TestHelperRefusesOddRepoRequests(t *testing.T) {
	r := newHelperRig(t)
	r.rootSeesARepoReadyUbuntu(t, 200)
	cases := map[string]string{
		"with a prefix":  `{"id":"aaaaaaaaaaaaaaaa","action":"add_php_repo","prefix":"php8.3"}`,
		"unknown action": `{"id":"bbbbbbbbbbbbbbbb","action":"add_repo_from","prefix":"php8.3"}`,
	}
	for name, body := range cases {
		id := gjson(body)
		if err := os.WriteFile(filepath.Join(r.reqDir, id+".req"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RunHelper(context.Background(), r.reqDir, r.stDir, r.root); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(r.stDir, id+".json"))
		if !strings.Contains(string(b), `"failed"`) {
			t.Errorf("%s: %s", name, b)
		}
	}
	for _, c := range r.runs {
		if c[0] == "add-apt-repository" || c[0] == "dpkg" {
			t.Errorf("a refused request ran %v", c)
		}
	}
}

func gjson(body string) string {
	i := strings.Index(body, `"id":"`) + len(`"id":"`)
	return body[i : i+16]
}

// rootSeesARepoReadyUbuntu makes the helper side an Ubuntu where add-apt-repository exists and the repository answers
// with status: whatever stops a bad request must be the helper's own checks, not a missing tool.
func (r *helperRig) rootSeesARepoReadyUbuntu(t *testing.T, status int) {
	t.Helper()
	dir := t.TempDir()
	rel := filepath.Join(dir, "os-release")
	_ = os.WriteFile(rel, []byte(ubuntuNoble), 0o644)
	r.root.OSRelease, r.root.AptDir = rel, filepath.Join(dir, "apt")
	r.root.Probe = func(ctx context.Context, url string) (int, error) { return status, nil }
	old := r.root.Which
	r.root.Which = func(name string) (string, error) {
		if name == "add-apt-repository" {
			return "/usr/bin/add-apt-repository", nil
		}
		return old(name)
	}
}

// The helper checks the repository itself: a service that says it is fine is not believed.
func TestHelperChecksTheRepositoryItself(t *testing.T) {
	r := newHelperRig(t)
	r.rootSeesARepoReadyUbuntu(t, 404)
	body := `{"id":"cccccccccccccccc","action":"add_php_repo"}`
	_ = os.WriteFile(filepath.Join(r.reqDir, "cccccccccccccccc.req"), []byte(body), 0o600)
	if err := RunHelper(context.Background(), r.reqDir, r.stDir, r.root); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(r.stDir, "cccccccccccccccc.json"))
	if !strings.Contains(string(b), `"failed"`) {
		t.Errorf("status: %s", b)
	}
	for _, c := range r.runs {
		if c[0] == "add-apt-repository" {
			t.Errorf("ran %v", c)
		}
	}
}
