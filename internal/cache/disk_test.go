package cache

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// withDisk gives the environment a disk tier in dir and waits for the scan.
func (e *env) withDisk(dir string, max int64) {
	e.t.Helper()
	if err := e.s.SetDisk(dir, max); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(e.s.Close)
	e.waitScan()
}

func (e *env) waitScan() {
	e.t.Helper()
	waitFor(e.t, "the scan", func() bool { return !e.s.Stats().Disk.Scanning })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) waitFiles(n int) {
	e.t.Helper()
	waitFor(e.t, fmt.Sprintf("%d files on disk", n), func() bool { return e.s.Stats().Disk.Entries >= n })
}

// restart closes the store (draining its writes) and opens a new one on the same folder.
func (e *env) restart(dir string, max int64) {
	e.t.Helper()
	e.s.Close()
	e.s = New(1<<20, 1<<16)
	e.s.SetClock(func() time.Time { return time.Unix(0, e.now.Load()).UTC() })
	e.withDisk(dir, max)
}

// tmpDir is a private folder: the tier refuses one that others can write.
func tmpDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "cache")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func diskFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && strings.HasSuffix(p, diskExt) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestDiskSurvivesARestart(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	h := page("hello disk", "Content-Type", "text/plain", "X-Backend", "yes")
	if x := xcache(e.do("GET", "/a?x=1", defaults(), nil, h)); x != "MISS" {
		t.Fatalf("first: %s", x)
	}
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(5 * time.Second)
	rec := e.do("GET", "/a?x=1", defaults(), nil, h)
	if xcache(rec) != "HIT" || rec.Body.String() != "hello disk" || rec.Header().Get("X-Backend") != "yes" {
		t.Fatalf("after restart: %s %q %v", xcache(rec), rec.Body.String(), rec.Header())
	}
	if e.calls.Load() != 1 {
		t.Fatalf("the backend ran %d times, want 1", e.calls.Load())
	}
	if rec.Header().Get("Age") != "5" {
		t.Fatalf("Age = %q, want 5 (the age of the stored copy)", rec.Header().Get("Age"))
	}
	if st := e.s.Stats(); st.Disk.Hits != 1 || st.Entries != 1 {
		t.Fatalf("stats: %+v", st)
	}
	// The second request is a memory hit.
	e.do("GET", "/a?x=1", defaults(), nil, h)
	if st := e.s.Stats(); st.Disk.Hits != 1 {
		t.Fatalf("the entry was not promoted to memory: %+v", st.Disk)
	}
}

func TestDiskServesWhatMemoryDropped(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 2500, 1000) // memory holds two or three of these
	e.withDisk(dir, 1<<20)
	body := strings.Repeat("x", 600)
	for i := 0; i < 6; i++ {
		e.do("GET", fmt.Sprintf("/p%d", i), defaults(), nil, page(body))
	}
	e.waitFiles(6)
	if e.s.Stats().Evicted == 0 {
		t.Fatal("memory evicted nothing, the test proves nothing")
	}
	before := e.calls.Load()
	for i := 0; i < 6; i++ {
		rec := e.do("GET", fmt.Sprintf("/p%d", i), defaults(), nil, page(body))
		if xcache(rec) != "HIT" || rec.Body.String() != body {
			t.Fatalf("/p%d: %s", i, xcache(rec))
		}
	}
	if e.calls.Load() != before {
		t.Fatalf("the backend ran %d more times", e.calls.Load()-before)
	}
	if e.s.Stats().Disk.Hits == 0 {
		t.Fatal("nothing came from disk")
	}
}

func TestDiskPurgeRemovesBothTiersAndCountsOnce(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	for _, p := range []string{"/blog/a", "/blog/b", "/shop"} {
		e.do("GET", p, defaults(), nil, page("x"+p))
	}
	e.waitFiles(3)
	if n := e.s.Purge(Match{Prefix: "/blog/"}); n != 2 {
		t.Fatalf("purged %d, want 2", n)
	}
	if got := len(diskFiles(t, dir)); got != 1 {
		t.Fatalf("%d files left, want 1", got)
	}
	e.restart(dir, 1<<20)
	if x := xcache(e.do("GET", "/blog/a", defaults(), nil, page("new"))); x != "MISS" {
		t.Fatalf("a purged page came back after a restart: %s", x)
	}
	if x := xcache(e.do("GET", "/shop", defaults(), nil, page("new"))); x != "HIT" {
		t.Fatalf("the page that was not purged is gone: %s", x)
	}
	if n := e.s.Purge(Match{All: true}); n != 2 { // /shop and the new /blog/a
		t.Fatalf("purge all removed %d, want 2", n)
	}
}

func TestDiskEntryOnlyOnDiskIsPurged(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	e.restart(dir, 1<<20) // memory is empty, the file is indexed
	if n := e.s.Purge(Match{Path: "/a"}); n != 1 {
		t.Fatalf("purged %d, want 1", n)
	}
	if x := xcache(e.do("GET", "/a", defaults(), nil, page("a"))); x != "MISS" {
		t.Fatalf("purged page served: %s", x)
	}
}

func TestDiskAWriteInvalidates(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.do("POST", "/a", defaults(), nil, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	if x := xcache(e.do("GET", "/a", defaults(), nil, page("b"))); x != "MISS" {
		t.Fatalf("a page changed by a POST was served from disk: %s", x)
	}
}

func TestDiskDamagedFilesAreIgnoredAndRemoved(t *testing.T) {
	cases := map[string]func(b []byte) []byte{
		"flipped body byte": func(b []byte) []byte { b[len(b)-diskSumLen-1] ^= 0xff; return b },
		"flipped checksum":  func(b []byte) []byte { b[len(b)-1] ^= 0xff; return b },
		"truncated":         func(b []byte) []byte { return b[:len(b)-10] },
		"empty":             func(b []byte) []byte { return nil },
		"wrong magic":       func(b []byte) []byte { b[0] = 'X'; return b },
		"extra bytes":       func(b []byte) []byte { return append(b, 'x') },
		"huge meta length":  func(b []byte) []byte { b[len(diskMagic)] = 0xff; return b },
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			dir := tmpDir(t)
			e := newEnv(t, 1<<20, 1<<16)
			e.withDisk(dir, 1<<20)
			e.do("GET", "/a", defaults(), nil, page("good body"))
			e.waitFiles(1)
			e.s.Close()
			files := diskFiles(t, dir)
			if len(files) != 1 {
				t.Fatalf("files: %v", files)
			}
			raw, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files[0], damage(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			e.restart(dir, 1<<20)
			rec := e.do("GET", "/a", defaults(), nil, page("fresh body"))
			if xcache(rec) != "MISS" || rec.Body.String() != "fresh body" {
				t.Fatalf("damaged file was used: %s %q", xcache(rec), rec.Body.String())
			}
			e.waitFiles(1)
			for _, f := range diskFiles(t, dir) {
				b, _ := os.ReadFile(f)
				if strings.Contains(string(b), "good body") {
					t.Fatalf("the damaged file is still there: %s", f)
				}
			}
		})
	}
}

// A file damaged after the scan, found when a request reads it.
func TestDiskFileDamagedAfterTheScan(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("good body"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	f := diskFiles(t, dir)[0]
	raw, _ := os.ReadFile(f)
	raw[len(raw)-diskSumLen-2] ^= 0xff
	if err := os.WriteFile(f, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/a", defaults(), nil, page("fresh body"))
	if xcache(rec) != "MISS" || rec.Body.String() != "fresh body" {
		t.Fatalf("%s %q", xcache(rec), rec.Body.String())
	}
	if e.s.Stats().Disk.Corrupt != 1 {
		t.Fatalf("corrupt = %d, want 1", e.s.Stats().Disk.Corrupt)
	}
}

// A file copied under another name (or a name chosen by someone) is not trusted:
// the name must be the hash of what the file says it holds.
func TestDiskFileUnderTheWrongNameIsNotUsed(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("page a"))
	e.waitFiles(1)
	e.s.Close()
	src := diskFiles(t, dir)[0]
	raw, _ := os.ReadFile(src)
	fake := strings.Repeat("ab", 32)
	if err := os.MkdirAll(filepath.Join(dir, "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ab", fake+diskExt), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e.restart(dir, 1<<20)
	if _, err := os.Stat(filepath.Join(dir, "ab", fake+diskExt)); err == nil {
		t.Fatal("the renamed copy was kept")
	}
	if st := e.s.Stats(); st.Disk.Entries != 1 {
		t.Fatalf("entries: %d, want 1", st.Disk.Entries)
	}
}

func TestDiskScanIgnoresJunk(t *testing.T) {
	dir := tmpDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		filepath.Join(dir, "ab", "notes.txt"),
		filepath.Join(dir, "ab", "short"+diskExt),
		filepath.Join(dir, "stray"+diskExt),
	} {
		if err := os.WriteFile(f, []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	if st := e.s.Stats(); st.Disk.Entries != 0 {
		t.Fatalf("entries: %d", st.Disk.Entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "ab", "notes.txt")); err != nil {
		t.Fatal("a file that is not ours was deleted")
	}
}

func TestDiskExpiredEntryIsNotServedAndIsRemoved(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := defaults()
	o.StaleIfError = time.Minute
	e.do("GET", "/a", o, nil, page("old"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(10 * time.Minute) // past the lifetime and the stale window
	if x := xcache(e.do("GET", "/a", o, nil, page("new"))); x != "MISS" {
		t.Fatalf("expired entry served: %s", x)
	}
}

func TestDiskStaleEntryCoversABackendFailure(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := defaults()
	o.StaleIfError = time.Hour
	e.do("GET", "/a", o, nil, page("kept"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(5 * time.Minute)
	rec := e.do("GET", "/a", o, nil, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	if xcache(rec) != "STALE" || rec.Body.String() != "kept" {
		t.Fatalf("%s %q", xcache(rec), rec.Body.String())
	}
}

func TestDiskVariantsAreKept(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	for _, lang := range []string{"en", "de"} {
		e.do("GET", "/a", defaults(), func(r *http.Request) { r.Header.Set("Accept-Language", lang) },
			page("body-"+lang, "Vary", "Accept-Language"))
	}
	e.waitFiles(2)
	e.restart(dir, 1<<20)
	for _, lang := range []string{"en", "de"} {
		rec := e.do("GET", "/a", defaults(), func(r *http.Request) { r.Header.Set("Accept-Language", lang) }, page("nope"))
		if xcache(rec) != "HIT" || rec.Body.String() != "body-"+lang {
			t.Fatalf("%s: %s %q", lang, xcache(rec), rec.Body.String())
		}
	}
	if x := xcache(e.do("GET", "/a", defaults(), func(r *http.Request) { r.Header.Set("Accept-Language", "fr") }, page("fr", "Vary", "Accept-Language"))); x != "MISS" {
		t.Fatalf("another variant was answered from a stored one: %s", x)
	}
}

func TestDiskBudgetEvictsTheOldest(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 3000)
	body := strings.Repeat("y", 800)
	for i := 0; i < 8; i++ {
		e.do("GET", fmt.Sprintf("/p%d", i), defaults(), nil, page(body))
		e.advance(time.Second)
		waitFor(t, "write", func() bool { return e.s.Stats().Disk.Writes >= uint64(i+1) })
	}
	st := e.s.Stats().Disk
	if st.Bytes > st.Max || st.Evicted == 0 {
		t.Fatalf("disk tier over budget or never evicted: %+v", st)
	}
	if !e.indexed("/p7") || e.indexed("/p0") {
		t.Fatalf("the oldest must go first: /p7 indexed %v, /p0 indexed %v", e.indexed("/p7"), e.indexed("/p0"))
	}
	var size int64
	for _, f := range diskFiles(t, dir) {
		fi, _ := os.Stat(f)
		size += fi.Size()
	}
	if size > 3000 || size != st.Bytes {
		t.Fatalf("files use %d bytes, index says %d, max 3000", size, st.Bytes)
	}
	// Shrinking the budget evicts at once.
	if err := e.s.SetDisk(dir, 900); err != nil {
		t.Fatal(err)
	}
	if st := e.s.Stats().Disk; st.Bytes > 900 {
		t.Fatalf("after shrinking: %+v", st)
	}
}

func TestDiskBudgetAtStartupDropsTheOldest(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	body := strings.Repeat("z", 800)
	for i := 0; i < 5; i++ {
		e.do("GET", fmt.Sprintf("/p%d", i), defaults(), nil, page(body))
		waitFor(t, "write", func() bool { return e.s.Stats().Disk.Writes >= uint64(i+1) })
	}
	e.s.Close()
	// /p0 is the oldest file and /p4 the newest.
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		for _, f := range diskFiles(t, dir) {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), fmt.Sprintf("/p%d", i)) {
				if err := os.Chtimes(f, base.Add(time.Duration(i)*time.Minute), base.Add(time.Duration(i)*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	e.restart(dir, 2000)
	if !e.indexed("/p4") || e.indexed("/p0") {
		t.Fatalf("after a restart the oldest must go first: /p4 %v, /p0 %v", e.indexed("/p4"), e.indexed("/p0"))
	}
	st := e.s.Stats().Disk
	if st.Bytes > 2000 || st.Entries == 0 || st.Entries >= 5 {
		t.Fatalf("after a restart with a smaller budget: %+v", st)
	}
	if got := len(diskFiles(t, dir)); got != st.Entries {
		t.Fatalf("%d files, %d indexed", got, st.Entries)
	}
}

func TestDiskPurgeBeforeTheScanEndsStillWins(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	for i := 0; i < 6; i++ {
		e.do("GET", fmt.Sprintf("/old/%d", i), defaults(), nil, page("x"))
	}
	e.do("GET", "/keep", defaults(), nil, page("x"))
	e.waitFiles(7)
	e.s.Close()
	// Hold the scan before its second file, purge, and let it go on: nothing
	// purged may be indexed or left on disk, whichever file the scan reaches.
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var n int
	scanHook = func() {
		n++
		if n == 2 {
			once.Do(func() { close(reached) })
			<-release
		}
	}
	t.Cleanup(func() { scanHook = nil })
	s := New(1<<20, 1<<16)
	s.SetClock(func() time.Time { return time.Unix(0, e.now.Load()).UTC() })
	if err := s.SetDisk(dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	<-reached
	if !s.Stats().Disk.Scanning {
		t.Fatal("the scan is not held")
	}
	s.Purge(Match{Prefix: "/old/"})
	close(release)
	waitFor(t, "the scan", func() bool { return !s.Stats().Disk.Scanning })
	if got := s.Stats().Disk.Entries; got != 1 {
		t.Fatalf("%d entries after the purge, want only /keep", got)
	}
	if n := len(diskFiles(t, dir)); n != 1 {
		t.Fatalf("%d files on disk, want 1", n)
	}
}

func TestDiskRefusesAFolderOthersCanWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("folder modes are not checked on Windows")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := New(1<<20, 1<<16).SetDisk(dir, 1<<20); err == nil {
		t.Fatal("a folder writable by everybody was accepted")
	}
}

func TestDiskRefusesALinkAndAFile(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(1<<20, 1<<16).SetDisk(file, 1<<20); err == nil {
		t.Fatal("a file was accepted as the cache folder")
	}
	if err := os.Symlink(real, filepath.Join(base, "link")); err == nil {
		if err := New(1<<20, 1<<16).SetDisk(filepath.Join(base, "link"), 1<<20); err == nil {
			t.Fatal("a link was accepted as the cache folder")
		}
	}
	if err := New(1<<20, 1<<16).SetDisk("relative/dir", 1<<20); err == nil {
		t.Fatal("a relative path was accepted")
	}
}

func TestDiskFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are not used on Windows")
	}
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("secret"))
	e.waitFiles(1)
	f := diskFiles(t, dir)[0]
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %o, want 600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Dir(f)); fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("folder mode %o", fi.Mode().Perm())
	}
}

// Nothing a client sends becomes a path: hostile names stay inside the folder.
func TestDiskHostileKeysStayInsideTheFolder(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	for _, p := range []string{"/../../etc/passwd", "/%2e%2e/%2e%2e/x", "/a/../b", "/" + strings.Repeat("a", 3000)} {
		e.do("GET", p, defaults(), nil, page("x"))
	}
	e.waitFiles(4)
	if ents, _ := os.ReadDir(filepath.Dir(dir)); len(ents) != 1 {
		t.Fatalf("something was written next to the cache folder: %v", ents)
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if rel, err := filepath.Rel(dir, p); err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("path outside the folder: %s", p)
		}
		if !d.IsDir() && d.Name() != "" && !strings.HasSuffix(d.Name(), diskExt) && !strings.HasSuffix(d.Name(), ".tmp") {
			t.Errorf("unexpected file %s", p)
		}
		return nil
	})
}

func TestDiskTurnedOffAndMoved(t *testing.T) {
	a, b := tmpDir(t), tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(a, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	if err := e.s.SetDisk(b, 1<<20); err != nil {
		t.Fatal(err)
	}
	e.waitScan()
	if st := e.s.Stats().Disk; st.Entries != 0 {
		t.Fatalf("a new folder starts empty: %+v", st)
	}
	if err := e.s.SetDisk("", 0); err != nil {
		t.Fatal(err)
	}
	if e.s.Stats().Disk.On {
		t.Fatal("still on")
	}
	e.do("GET", "/b", defaults(), nil, page("b")) // no disk: must still work
	if len(diskFiles(t, a)) != 1 {
		t.Fatal("the files of the folder that was left were deleted")
	}
}

func TestDiskWritesDroppedWhenTheQueueIsFull(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<28, 1<<20)
	e.withDisk(dir, 1<<28)
	d := e.s.disk.Load()
	d.pending.Store(pendingLimit) // as if 32 MiB were waiting
	e.do("GET", "/a", defaults(), nil, page("x"))
	if st := e.s.Stats(); st.Disk.Dropped != 1 || st.Disk.Writes != 0 {
		t.Fatalf("%+v", st.Disk)
	}
	d.pending.Store(0)
	if x := xcache(e.do("GET", "/a", defaults(), nil, page("x"))); x != "HIT" {
		t.Fatalf("a dropped disk write must not cost the memory copy: %s", x)
	}
}

func TestDiskConcurrentUse(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 20000, 4000)
	e.withDisk(dir, 40000)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				p := fmt.Sprintf("/c%d", (g*7+i)%25)
				rec := e.do("GET", p, defaults(), nil, page(strings.Repeat("c", 700)+p))
				if !strings.HasSuffix(rec.Body.String(), p) {
					t.Errorf("wrong body for %s: %q", p, rec.Body.String()[len(rec.Body.String())-5:])
					return
				}
				switch i % 40 {
				case 10:
					e.s.Purge(Match{Prefix: "/c1"})
				case 20:
					e.s.Invalidate(Key{Host: "example.com", Path: p})
				}
			}
		}(g)
	}
	wg.Wait()
	st := e.s.Stats()
	if st.Disk.Bytes > st.Disk.Max {
		t.Fatalf("over budget: %+v", st.Disk)
	}
	d := e.s.disk.Load()
	waitFor(t, "the writer to finish", func() bool { return d.pending.Load() == 0 && len(d.queue) == 0 })
	time.Sleep(50 * time.Millisecond)
	var size int64
	for _, f := range diskFiles(t, dir) {
		fi, _ := os.Stat(f)
		size += fi.Size()
	}
	if got := e.s.Stats().Disk.Bytes; size != got {
		t.Fatalf("files use %d bytes, the index says %d", size, got)
	}
}

// A file swapped for another valid file after the scan is not trusted: the
// name must be the hash of what the file holds.
func TestDiskSwappedFileIsNotServed(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("page a"))
	e.do("GET", "/b", defaults(), nil, page("page b"))
	e.waitFiles(2)
	e.restart(dir, 1<<20)
	var fa, fb string
	for _, f := range diskFiles(t, dir) {
		raw, _ := os.ReadFile(f)
		if strings.Contains(string(raw), "page a") {
			fa = f
		} else {
			fb = f
		}
	}
	raw, _ := os.ReadFile(fb)
	if err := os.WriteFile(fa, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/a", defaults(), nil, page("fresh a"))
	if xcache(rec) != "MISS" || rec.Body.String() != "fresh a" {
		t.Fatalf("the swapped file answered: %s %q", xcache(rec), rec.Body.String())
	}
}

// A write that was queued before a purge must not bring the response back.
func TestDiskQueuedWriteAfterAPurgeIsDropped(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	d := e.s.disk.Load()
	now := e.s.now()
	ent := &Entry{
		status: 200, header: http.Header{}, body: []byte("old"), stored: now, fresh: now.Add(time.Hour), until: now.Add(time.Hour),
		host: "example.com", path: "/a", variant: "https\x00", pk: "example.com\x00/a",
	}
	gen := d.generation()
	e.s.Purge(Match{All: true})
	d.enqueue(ent, gen)
	waitFor(t, "the drop", func() bool { return d.stats().Dropped == 1 })
	if n := len(diskFiles(t, dir)); n != 0 {
		t.Fatalf("%d files written after a purge", n)
	}
}

// An entry that was found before a purge must not be put into memory after it.
func TestDiskPromotionAfterAPurgeIsRefused(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	d := e.s.disk.Load()
	req := http.Header{}
	r, st, gen := d.find("example.com\x00/a", "https\x00", req, e.s.now())
	if st != Fresh {
		t.Fatalf("not found: %v", st)
	}
	ent := d.load(r)
	if ent == nil {
		t.Fatal("not loaded")
	}
	e.s.Purge(Match{All: true})
	e.s.promote(ent, d, gen, r)
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("a purged entry was put back into memory (%d)", n)
	}
}

func (e *env) indexed(path string) bool {
	d := e.s.disk.Load()
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.paths["example.com\x00"+path]) > 0
}

// A fetch that began before a write to the URL must not be stored after it.
func TestDiskInFlightFetchIsNotStoredAfterAnInvalidation(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.do("GET", "/a", defaults(), nil, func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
			_, _ = w.Write([]byte("made before the write"))
		})
	}()
	<-started
	e.do("POST", "/a", defaults(), nil, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	close(release)
	wg.Wait()
	time.Sleep(50 * time.Millisecond)
	if n := len(diskFiles(t, dir)); n != 0 || e.s.Stats().Entries != 0 {
		t.Fatalf("a response made before the write was stored: %d files, %d entries", n, e.s.Stats().Entries)
	}
}

func TestDiskPromotionFromAnotherFolderIsRefused(t *testing.T) {
	a, b := tmpDir(t), tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(a, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	e.restart(a, 1<<20)
	d := e.s.disk.Load()
	r, st, gen := d.find("example.com\x00/a", "https\x00", http.Header{}, e.s.now())
	if st != Fresh {
		t.Fatal("not found")
	}
	ent := d.load(r)
	if err := e.s.SetDisk(b, 1<<20); err != nil {
		t.Fatal(err)
	}
	e.s.promote(ent, d, gen, r)
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("an entry from the old folder was put into memory (%d)", n)
	}
}

func TestDiskPromotionDoesNotReplaceANewerMemoryEntry(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := defaults()
	o.StaleIfError = time.Hour
	e.do("GET", "/a", o, nil, page("old"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(2 * time.Minute) // past its lifetime, inside the stale window
	d := e.s.disk.Load()
	r, st, gen := d.find("example.com\x00/a", "https\x00", http.Header{}, e.s.now())
	if st != Stale {
		t.Fatalf("want a stale file, got %v", st)
	}
	old := d.load(r) // a slow request holds this
	// Meanwhile another request refreshes the entry from the backend.
	if x := xcache(e.do("GET", "/a", o, nil, page("new"))); x != "MISS" {
		t.Fatalf("refresh: %s", x)
	}
	e.s.promote(old, d, gen, r)
	rec := e.do("GET", "/a", o, nil, page("never"))
	if rec.Body.String() != "new" || xcache(rec) != "HIT" {
		t.Fatalf("the memory copy was replaced by the old file: %s %q", xcache(rec), rec.Body.String())
	}
}

func TestDiskNewerResponseIsNotReplacedByAnOlderWrite(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	d := e.s.disk.Load()
	now := e.s.now()
	mk := func(body string, stored time.Time) *Entry {
		return &Entry{
			status: 200, header: http.Header{}, body: []byte(body), stored: stored, fresh: now.Add(time.Hour), until: now.Add(time.Hour),
			host: "example.com", path: "/a", variant: "https\x00", pk: "example.com\x00/a",
		}
	}
	d.write(diskJob{e: mk("newer", now), gen: d.generation()})
	d.write(diskJob{e: mk("older", now.Add(-time.Minute)), gen: d.generation()})
	e.restart(dir, 1<<20)
	rec := e.do("GET", "/a", defaults(), nil, page("fresh"))
	if rec.Body.String() != "newer" {
		t.Fatalf("an older write replaced a newer file: %q", rec.Body.String())
	}
}

func TestDiskTwoZonesCanNotShareAFolder(t *testing.T) {
	dir := tmpDir(t)
	a := New(1<<20, 1<<16)
	if err := a.SetDisk(dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	b := New(1<<20, 1<<16)
	if err := b.SetDisk(dir, 1<<20); err == nil {
		t.Fatal("two zones got the same folder")
	}
	// The same folder through a link in a parent (the last part is a real folder).
	parent := filepath.Dir(dir)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(parent, alias); err == nil {
		if err := b.SetDisk(filepath.Join(alias, filepath.Base(dir)), 1<<20); err == nil {
			t.Fatal("a folder in use was accepted under another path")
		}
	}
	a.Close()
	if err := b.SetDisk(dir, 1<<20); err != nil {
		t.Fatalf("the folder was not released: %v", err)
	}
	b.Close()
}

func TestDiskAbortedChangeLeavesNothingBehind(t *testing.T) {
	a, b := tmpDir(t), tmpDir(t)
	s := New(1<<20, 1<<16)
	if err := s.SetDisk(a, 1<<20); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	p, err := s.PrepareDisk(b, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if s.disk.Load().dir != filepath.Clean(a) {
		t.Fatal("a prepared change was applied")
	}
	p.Abort()
	p.Commit() // after an abort it does nothing
	if s.disk.Load().dir != filepath.Clean(a) {
		t.Fatal("an aborted change was applied")
	}
	// The folder is free again.
	other := New(1<<20, 1<<16)
	if err := other.SetDisk(b, 1<<20); err != nil {
		t.Fatalf("an aborted change kept its folder: %v", err)
	}
	other.Close()
}

func TestDiskResponsesThatJSONWouldChangeStayInMemoryOnly(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	now := e.s.now()
	ent := &Entry{
		status: 200, header: http.Header{"X-Bin": {"\xff\xfe"}}, body: []byte("b"), stored: now, fresh: now.Add(time.Hour), until: now.Add(time.Hour),
		host: "example.com", path: "/a", variant: "https\x00", pk: "example.com\x00/a",
	}
	e.s.add(ent, e.s.epoch.Load(), nil)
	waitFor(t, "the drop", func() bool { return e.s.Stats().Disk.Dropped == 1 })
	if n := len(diskFiles(t, dir)); n != 0 {
		t.Fatalf("%d files", n)
	}
	if e.s.Stats().Entries != 1 {
		t.Fatal("the response is not in memory")
	}
}

func TestDiskUndeletableFileIsRememberedAndRetried(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that can't be written (not on Windows, not as root)")
	}
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	shard := filepath.Dir(diskFiles(t, dir)[0])
	if err := os.Chmod(shard, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shard, 0o700) })
	e.s.Purge(Match{All: true})
	st := e.s.Stats().Disk
	if st.Entries != 0 || st.Errors == 0 || st.Bytes == 0 {
		t.Fatalf("the file that could not be deleted must stay counted: %+v", st)
	}
	if err := os.Chmod(shard, 0o700); err != nil {
		t.Fatal(err)
	}
	e.s.disk.Load().retryZombies()
	if st := e.s.Stats().Disk; st.Bytes != 0 || len(diskFiles(t, dir)) != 0 {
		t.Fatalf("not retried: %+v", st)
	}
}

func TestDiskVariantLimitKeepsTheNewest(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	d := e.s.disk.Load()
	base := e.s.now()
	mk := func(i int) *diskRec {
		name := fileName("example.com\x00/a", "https\x00", []string{"accept-language"}, fmt.Sprint(i))
		if err := os.MkdirAll(filepath.Join(dir, name[:2]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.file(name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return &diskRec{name: name, pk: "example.com\x00/a", variant: "https\x00", host: "example.com", path: "/a",
			vary: []string{"accept-language"}, varyVal: fmt.Sprint(i), stored: base.Add(time.Duration(i) * time.Minute), size: 1}
	}
	d.mu.Lock()
	for i := 1; i <= maxVariants; i++ {
		d.insertLocked(mk(i))
	}
	older := mk(0)
	if d.insertLocked(older) {
		t.Error("a record older than all eight was kept")
	}
	if _, err := os.Stat(d.file(older.name)); err == nil {
		t.Error("its file was not deleted")
	}
	if !d.insertLocked(mk(9)) {
		t.Error("a newer record was refused")
	}
	n := len(d.paths["example.com\x00/a"]["https\x00"])
	d.mu.Unlock()
	if n != maxVariants {
		t.Fatalf("%d variants, want %d", n, maxVariants)
	}
}

func TestDiskBurstOfRequestsForOneFileSharesTheRead(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page(strings.Repeat("a", 5000)))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	d := e.s.disk.Load()
	before := e.calls.Load()
	readHook = func() { time.Sleep(100 * time.Millisecond) } // every request is waiting for the same read
	t.Cleanup(func() { readHook = nil })
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := e.do("GET", "/a", defaults(), nil, page("never"))
			if rec.Body.Len() != 5000 {
				t.Errorf("body %d bytes", rec.Body.Len())
			}
		}()
	}
	wg.Wait()
	if e.calls.Load() != before {
		t.Fatalf("the backend ran %d times", e.calls.Load()-before)
	}
	if r := d.reads.Load(); r != 1 {
		t.Fatalf("%d reads for 40 requests, want 1", r)
	}
}

func TestDiskOpeningLeavesForeignFilesInTmpAlone(t *testing.T) {
	dir := tmpDir(t)
	tmp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, n := range []string{"keep.txt", "work.tmp", "w123.tmp"} {
		f := filepath.Join(tmp, n)
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	for _, n := range []string{"keep.txt", "work.tmp"} {
		if _, err := os.Stat(filepath.Join(tmp, n)); err != nil {
			t.Errorf("a file of somebody else was deleted: %s", n)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "w123.tmp")); err == nil {
		t.Error("an old leftover of a writer was kept")
	}
}

func TestDiskRefusesALinkedInternalFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	base := tmpDir(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(base, "tmp")); err != nil {
		t.Skip(err)
	}
	if err := New(1<<20, 1<<16).SetDisk(base, 1<<20); err == nil {
		t.Fatal("a link as the tmp folder was accepted")
	}
}

// A panic while a file is read must not leave the requests waiting for it blocked.
func TestDiskPanicInAReadReleasesTheWaiters(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	d := e.s.disk.Load()
	r, _, _ := d.find("example.com\x00/a", "https\x00", http.Header{}, e.s.now())
	readHook = func() { panic("boom") }
	t.Cleanup(func() { readHook = nil })
	func() {
		defer func() { _ = recover() }()
		d.load(r)
	}()
	readHook = nil
	if len(d.loadSem) != 0 {
		t.Fatal("a read slot was lost")
	}
	if len(d.loading) != 0 {
		t.Fatal("the failed read is still registered")
	}
	if x := xcache(e.do("GET", "/a", defaults(), nil, page("a"))); x != "HIT" {
		t.Fatalf("after the panic: %s", x)
	}
}

// A replacement of a file that could not be deleted does not leave its bytes counted twice.
func TestDiskReplacingAZombieFixesTheAccounting(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	d := e.s.disk.Load()
	now := e.s.now()
	ent := &Entry{
		status: 200, header: http.Header{}, body: []byte("x"), stored: now, fresh: now.Add(time.Hour), until: now.Add(time.Hour),
		host: "example.com", path: "/a", variant: "https\x00", pk: "example.com\x00/a",
	}
	d.write(diskJob{e: ent, gen: d.generation()})
	st := d.stats()
	d.mu.Lock()
	var name string
	for n := range d.recs {
		name = n
	}
	// As if the old file had been condemned but could not be deleted.
	rec := d.recs[name]
	d.removeLocked(rec, false)
	d.zombies[name] = rec.size
	d.used += rec.size
	d.mu.Unlock()
	d.write(diskJob{e: ent, gen: d.generation()})
	if got := d.stats(); got.Bytes != st.Bytes {
		t.Fatalf("bytes %d, want %d (the file is counted once)", got.Bytes, st.Bytes)
	}
}

// A response whose fetch began before a purge is refused by the store itself,
// under the lock the purge takes, not by a check before it.
func TestDiskAddAfterAPurgeIsRefused(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	now := e.s.now()
	ent := &Entry{
		status: 200, header: http.Header{}, body: []byte("x"), stored: now, fresh: now.Add(time.Hour), until: now.Add(time.Hour),
		host: "example.com", path: "/a", variant: "https\x00", pk: "example.com\x00/a",
	}
	began := e.s.epoch.Load()
	e.s.Purge(Match{All: true})
	if e.s.add(ent, began, nil) {
		t.Fatal("an entry from before the purge was stored")
	}
	if !e.s.add(ent, e.s.epoch.Load(), nil) {
		t.Fatal("an entry from after the purge was refused")
	}
}

// Preparing a change does not touch the new folder: that happens when it is applied.
func TestDiskPreparedFolderIsNotScannedBeforeItIsApplied(t *testing.T) {
	src := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(src, 1<<20)
	e.do("GET", "/a", defaults(), nil, page("a"))
	e.waitFiles(1)
	f := diskFiles(t, src)[0]
	raw, _ := os.ReadFile(f)
	raw[0] = 'X' // damaged: a scan would delete it
	if err := os.WriteFile(f, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e.s.Close()
	s := New(1<<20, 1<<16)
	s.SetClock(func() time.Time { return time.Unix(0, e.now.Load()).UTC() })
	p, err := s.PrepareDisk(src, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(f); err != nil {
		t.Fatal("the folder was scanned before the change was applied")
	}
	p.Commit()
	t.Cleanup(s.Close)
	waitFor(t, "the scan", func() bool { return !s.Stats().Disk.Scanning })
	if _, err := os.Stat(f); err == nil {
		t.Fatal("the damaged file survived the scan")
	}
}

// An entry read from a file that has been replaced since is not put into memory.
func TestDiskPromotionOfAReplacedFileIsRefused(t *testing.T) {
	dir := tmpDir(t)
	e := newEnv(t, 1<<20, 1<<16)
	e.withDisk(dir, 1<<20)
	o := defaults()
	o.StaleIfError = time.Hour
	e.do("GET", "/a", o, nil, page("old"))
	e.waitFiles(1)
	e.restart(dir, 1<<20)
	e.advance(2 * time.Minute)
	d := e.s.disk.Load()
	r, st, gen := d.find("example.com\x00/a", "https\x00", http.Header{}, e.s.now())
	if st != Stale {
		t.Fatalf("want stale, got %v", st)
	}
	old := d.load(r)
	// The entry is refreshed, written, and then dropped from memory by pressure.
	e.do("GET", "/a", o, nil, page("new"))
	waitFor(t, "the new file", func() bool { return d.stats().Writes >= 1 })
	e.s.mu.Lock()
	for e.s.lru.Len() > 0 {
		e.s.removeLocked(e.s.lru.Front().Value.(*Entry))
	}
	e.s.mu.Unlock()
	e.s.promote(old, d, gen, r)
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("an entry from a replaced file was put into memory (%d)", n)
	}
}
