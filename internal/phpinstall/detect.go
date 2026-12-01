package phpinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A PHP that is already on the computer (XAMPP, WAMP, Laragon, an earlier C:\php, one in PATH) can be used where it
// is: LOTUS runs its php-cgi.exe and keeps a php.ini of its own for it, so the other tool's php.ini is never edited
// and its files are never moved or deleted. Nothing here takes a path from a request: Detected makes the list, and
// Use is given the token of one entry.

// ErrNotDetected means the PHP chosen is no longer on the computer (or not where it was).
var ErrNotDetected = errors.New("this PHP was not found on the computer any more: refresh the page")

// Detected is a php-cgi.exe found on the computer that is not one of LOTUS's installed versions yet.
type Detected struct {
	Token    string `json:"token"`   // names this entry for Use; it is a hash of the program's path
	Version  string `json:"version"` // 8.2.12
	Exe      string `json:"exe"`
	Dir      string `json:"dir"`
	Source   string `json:"source"`   // where it comes from: XAMPP, WAMP, Laragon, Program Files, C:\php, PATH
	Writable bool   `json:"writable"` // ordinary users can change files in the folder: they could replace php-cgi.exe
}

func tokenOf(exe string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.ToSlash(exe))))
	return hex.EncodeToString(sum[:])[:16]
}

func (in *Installer) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if in.Run != nil {
		return in.Run(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// detectGlobs are the places a php-cgi.exe is looked for.
func (in *Installer) detectGlobs() []string {
	if in.DetectGlobs != nil {
		return in.DetectGlobs
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	g := []string{
		drive + `\php\php-cgi.exe`, drive + `\php*\php-cgi.exe`, drive + `\php\*\php-cgi.exe`,
		drive + `\xampp\php\php-cgi.exe`,
		drive + `\wamp64\bin\php\php*\php-cgi.exe`, drive + `\wamp\bin\php\php*\php-cgi.exe`,
		drive + `\laragon\bin\php\php*\php-cgi.exe`,
	}
	for _, pf := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
		if pf != "" {
			g = append(g, filepath.Join(pf, "PHP", "php-cgi.exe"), filepath.Join(pf, "PHP", "*", "php-cgi.exe"))
		}
	}
	return g
}

// sourceOf names where a php-cgi.exe is from, by its path.
func sourceOf(exe string) string {
	p := strings.ToLower(filepath.ToSlash(exe))
	switch {
	case strings.Contains(p, "/xampp/"):
		return "XAMPP"
	case strings.Contains(p, "/wamp"):
		return "WAMP"
	case strings.Contains(p, "/laragon/"):
		return "Laragon"
	case strings.Contains(p, "/program files"):
		return "Program Files"
	}
	return "a folder on this computer"
}

func (in *Installer) writable(dir string) bool {
	if in.Writable != nil {
		return in.Writable(dir)
	}
	return writableByOthers(dir)
}

// Detected looks for PHP on the computer. Versions that LOTUS already has, and LOTUS's own folders, are left out. A
// program that does not start (for example, the Visual C++ runtime is missing) is left out too.
func (in *Installer) Detected(ctx context.Context) ([]Detected, error) {
	if !in.Supported() {
		return nil, ErrUnsupported
	}
	have := map[string]bool{}
	own := map[string]bool{}
	list, err := in.List()
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		have[v.Version] = true
		own[strings.ToLower(filepath.Clean(v.PHPDir))] = true
	}
	var files []string
	for _, g := range in.detectGlobs() {
		m, _ := filepath.Glob(g)
		files = append(files, m...)
	}
	if in.DetectGlobs == nil { // a php-cgi.exe in PATH
		if p, err := exec.LookPath(ExeName); err == nil {
			files = append(files, p)
		}
	}
	sort.Strings(files)
	var out []Detected
	seenExe, seenVersion := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		key := strings.ToLower(filepath.Clean(f))
		if seenExe[key] || !filepath.IsAbs(f) {
			continue
		}
		seenExe[key] = true
		dir := filepath.Dir(f)
		if own[strings.ToLower(filepath.Clean(dir))] || strings.HasPrefix(strings.ToLower(filepath.Clean(dir)), strings.ToLower(filepath.Clean(in.Home))+string(filepath.Separator)) {
			continue
		}
		if fi, err := os.Stat(f); err != nil || fi.IsDir() {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		outb, err := in.run(cctx, f, "-v")
		cancel()
		if err != nil {
			continue
		}
		mt := phpVersionRe.FindSubmatch(outb)
		if mt == nil || !strings.Contains(string(outb), "cgi") {
			continue
		}
		version := string(mt[1])
		if have[version] || seenVersion[version] || !ValidVersion(version) {
			continue
		}
		seenVersion[version] = true
		out = append(out, Detected{Token: tokenOf(f), Version: version, Exe: f, Dir: dir, Source: sourceOf(f), Writable: in.writable(dir)})
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[j].Version, out[i].Version) })
	return out, nil
}

// Use registers a detected PHP: a folder in Home with the marker (naming the PHP's own folder) and a php.ini copy made
// from the one the PHP loads (or its php.ini-production), with extension_dir made absolute. The PHP's own files are
// not touched.
func (in *Installer) Use(ctx context.Context, token string, progress Progress) error {
	if !in.Supported() {
		return ErrUnsupported
	}
	if !in.busy.TryLock() {
		return ErrBusy
	}
	defer in.busy.Unlock()
	if err := in.runtimeCheck(); err != nil {
		return err
	}
	progress.report(5, "Looking for the PHP")
	list, err := in.Detected(ctx)
	if err != nil {
		return err
	}
	var d *Detected
	for i := range list {
		if list[i].Token == token {
			d = &list[i]
		}
	}
	if d == nil {
		return ErrNotDetected
	}
	dir := filepath.Join(in.Home, d.Version)
	if _, err := os.Stat(dir); err == nil {
		return ErrInstalled
	}
	progress.report(40, "Making a php.ini of its own")
	data := []byte("[PHP]\n")
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	info, _ := in.run(cctx, d.Exe, "-i")
	cancel()
	if src := iniPathFrom(string(info)); src != "" {
		if b, err := os.ReadFile(src); err == nil && len(b) < 1<<20 {
			data = b
		}
	} else if b, err := os.ReadFile(filepath.Join(d.Dir, "php.ini-production")); err == nil && len(b) < 1<<20 {
		data = b
	}
	t := parseIni(data)
	t.set("extension_dir", filepath.ToSlash(filepath.Join(d.Dir, "ext")), true)
	if _, ok := t.get("date.timezone"); !ok {
		t.set("date.timezone", "UTC", true)
	}

	if err := os.MkdirAll(in.Home, 0o755); err != nil {
		return err
	}
	part := dir + ".part"
	_ = os.RemoveAll(part)
	if err := os.MkdirAll(part, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(part)
		}
	}()
	if err := os.WriteFile(filepath.Join(part, "php.ini"), t.bytes(), 0o644); err != nil {
		return err
	}
	meta, _ := json.MarshalIndent(Meta{Version: d.Version, Source: "found: " + d.Source, InstalledAt: in.now().UTC(), PHPDir: d.Dir}, "", "  ")
	if err := os.WriteFile(filepath.Join(part, metaFile), meta, 0o644); err != nil {
		return err
	}
	if err := os.Rename(part, dir); err != nil {
		return err
	}
	ok = true
	progress.report(100, fmt.Sprintf("PHP %s is ready to use", d.Version))
	return nil
}

// prepareBase makes the folder for new installs. A folder LOTUS makes is locked down (see lockDir); one that exists
// already is left as it is: its permissions are somebody else's decision.
func (in *Installer) prepareBase(base string) error {
	_, err := os.Stat(base)
	created := errors.Is(err, os.ErrNotExist)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	if !created || in.InstallDir == "" { // only the folder for new installs is locked, and only when LOTUS made it
		return nil
	}
	lock := in.LockDir
	if lock == nil {
		lock = lockDir
	}
	if err := lock(base); err != nil {
		_ = os.Remove(base) // empty: fail closed rather than leave a folder anybody can write in
		return err
	}
	return nil
}
