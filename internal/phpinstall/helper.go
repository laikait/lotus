package phpinstall

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The root helper. The LOTUS service runs as an ordinary account (hardened: no new privileges, read-only system), so it
// cannot run apt-get. When somebody presses Install on the PHP page it writes a small request file instead; a systemd
// path unit (lotus-php-install.path) notices the file and starts lotus-php-install.service, which runs `lotus
// php-helper` as root. The helper checks the request, installs the packages and reports progress in a file that only
// root can write. Nothing the service sends is run as a command: the request holds one package prefix, which must have
// the exact shape of a PHP version (php8.3 for apt, php or php83-php for dnf), and the helper builds the package list
// itself from the prefix and a fixed list of extensions.
//
// Limits (docs/architecture/packaging.md): anything that runs as the service account, PHP scripts included, can write
// a request, so it can make root install the PHP packages of the distribution (not other packages, not a chosen
// version string, not a chosen repository). One more action exists, add_php_repo: it adds Ondřej Surý's PHP
// repository (repo.go), which is fixed in the code, so a request can't name another one.
const (
	// DefaultRequestDir is where the service writes requests (owned by the service account).
	DefaultRequestDir = "/var/lib/lotus/php-requests"
	// DefaultStatusDir is where the helper writes progress (owned by root; the service only reads it).
	DefaultStatusDir = "/run/lotus-php-install"

	maxRequestSize = 4096
	maxPerRun      = 8
)

var (
	requestNameRe = regexp.MustCompile(`^[a-f0-9]{16}\.req$`)
	requestIDRe   = regexp.MustCompile(`^[a-f0-9]{16}$`)
	aptPrefixRe   = regexp.MustCompile(`^php[0-9]{1,2}\.[0-9]{1,2}$`)
	dnfPrefixRe   = regexp.MustCompile(`^(php[0-9]{1,3}-)?php$`)
)

// What a request asks for. Empty means actionInstall.
const (
	actionInstall = "install"
	actionAddRepo = "add_php_repo"
)

type helperRequest struct {
	ID     string `json:"id"`
	Action string `json:"action,omitempty"`
	Prefix string `json:"prefix,omitempty"`
}

type helperStatus struct {
	State   string `json:"state"` // running, done or failed
	Percent int    `json:"percent"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *LinuxManager) requestDir() string {
	if m.RequestDir != "" {
		return m.RequestDir
	}
	return DefaultRequestDir
}

func (m *LinuxManager) statusDir() string {
	if m.StatusDir != "" {
		return m.StatusDir
	}
	return DefaultStatusDir
}

func (m *LinuxManager) systemdRunning() bool {
	if m.SystemdRunning != nil {
		return m.SystemdRunning()
	}
	st, err := os.Stat("/run/systemd/system")
	return err == nil && st.IsDir()
}

func (m *LinuxManager) unitInstalled() bool {
	paths := m.UnitPaths
	if paths == nil {
		paths = []string{"/usr/lib/systemd/system/lotus-php-install.path", "/etc/systemd/system/lotus-php-install.path", "/lib/systemd/system/lotus-php-install.path"}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// helperAvailable says whether a request can be made: systemd runs, the path unit is installed, and the request folder
// is one this process can write to.
func (m *LinuxManager) helperAvailable() bool {
	if !m.Supported() || !m.systemdRunning() || !m.unitInstalled() {
		return false
	}
	f, err := os.CreateTemp(m.requestDir(), ".probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	_ = os.Remove(name)
	return true
}

func randomID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// viaHelper writes a request and follows the helper's status file until it ends.
func (m *LinuxManager) viaHelper(ctx context.Context, prefix string, progress Progress) error {
	return m.sendRequest(ctx, actionInstall, prefix, "Asking the install helper (root) to install "+prefix, progress)
}

// sendRequest writes one request for the helper and follows its status until it ends.
func (m *LinuxManager) sendRequest(ctx context.Context, action, prefix, firstMessage string, progress Progress) error {
	id, err := randomID()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(helperRequest{ID: id, Action: action, Prefix: prefix})
	dir := m.requestDir()
	tmp := filepath.Join(dir, "."+id+".tmp")
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("can't write the install request: %v", err)
	}
	req := filepath.Join(dir, id+".req")
	if err := os.Rename(tmp, req); err != nil { // complete before the path unit sees it
		_ = os.Remove(tmp)
		return fmt.Errorf("can't write the install request: %v", err)
	}
	progress.report(3, firstMessage)

	poll := m.PollEvery
	if poll <= 0 {
		poll = time.Second
	}
	startWait := m.StartWait
	if startWait <= 0 {
		startWait = 90 * time.Second
	}
	statusFile := filepath.Join(m.statusDir(), id+".json")
	began := time.Now()
	deadline := began.Add(30 * time.Minute)
	seen := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
		b, err := os.ReadFile(statusFile)
		if err == nil {
			var st helperStatus
			if json.Unmarshal(b, &st) == nil {
				seen = true
				switch st.State {
				case "done":
					return nil
				case "failed":
					if st.Error == "" {
						st.Error = "the install helper failed"
					}
					return errors.New(st.Error)
				default:
					if st.Percent > 79 {
						st.Percent = 79
					}
					progress.report(st.Percent, st.Message)
				}
			}
		}
		if !seen && time.Since(began) > startWait {
			_ = os.Remove(req)
			return errors.New("the install helper did not start: is lotus-php-install.path active? (systemctl status lotus-php-install.path)")
		}
		if time.Now().After(deadline) {
			return errors.New("the install helper took too long")
		}
	}
}

// RunHelper is the root side: it handles every request in reqDir (the defaults when empty) and returns. Run it as
// root (`lotus php-helper`, started by lotus-php-install.service). Every *.req file it sees is removed, valid or not,
// so the path unit that triggers it does not start it again for the same file.
func RunHelper(ctx context.Context, reqDir, statusDir string, m *LinuxManager) error {
	if m == nil {
		m = &LinuxManager{}
	}
	if reqDir == "" {
		reqDir = m.requestDir()
	}
	if statusDir == "" {
		statusDir = m.statusDir()
	}
	if err := os.MkdirAll(statusDir, 0o755); err != nil {
		return err
	}
	pruneStatuses(statusDir, time.Hour)
	pm := m.manager()
	done := 0
	for done < maxPerRun {
		names := pendingRequests(reqDir)
		if len(names) == 0 {
			return nil
		}
		for _, name := range names {
			if done >= maxPerRun {
				return nil
			}
			done++
			handleRequest(ctx, m, pm, reqDir, statusDir, name)
		}
	}
	return nil
}

// pendingRequests lists the *.req files in dir. A name of the wrong shape is deleted at once (unlink never follows a
// link); only well-formed names are returned.
func pendingRequests(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".req") {
			continue
		}
		if !requestNameRe.MatchString(n) {
			_ = os.Remove(filepath.Join(dir, n))
			continue
		}
		out = append(out, n)
	}
	return out
}

func handleRequest(ctx context.Context, m *LinuxManager, pm, reqDir, statusDir, name string) {
	path := filepath.Join(reqDir, name)
	id := strings.TrimSuffix(name, ".req")
	req, err := readRequest(path)
	_ = os.Remove(path) // whatever happens, this file must not trigger the next run
	if err != nil {
		writeStatus(statusDir, id, helperStatus{State: "failed", Error: "the install request was refused: " + err.Error()})
		return
	}
	if req.ID != id {
		writeStatus(statusDir, id, helperStatus{State: "failed", Error: "the install request was refused: the id does not match"})
		return
	}
	if req.Action == actionAddRepo {
		// The repository is fixed in the code; the request carries nothing to choose.
		if pm != "apt" || req.Prefix != "" {
			writeStatus(statusDir, id, helperStatus{State: "failed", Error: "the request was refused: the repository can only be added on a system with apt"})
			return
		}
		writeStatus(statusDir, id, helperStatus{State: "running", Percent: 1, Message: "Starting"})
		if err := m.addRepoRoot(ctx, func(pct int, msg string) {
			writeStatus(statusDir, id, helperStatus{State: "running", Percent: pct, Message: msg})
		}); err != nil {
			writeStatus(statusDir, id, helperStatus{State: "failed", Error: err.Error()})
			return
		}
		writeStatus(statusDir, id, helperStatus{State: "done", Percent: 80, Message: "Repository added"})
		return
	}
	if req.Action != "" && req.Action != actionInstall {
		writeStatus(statusDir, id, helperStatus{State: "failed", Error: "the install request was refused: unknown action"})
		return
	}
	switch {
	case pm == "apt" && aptPrefixRe.MatchString(req.Prefix), pm == "dnf" && dnfPrefixRe.MatchString(req.Prefix):
	default:
		writeStatus(statusDir, id, helperStatus{State: "failed", Error: "the install request was refused: " + fmt.Sprintf("%q is not a PHP package prefix for %s", req.Prefix, pmName(pm))})
		return
	}
	writeStatus(statusDir, id, helperStatus{State: "running", Percent: 1, Message: "Starting"})
	err = m.installPackagesRoot(ctx, pm, req.Prefix, func(pct int, msg string) {
		writeStatus(statusDir, id, helperStatus{State: "running", Percent: pct, Message: msg})
	})
	if err != nil {
		writeStatus(statusDir, id, helperStatus{State: "failed", Error: err.Error()})
		return
	}
	writeStatus(statusDir, id, helperStatus{State: "done", Percent: 80, Message: "Packages installed"})
}

func pmName(pm string) string {
	if pm == "" {
		return "this system (no apt or dnf)"
	}
	return pm
}

// readRequest reads one request without following a link and refuses anything but a small regular file.
func readRequest(path string) (helperRequest, error) {
	var req helperRequest
	st, err := os.Lstat(path)
	if err != nil {
		return req, err
	}
	if !st.Mode().IsRegular() {
		return req, errors.New("not a regular file")
	}
	if st.Size() > maxRequestSize {
		return req, errors.New("too large")
	}
	f, err := openNoFollow(path)
	if err != nil {
		return req, err
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		return req, errors.New("the file changed while it was opened")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxRequestSize+1))
	if err != nil || len(b) > maxRequestSize {
		return req, errors.New("unreadable or too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, errors.New("not a valid request")
	}
	if !requestIDRe.MatchString(req.ID) {
		return req, errors.New("bad id")
	}
	return req, nil
}

// writeStatus replaces <id>.json atomically. The folder belongs to root, so nobody can swap the file for a link.
func writeStatus(dir, id string, st helperStatus) {
	b, _ := json.Marshal(st)
	tmp := filepath.Join(dir, "."+id+".tmp")
	if os.WriteFile(tmp, b, 0o644) != nil {
		return
	}
	if os.Rename(tmp, filepath.Join(dir, id+".json")) != nil {
		_ = os.Remove(tmp)
	}
}

// pruneStatuses removes status files older than age.
func pruneStatuses(dir string, age time.Duration) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > age {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
