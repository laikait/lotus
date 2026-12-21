package phpinstall

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// More PHP versions on Debian and Ubuntu. The distribution carries only the PHP of its own release (Ubuntu 24.04 has
// 8.3, Debian 12 has 8.2). Ondřej Surý's repository carries the others: a PPA on Ubuntu, packages.sury.org on Debian.
// The panel's "add the repository" button does what the repository's own instructions say, as root through the helper
// (helper.go). The repository is fixed in the code: no name or address comes from a request.
//
// The repository is a source of software that root then installs, so the button is explicit and says so. It is refused
// when the repository has no packages for this release (a new Ubuntu is often missing for months): adding it anyway
// would only make `apt update` print errors.

const (
	ondrejPPAName  = "ppa:ondrej/php"
	suryKeyringURL = "https://packages.sury.org/debsuryorg-archive-keyring.deb"
	suryKeyringGPG = "/usr/share/keyrings/debsuryorg-archive-keyring.gpg"
	maxKeyringDeb  = 1 << 20
)

// RepoInfo is what the PHP page shows about the extra repository.
type RepoInfo struct {
	Name      string `json:"name"`      // "Ondřej Surý's PHP repository"
	Distro    string `json:"distro"`    // "Ubuntu 24.04 (noble)"
	Enabled   bool   `json:"enabled"`   // it is in the system's sources already
	Available bool   `json:"available"` // it can be added here: right system, and it has packages for this release
	CanAdd    bool   `json:"can_add"`   // the service is root, or the install helper is set up
	Reason    string `json:"reason,omitempty"`
}

type osInfo struct {
	ID, Version, Codename, Pretty string
}

var codenameRe = regexp.MustCompile(`^[a-z]{3,20}$`)

func (m *LinuxManager) osInfo() osInfo {
	path := m.OSRelease
	if path == "" {
		path = "/etc/os-release"
	}
	f, err := os.Open(path)
	if err != nil {
		return osInfo{}
	}
	defer f.Close()
	kv := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if ok {
			kv[k] = strings.Trim(v, `"'`)
		}
	}
	oi := osInfo{ID: kv["ID"], Version: kv["VERSION_ID"], Codename: kv["VERSION_CODENAME"]}
	if oi.ID == "ubuntu" && kv["UBUNTU_CODENAME"] != "" {
		oi.Codename = kv["UBUNTU_CODENAME"]
	}
	name := strings.ToUpper(oi.ID[:min(1, len(oi.ID))]) + oi.ID[min(1, len(oi.ID)):]
	oi.Pretty = strings.TrimSpace(name + " " + oi.Version)
	if oi.Codename != "" {
		oi.Pretty += " (" + oi.Codename + ")"
	}
	return oi
}

// releaseURL is the file that exists when the repository has packages for this release.
func (oi osInfo) releaseURL() string {
	switch oi.ID {
	case "ubuntu":
		return "https://ppa.launchpadcontent.net/ondrej/php/ubuntu/dists/" + oi.Codename + "/Release"
	case "debian":
		return "https://packages.sury.org/php/dists/" + oi.Codename + "/Release"
	}
	return ""
}

func (m *LinuxManager) aptDir() string {
	if m.AptDir != "" {
		return m.AptDir
	}
	return "/etc/apt"
}

// repoEnabled looks for the repository in the system's apt sources (commented lines do not count).
func (m *LinuxManager) repoEnabled() bool {
	files := []string{filepath.Join(m.aptDir(), "sources.list")}
	if entries, err := os.ReadDir(filepath.Join(m.aptDir(), "sources.list.d")); err == nil {
		for _, e := range entries {
			if n := e.Name(); strings.HasSuffix(n, ".list") || strings.HasSuffix(n, ".sources") {
				files = append(files, filepath.Join(m.aptDir(), "sources.list.d", n))
			}
		}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil || len(b) > 1<<20 {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") {
				continue
			}
			if strings.Contains(line, "ppa.launchpadcontent.net/ondrej/php") || strings.Contains(line, "ppa.launchpad.net/ondrej/php") || strings.Contains(line, "packages.sury.org/php") {
				return true
			}
		}
	}
	return false
}

func (m *LinuxManager) probe(ctx context.Context, url string) (int, error) {
	if m.Probe != nil {
		return m.Probe(ctx, url)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func (m *LinuxManager) fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	if m.Fetch != nil {
		return m.Fetch(ctx, url, limit)
	}
	if !strings.HasPrefix(url, "https://") {
		return nil, errors.New("only https downloads are allowed")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", req.URL.Host, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("the download is larger than expected")
	}
	return b, nil
}

// PHPRepo says whether the extra PHP repository is there, and whether it can be added here.
func (m *LinuxManager) PHPRepo(ctx context.Context) RepoInfo {
	info := RepoInfo{Name: "Ondřej Surý's PHP repository"}
	if !m.Supported() {
		info.Reason = ErrUnsupported.Error()
		return info
	}
	oi := m.osInfo()
	info.Distro = strings.TrimSpace(oi.Pretty)
	if m.manager() != "apt" || (oi.ID != "ubuntu" && oi.ID != "debian") {
		info.Reason = "The button knows Ubuntu and Debian. On this system add a repository with more PHP versions yourself (on Fedora, RHEL and clones that is Remi's repository), then press Refresh."
		return info
	}
	if info.Enabled = m.repoEnabled(); info.Enabled {
		return info
	}
	if !codenameRe.MatchString(oi.Codename) {
		info.Reason = "This system does not say which release it is, so the repository can't be checked."
		return info
	}
	code, err := m.probe(ctx, oi.releaseURL())
	switch {
	case err != nil:
		info.Reason = "The repository could not be reached to check it: " + err.Error()
	case code == http.StatusNotFound:
		info.Reason = "The repository has no packages for " + oi.Pretty + " yet. New releases are often missing for a while: this system offers only the PHP of its own release until it has them."
	case code != http.StatusOK:
		info.Reason = fmt.Sprintf("The repository answered %d when asked about %s.", code, oi.Pretty)
	default:
		info.Available = true
	}
	info.CanAdd = info.Available && (m.isRoot() || m.helperAvailable())
	return info
}

// AddPHPRepo adds the repository: as root itself, or through the install helper.
func (m *LinuxManager) AddPHPRepo(ctx context.Context, progress Progress) error {
	if !m.Supported() {
		return ErrUnsupported
	}
	if !m.busy.TryLock() {
		return ErrBusy
	}
	defer m.busy.Unlock()
	progress.report(2, "Checking the repository")
	info := m.PHPRepo(ctx)
	switch {
	case info.Enabled:
		return errors.New("the repository is added already")
	case !info.Available:
		return errors.New(info.Reason)
	}
	switch {
	case m.isRoot():
		if err := m.addRepoRoot(ctx, progress); err != nil {
			return err
		}
	case m.helperAvailable():
		if err := m.sendRequest(ctx, actionAddRepo, "", "Asking the install helper (root) to add the repository", progress); err != nil {
			return err
		}
	default:
		return errors.New("the LOTUS service does not run as root and the install helper (lotus-php-install.path) is not set up. Run this as root, then press Refresh: sudo add-apt-repository ppa:ondrej/php (Ubuntu; on Debian follow https://packages.sury.org/php/README.txt)")
	}
	progress.report(95, "Repository added")
	return nil
}

// addRepoRoot adds the repository and refreshes the package list. It must run as root (the service, or the helper).
// Ubuntu: the PPA, through add-apt-repository, which fetches the signing key from Launchpad. Debian: the keyring
// package that packages.sury.org publishes, then a deb822 source that is signed by that keyring.
func (m *LinuxManager) addRepoRoot(ctx context.Context, progress Progress) error {
	oi := m.osInfo()
	if m.manager() != "apt" || !codenameRe.MatchString(oi.Codename) {
		return errors.New("this system is not Ubuntu or Debian with apt")
	}
	env := []string{"DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}
	step := func(name string, args ...string) error {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		out, err := m.run(sctx, env, name, args...)
		if err != nil {
			return fmt.Errorf("%s failed: %v: %s", name, err, lastLines(string(out), 4))
		}
		return nil
	}
	progress.report(5, "Checking that the repository has packages for "+oi.Pretty)
	code, err := m.probe(ctx, oi.releaseURL())
	if err != nil {
		return fmt.Errorf("the repository could not be reached: %v", err)
	}
	if code != http.StatusOK {
		return fmt.Errorf("the repository has no packages for %s (it answered %d)", oi.Pretty, code)
	}
	switch oi.ID {
	case "ubuntu":
		if _, err := m.which("add-apt-repository"); err != nil {
			progress.report(10, "Installing software-properties-common (add-apt-repository)")
			_, _ = m.run(ctx, env, "apt-get", "update", "-qq")
			if err := step("apt-get", "install", "-y", "--no-install-recommends", "software-properties-common"); err != nil {
				return err
			}
		}
		progress.report(30, "Adding "+ondrejPPAName)
		if err := step("add-apt-repository", "-y", ondrejPPAName); err != nil {
			return err
		}
	case "debian":
		progress.report(15, "Downloading the repository's signing keyring")
		deb, err := m.fetch(ctx, suryKeyringURL, maxKeyringDeb)
		if err != nil {
			return fmt.Errorf("could not download the keyring: %v", err)
		}
		dir, err := os.MkdirTemp("", "lotus-sury-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		debPath := filepath.Join(dir, "keyring.deb")
		if err := os.WriteFile(debPath, deb, 0o600); err != nil {
			return err
		}
		progress.report(30, "Installing the keyring")
		if err := step("dpkg", "-i", debPath); err != nil {
			return err
		}
		src := "Types: deb\nURIs: https://packages.sury.org/php/\nSuites: " + oi.Codename + "\nComponents: main\nSigned-By: " + suryKeyringGPG + "\n"
		dst := filepath.Join(m.aptDir(), "sources.list.d", "php.sources")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(src), 0o644); err != nil {
			return err
		}
	default:
		return errors.New("this system is not Ubuntu or Debian")
	}
	progress.report(70, "Refreshing the package list")
	if err := step("apt-get", "update"); err != nil {
		return err
	}
	return nil
}
