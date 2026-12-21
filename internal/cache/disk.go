package cache

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The disk tier (docs/architecture/cache.md, "The disk tier").
//
// Every response the memory tier keeps is also written to one file. The file
// name is the SHA-256 of the key, so nothing a client sent ever becomes part of
// a path. Memory is the fast tier: a request looks there first, then in the
// index of the disk files, and a hit on disk is read back and put into memory.
// The files survive a restart; a scan at startup rebuilds the index from them.

const (
	diskMagic    = "LOTUSC01"
	diskExt      = ".lc"
	diskHeadLen  = len(diskMagic) + 4 + 8 // magic, meta length, body length
	diskSumLen   = sha256.Size
	maxDiskMeta  = 1 << 20
	diskQueueLen = 1024
	// pendingLimit is the most body bytes that may wait to be written. A write
	// that would exceed it is dropped: the response was served anyway.
	pendingLimit = 32 << 20
)

// diskMeta is the part of a file that describes the response.
type diskMeta struct {
	Host    string      `json:"host"`
	Path    string      `json:"path"`
	Variant string      `json:"variant"`
	Status  int         `json:"status"`
	Header  http.Header `json:"header"`
	Vary    []string    `json:"vary,omitempty"`
	VaryVal string      `json:"vary_val,omitempty"`
	Stored  time.Time   `json:"stored"`
	Made    time.Time   `json:"made,omitempty"` // when LOTUS stored or renewed it (Stored may be earlier: the backend's Age)
	Fresh   time.Time   `json:"fresh"`
	Until   time.Time   `json:"until"`
	LastMod time.Time   `json:"last_mod"`
	NoStale bool        `json:"no_stale,omitempty"`
}

// fileName is the name of the file for a response: a hash of everything that
// tells two responses apart.
func fileName(pk, variant string, vary []string, varyVal string) string {
	h := sha256.New()
	var n [8]byte
	for _, f := range []string{pk, variant, strings.Join(vary, ","), varyVal} {
		binary.BigEndian.PutUint64(n[:], uint64(len(f)))
		h.Write(n[:])
		h.Write([]byte(f))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// diskRec is what the index knows about one file.
type diskRec struct {
	name    string
	pk      string
	variant string
	host    string
	path    string
	vary    []string
	varyVal string
	stored  time.Time
	made    time.Time
	fresh   time.Time
	until   time.Time
	noStale bool
	size    int64 // the file's size
	bodyLen int64 // the body's length: above the memory limit the body is only ever streamed from the file
	used    time.Time
	elem    *list.Element
}

// tomb is a purge made while the startup scan was running: files the scan finds
// later that match it are deleted instead of indexed.
type tomb struct {
	all bool
	pk  string
	m   Match
}

type diskJob struct {
	e   *Entry
	gen uint64
	// A large response: its body waits in a file of its own (bigPath, bigLen bytes) and e has no body.
	bigPath string
	bigLen  int64
}

// maxBigCopies is how many large responses may be received or wait to be written
// at one time: each holds a temporary file as big as the response.
const maxBigCopies = 4

type diskTier struct {
	dir      string
	maxEntry func() int64 // the largest body that is read into memory
	maxBody  func() int64 // the largest body a file may hold
	bigSem   chan struct{}
	clock    func() time.Time

	mu       sync.Mutex
	max      int64
	used     int64
	gen      uint64
	closed   bool
	started  bool
	dead     bool // Close gave up waiting: nothing this tier still does may touch the folder
	scanning bool
	tombs    []tomb
	zombies  map[string]int64 // files that could not be deleted yet, with their sizes (still counted in used)
	loading  map[*diskRec]*loadCall
	loadSem  chan struct{}
	key      string // the folder as the registry knows it
	recs     map[string]*diskRec
	paths    map[string]map[string][]*diskRec
	lru      *list.List

	queue   chan diskJob
	pending atomic.Int64
	stop    chan struct{}
	wg      sync.WaitGroup

	hits, writes, dropped, errs, corrupt, evicted, reads atomic.Uint64
}

// tmpName is the name a writer gives its temporary files (os.CreateTemp with "w*.tmp"; "s*.tmp" for
// the copy of a large response that is being received).
var tmpName = regexp.MustCompile(`^[ws][0-9]+\.tmp$`)

// openDirs are the folders in use, by their resolved path, so that two zones can't
// work in one folder under different names (a link, another spelling).
var openDirs = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

func dirKey(dir string) string {
	k := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		k = r
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		k = strings.ToLower(k)
	}
	return k
}

// ensureDir makes a folder that is ours: it must not be a link or a file.
func ensureDir(path string) error {
	fi, err := os.Lstat(path)
	switch {
	case err == nil:
		if !fi.IsDir() {
			return fmt.Errorf("%q is a link or not a folder", path)
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return nil
	}
	return err
}

// openDisk prepares the folder and starts the writer and the startup scan.
func openDisk(dir string, max int64, maxEntry, maxBody func() int64, clock func() time.Time) (*diskTier, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("cache path %q is not absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("cache path %q is a link or not a folder", dir)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("cache folder %q can be written by others (mode %o): run chmod 700 on it", dir, fi.Mode().Perm())
	}
	tmp := filepath.Join(dir, "tmp")
	if err := ensureDir(tmp); err != nil {
		return nil, err
	}
	key := dirKey(dir)
	openDirs.Lock()
	if openDirs.m[key] {
		openDirs.Unlock()
		return nil, fmt.Errorf("cache folder %q is already used by another zone", dir)
	}
	openDirs.m[key] = true
	openDirs.Unlock()
	// Leftovers of an interrupted write (only files with the name a writer gives
	// them). A file touched in the last minutes may belong to another process
	// that is still running (a binary upgrade).
	if ents, err := os.ReadDir(tmp); err == nil {
		for _, e := range ents {
			if !tmpName.MatchString(e.Name()) || !e.Type().IsRegular() {
				continue
			}
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 10*time.Minute {
				_ = os.Remove(filepath.Join(tmp, e.Name()))
			}
		}
	}
	d := &diskTier{
		dir: dir, maxEntry: maxEntry, maxBody: maxBody, bigSem: make(chan struct{}, maxBigCopies), clock: clock, max: max, key: key,
		recs:    map[string]*diskRec{},
		paths:   map[string]map[string][]*diskRec{},
		zombies: map[string]int64{},
		loading: map[*diskRec]*loadCall{},
		loadSem: make(chan struct{}, 8),
		lru:     list.New(), scanning: true,
		queue: make(chan diskJob, diskQueueLen),
		stop:  make(chan struct{}),
	}
	return d, nil
}

// start runs the writer and the scan. A tier that is only prepared (a reload that
// has not been published yet) does not touch its folder before this.
func (d *diskTier) start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started || d.closed {
		return
	}
	d.started = true
	d.wg.Add(2)
	go d.writer()
	go d.scan()
}

func (d *diskTier) now() time.Time { return d.clock() }

func (d *diskTier) file(name string) string {
	return filepath.Join(d.dir, name[:2], name+diskExt)
}

// generation says how many removals have happened. A write or a promotion that
// started before a removal compares it to find out whether it must give up.
func (d *diskTier) generation() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// current says whether r is still the record of its file and nothing has been
// removed since gen was read.
func (d *diskTier) current(r *diskRec, gen uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen == gen && d.recs[r.name] == r
}

func (d *diskTier) configure(max int64) {
	d.mu.Lock()
	d.max = max
	d.evictLocked()
	d.mu.Unlock()
}

// close stops the tier. Writes still queued get up to wait to finish; what is
// left after that is abandoned, and nothing the tier still does can change the
// folder (a new tier may be opened on it at once).
func (d *diskTier) close(wait time.Duration) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	close(d.queue)
	d.mu.Unlock()
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
	}
	d.mu.Lock()
	d.dead = true
	d.mu.Unlock()
	close(d.stop)
	openDirs.Lock()
	delete(openDirs.m, d.key)
	openDirs.Unlock()
}

// DiskStats is the state of the disk tier.
type DiskStats struct {
	On       bool
	Entries  int
	Bytes    int64
	Max      int64
	Scanning bool
	Hits     uint64
	Writes   uint64
	Dropped  uint64 // writes given up because the queue was full or a purge came first
	Errors   uint64 // writes that failed
	Corrupt  uint64 // files found damaged and removed
	Evicted  uint64
}

func (d *diskTier) stats() DiskStats {
	d.mu.Lock()
	st := DiskStats{On: true, Entries: len(d.recs), Bytes: d.used, Max: d.max, Scanning: d.scanning}
	d.mu.Unlock()
	st.Hits, st.Writes, st.Dropped = d.hits.Load(), d.writes.Load(), d.dropped.Load()
	st.Errors, st.Corrupt, st.Evicted = d.errs.Load(), d.corrupt.Load(), d.evicted.Load()
	return st
}

// ---- index ----

// insertLocked adds a record. It says false when the record was not kept because
// the URL already has maxVariants newer ones; its file is deleted then.
func (d *diskTier) insertLocked(r *diskRec) bool {
	if old := d.recs[r.name]; old != nil {
		d.removeLocked(old, false)
	}
	byVariant := d.paths[r.pk]
	if vs := byVariant[r.variant]; len(vs) >= maxVariants {
		oldest := vs[0]
		for _, v := range vs {
			if v.stored.Before(oldest.stored) {
				oldest = v
			}
		}
		if r.stored.Before(oldest.stored) {
			d.deleteFileLocked(r.name, r.size) // the newcomer is the oldest of them all
			return false
		}
		d.removeLocked(oldest, true)
		byVariant = d.paths[r.pk]
	}
	if byVariant == nil {
		byVariant = map[string][]*diskRec{}
		d.paths[r.pk] = byVariant
	}
	byVariant[r.variant] = append(byVariant[r.variant], r)
	d.recs[r.name] = r
	r.elem = d.lru.PushFront(r)
	d.used += r.size
	return true
}

// deleteFileLocked deletes a file. When that fails (on Windows a file that is
// being read can't be deleted; on Unix a permission is missing) the file is
// remembered and tried again, and its bytes stay counted.
func (d *diskTier) deleteFileLocked(name string, size int64) {
	if d.dead {
		return // the folder may belong to another tier by now
	}
	err := os.Remove(d.file(name))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		if z, ok := d.zombies[name]; ok {
			delete(d.zombies, name)
			d.used -= z
		}
		return
	}
	d.errs.Add(1)
	if _, ok := d.zombies[name]; !ok {
		d.zombies[name] = size
		d.used += size
	}
}

// retryZombies tries again to delete the files that could not be deleted.
func (d *diskTier) retryZombies() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dead {
		return
	}
	for name, size := range d.zombies {
		if d.recs[name] != nil {
			delete(d.zombies, name) // written again since: it is a live file
			d.used -= size
			continue
		}
		err := os.Remove(d.file(name))
		if err == nil || errors.Is(err, os.ErrNotExist) {
			delete(d.zombies, name)
			d.used -= size
		}
	}
}

// removeLocked takes a file out of the index, and deletes it when del is set.
// File removal happens under the lock so that it can't hit a file that a
// writer has just put in the same place.
func (d *diskTier) removeLocked(r *diskRec, del bool) {
	if d.recs[r.name] != r {
		return
	}
	delete(d.recs, r.name)
	vs := d.paths[r.pk][r.variant]
	for i, v := range vs {
		if v == r {
			vs = append(vs[:i], vs[i+1:]...)
			vs[:len(vs)+1][len(vs)] = nil
			break
		}
	}
	if len(vs) == 0 {
		delete(d.paths[r.pk], r.variant)
		if len(d.paths[r.pk]) == 0 {
			delete(d.paths, r.pk)
		}
	} else {
		d.paths[r.pk][r.variant] = vs
	}
	d.lru.Remove(r.elem)
	d.used -= r.size
	if del {
		d.deleteFileLocked(r.name, r.size)
	}
}

func (d *diskTier) evictLocked() {
	if d.scanning || d.dead {
		return // the scan has not seen every file: the budget is applied when it ends
	}
	for d.used > d.max {
		back := d.lru.Back()
		if back == nil {
			return
		}
		d.removeLocked(back.Value.(*diskRec), true)
		d.evicted.Add(1)
	}
}

// find looks for the file of a request. A record past its stale window is
// removed on the way.
func (d *diskTier) find(pk, variant string, req http.Header, now time.Time) (*diskRec, State, uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.paths[pk][variant] {
		if r.varyVal != varyValue(r.vary, req) {
			continue
		}
		switch {
		case now.Before(r.fresh):
			r.used = now
			d.lru.MoveToFront(r.elem)
			return r, Fresh, d.gen
		case now.Before(r.until):
			r.used = now
			d.lru.MoveToFront(r.elem)
			return r, Stale, d.gen
		}
		d.removeLocked(r, true)
		return nil, Miss, d.gen
	}
	return nil, Miss, d.gen
}

// ---- reading ----

var errBadFile = errors.New("damaged cache file")

// readHead reads the fixed part and the description of a file and checks that
// the file is as long as they say.
func readHead(f *os.File, size int64, maxBody int64) (meta diskMeta, bodyLen int64, err error) {
	var head [diskHeadLen]byte
	if _, err = io.ReadFull(f, head[:]); err != nil {
		return meta, 0, errBadFile
	}
	if string(head[:len(diskMagic)]) != diskMagic {
		return meta, 0, errBadFile
	}
	ml := int64(binary.BigEndian.Uint32(head[len(diskMagic):]))
	bl := binary.BigEndian.Uint64(head[len(diskMagic)+4:])
	if ml == 0 || ml > maxDiskMeta || bl > uint64(maxBody) {
		return meta, 0, errBadFile
	}
	if size != int64(diskHeadLen)+ml+int64(bl)+int64(diskSumLen) {
		return meta, 0, errBadFile
	}
	raw := make([]byte, ml)
	if _, err = io.ReadFull(f, raw); err != nil {
		return meta, 0, errBadFile
	}
	if err = json.Unmarshal(raw, &meta); err != nil {
		return meta, 0, errBadFile
	}
	return meta, int64(bl), nil
}

func (m *diskMeta) name() string {
	return fileName(m.Host+"\x00"+m.Path, m.Variant, m.Vary, m.VaryVal)
}

// loadCall is a read that other requests for the same file wait for.
type loadCall struct {
	done chan struct{}
	e    *Entry
}

// load reads a file back into an Entry, checking its checksum and that it is the
// file the index said it was. A bad file is removed. Requests for the same file
// share one read, and at most a few reads run at once, so a burst after a
// restart can't hold more than a few bodies in memory at a time.
func (d *diskTier) load(r *diskRec) (out *Entry) {
	d.mu.Lock()
	if c := d.loading[r]; c != nil {
		d.mu.Unlock()
		<-c.done
		if c.e == nil {
			return nil
		}
		return c.e.shallow()
	}
	c := &loadCall{done: make(chan struct{})}
	d.loading[r] = c
	d.mu.Unlock()

	// However this ends (a panic included), the waiting requests are released.
	defer func() {
		d.mu.Lock()
		delete(d.loading, r)
		d.mu.Unlock()
		close(c.done)
	}()
	var e *Entry
	var err error
	func() {
		d.loadSem <- struct{}{}
		defer func() { <-d.loadSem }()
		d.reads.Add(1)
		e, err = d.read(r)
	}()
	if err != nil {
		d.mu.Lock()
		d.removeLocked(r, true)
		d.mu.Unlock()
		if errors.Is(err, errBadFile) {
			d.corrupt.Add(1)
		}
		return nil
	}
	c.e = e
	return e.shallow() // the template stays untouched: every request gets an entry of its own
}

// shallow copies an entry for a request of its own: the bookkeeping fields of an
// entry belong to the store it is put in, and the body and headers are shared.
func (e *Entry) shallow() *Entry {
	return &Entry{
		status: e.status, header: e.header, body: e.body, stored: e.stored, made: e.made, fresh: e.fresh, until: e.until,
		lastMod: e.lastMod, noStale: e.noStale, vary: e.vary, varyVal: e.varyVal, host: e.host, path: e.path,
		variant: e.variant, pk: e.pk, hash: e.hash, fromDisk: true,
	}
}

// readHook is called before a file is read. Tests use it to slow reads down.
var readHook func()

func (d *diskTier) read(r *diskRec) (*Entry, error) {
	if readHook != nil {
		readHook()
	}
	f, err := os.Open(d.file(r.name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errBadFile
	}
	meta, bl, err := readHead(f, fi.Size(), d.maxEntry())
	if err != nil {
		return nil, err
	}
	if meta.name() != r.name {
		return nil, errBadFile
	}
	body := make([]byte, bl)
	if _, err := io.ReadFull(f, body); err != nil {
		return nil, errBadFile
	}
	var sum [diskSumLen]byte
	if _, err := io.ReadFull(f, sum[:]); err != nil {
		return nil, errBadFile
	}
	// The checksum covers everything before it: read the head again.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, fi.Size()-int64(diskSumLen)); err != nil {
		return nil, errBadFile
	}
	if !bytes.Equal(h.Sum(nil), sum[:]) {
		return nil, errBadFile
	}
	return &Entry{
		status: meta.Status, header: meta.Header, body: body,
		stored: meta.Stored, made: meta.Made, fresh: meta.Fresh, until: meta.Until, lastMod: meta.LastMod,
		noStale: meta.NoStale, vary: meta.Vary, varyVal: meta.VaryVal,
		host: meta.Host, path: meta.Path, variant: meta.Variant, pk: meta.Host + "\x00" + meta.Path,
		hash: r.name, fromDisk: true,
	}, nil
}

// ---- writing ----

// enqueue asks for an entry to be written. It never waits: when the queue or the
// bytes waiting are over their limits the write is given up.
func (d *diskTier) enqueue(e *Entry, gen uint64) {
	n := int64(len(e.body))
	if d.pending.Add(n) > pendingLimit {
		d.pending.Add(-n)
		d.dropped.Add(1)
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		d.pending.Add(-n)
		return
	}
	select {
	case d.queue <- diskJob{e: e, gen: gen}:
		d.mu.Unlock()
	default:
		d.mu.Unlock()
		d.pending.Add(-n)
		d.dropped.Add(1)
	}
}

func (d *diskTier) writer() {
	defer d.wg.Done()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case j, ok := <-d.queue:
			if !ok {
				return
			}
			select {
			case <-d.stop:
				if j.bigPath != "" {
					_ = os.Remove(j.bigPath)
				}
			default:
				d.write(j)
			}
			if j.bigPath != "" {
				d.releaseBig()
			}
			d.pending.Add(-int64(len(j.e.body)))
		case <-tick.C:
			d.retryZombies()
		}
	}
}

// validUTF8 says whether the description survives a round trip through JSON
// unchanged. JSON replaces invalid UTF-8, which would change the key and the
// headers of the response.
func (m *diskMeta) validUTF8() bool {
	ok := utf8.ValidString(m.Host) && utf8.ValidString(m.Path) && utf8.ValidString(m.Variant) && utf8.ValidString(m.VaryVal)
	for _, v := range m.Vary {
		ok = ok && utf8.ValidString(v)
	}
	for k, vs := range m.Header {
		ok = ok && utf8.ValidString(k)
		for _, v := range vs {
			ok = ok && utf8.ValidString(v)
		}
	}
	return ok
}

func (d *diskTier) write(j diskJob) {
	e := j.e
	bodyLen := int64(len(e.body))
	var src *os.File
	if j.bigPath != "" {
		defer func() { _ = os.Remove(j.bigPath) }() // the copy that was received is only the source
		bodyLen = j.bigLen
		f, err := os.Open(j.bigPath)
		if err != nil {
			d.errs.Add(1)
			return
		}
		defer f.Close()
		src = f
	}
	if !e.until.After(d.now()) {
		return // already dead
	}
	meta := diskMeta{
		Host: e.host, Path: e.path, Variant: e.variant, Status: e.status, Header: e.header,
		Vary: e.vary, VaryVal: e.varyVal, Stored: e.stored, Made: e.made, Fresh: e.fresh, Until: e.until,
		LastMod: e.lastMod, NoStale: e.noStale,
	}
	if !meta.validUTF8() {
		d.dropped.Add(1) // the response is kept in memory only
		return
	}
	raw, err := json.Marshal(&meta)
	if err != nil || len(raw) > maxDiskMeta {
		d.errs.Add(1)
		return
	}
	name := meta.name()
	size := int64(diskHeadLen) + int64(len(raw)) + bodyLen + int64(diskSumLen)
	d.mu.Lock()
	skip := d.gen != j.gen || d.dead || size > d.max
	d.mu.Unlock()
	if skip {
		d.dropped.Add(1)
		return
	}
	tmp, err := os.CreateTemp(filepath.Join(d.dir, "tmp"), "w*.tmp")
	if err != nil {
		d.errs.Add(1)
		return
	}
	tmpName := tmp.Name()
	fail := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		d.errs.Add(1)
	}
	h := sha256.New()
	mw := io.MultiWriter(tmp, h)
	err = writeHead(mw, raw, bodyLen)
	switch {
	case err != nil:
	case src != nil:
		_, err = io.CopyN(mw, src, bodyLen)
	default:
		_, err = mw.Write(e.body)
	}
	if err != nil {
		fail()
		return
	}
	if _, err := tmp.Write(h.Sum(nil)); err != nil {
		fail()
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		d.errs.Add(1)
		return
	}
	shard := filepath.Join(d.dir, name[:2])
	if err := ensureDir(shard); err != nil {
		_ = os.Remove(tmpName)
		d.errs.Add(1)
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen != j.gen || d.dead {
		_ = os.Remove(tmpName)
		d.dropped.Add(1)
		return
	}
	if old := d.recs[name]; old != nil && old.version().After(e.version()) {
		_ = os.Remove(tmpName) // a newer response of the same key is already there
		d.dropped.Add(1)
		return
	}
	if err := os.Rename(tmpName, d.file(name)); err != nil {
		_ = os.Remove(tmpName)
		d.errs.Add(1)
		return
	}
	d.writes.Add(1)
	if z, ok := d.zombies[name]; ok { // the new file replaced the one that could not be deleted
		delete(d.zombies, name)
		d.used -= z
	}
	if d.insertLocked(&diskRec{
		name: name, pk: e.pk, variant: e.variant, host: e.host, path: e.path, vary: e.vary,
		varyVal: e.varyVal, stored: e.stored, made: e.made, fresh: e.fresh, until: e.until, noStale: e.noStale,
		size: size, bodyLen: bodyLen, used: d.now(),
	}) {
		d.evictLocked()
	}
}

// writeHead writes the fixed part of a file and its description.
func writeHead(w io.Writer, meta []byte, bodyLen int64) error {
	var head [diskHeadLen]byte
	copy(head[:], diskMagic)
	binary.BigEndian.PutUint32(head[len(diskMagic):], uint32(len(meta)))
	binary.BigEndian.PutUint64(head[len(diskMagic)+4:], uint64(bodyLen))
	for _, b := range [][]byte{head[:], meta} {
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return nil
}

// ---- large responses ----

// acquireBig reserves one of the few places for a large response; false when
// they are all taken.
func (d *diskTier) acquireBig() bool {
	select {
	case d.bigSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (d *diskTier) releaseBig() { <-d.bigSem }

// newSpill makes the temporary file a large response is received into.
func (d *diskTier) newSpill() (*os.File, error) {
	d.mu.Lock()
	dead := d.dead || d.closed
	d.mu.Unlock()
	if dead {
		return nil, errors.New("disk tier closed")
	}
	return os.CreateTemp(filepath.Join(d.dir, "tmp"), "s*.tmp")
}

// enqueueBig asks for a large response, received into path, to be written. It
// never waits; the caller's place (acquireBig) is released when the write is done
// or given up.
func (d *diskTier) enqueueBig(e *Entry, gen uint64, path string, n int64) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		_ = os.Remove(path)
		d.releaseBig()
		return
	}
	select {
	case d.queue <- diskJob{e: e, gen: gen, bigPath: path, bigLen: n}:
		d.mu.Unlock()
	default:
		d.mu.Unlock()
		_ = os.Remove(path)
		d.releaseBig()
		d.dropped.Add(1)
	}
}

// openBody opens the file of a large response and returns its description and
// the body as a reader (the caller closes the file). The file is checked for its
// length and its name; its checksum is not read: that would mean reading the whole
// body before the first byte is sent.
func (d *diskTier) openBody(r *diskRec) (*os.File, *diskMeta, *io.SectionReader, error) {
	f, err := os.Open(d.file(r.name))
	if err != nil {
		return nil, nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, nil, errBadFile
	}
	meta, bl, err := readHead(f, fi.Size(), d.maxBody())
	if err != nil || meta.name() != r.name {
		f.Close()
		return nil, nil, nil, errBadFile
	}
	off := fi.Size() - int64(diskSumLen) - bl
	return f, &meta, io.NewSectionReader(f, off, bl), nil
}

// dropBad removes the file of a record that could not be read.
func (d *diskTier) dropBad(r *diskRec, damaged bool) {
	d.mu.Lock()
	d.removeLocked(r, true)
	d.mu.Unlock()
	if damaged {
		d.corrupt.Add(1)
	}
}

// ---- removal ----

// version orders the files of one key: the later one is the newer response.
func (r *diskRec) version() time.Time {
	if r.made.IsZero() {
		return r.stored
	}
	return r.made
}

// forget removes the file of one stored version (a 304 said the response may no
// longer be kept). A queued write of an older copy is stopped too.
func (d *diskTier) forget(name string, fresh time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gen++
	if r := d.recs[name]; r != nil && r.fresh.Equal(fresh) {
		d.removeLocked(r, true)
	}
}

// invalidate removes the files of one path and returns their names.
func (d *diskTier) invalidate(pk string) map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gen++
	if d.scanning {
		d.addTombLocked(tomb{pk: pk})
	}
	out := map[string]bool{}
	var doomed []*diskRec
	for _, vs := range d.paths[pk] {
		doomed = append(doomed, vs...)
	}
	for _, r := range doomed {
		out[r.name] = true
		d.removeLocked(r, true)
	}
	return out
}

func (d *diskTier) purge(m Match) map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gen++
	if d.scanning {
		d.addTombLocked(tomb{all: m.All, m: m})
	}
	out := map[string]bool{}
	var doomed []*diskRec
	for el := d.lru.Front(); el != nil; el = el.Next() {
		r := el.Value.(*diskRec)
		if m.matches(r.host, r.path) {
			doomed = append(doomed, r)
		}
	}
	for _, r := range doomed {
		out[r.name] = true
		d.removeLocked(r, true)
	}
	return out
}

func (d *diskTier) addTombLocked(t tomb) {
	if len(d.tombs) >= 1000 {
		d.tombs = []tomb{{all: true}} // too many to remember: drop everything the scan finds
		return
	}
	d.tombs = append(d.tombs, t)
}

func (t tomb) hits(host, path string) bool {
	switch {
	case t.all:
		return true
	case t.pk != "":
		return t.pk == host+"\x00"+path
	}
	return t.m.matches(host, path)
}

// ---- startup scan ----

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s != ""
}

func (d *diskTier) scan() {
	defer d.wg.Done()
	d.scanFolder()
	d.mu.Lock()
	d.scanning = false
	d.tombs = nil
	// Files found by the scan were added in folder order. Put them in the order of
	// their last use so that the oldest go first when the budget is applied.
	all := make([]*diskRec, 0, len(d.recs))
	for _, r := range d.recs {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].used.After(all[j].used) })
	d.lru.Init()
	for _, r := range all {
		r.elem = d.lru.PushBack(r)
	}
	d.evictLocked()
	d.mu.Unlock()
}

// scanHook is called before each file the scan reads. Tests use it to hold the
// scan at a chosen point.
var scanHook func()

// stopScan says whether the scan should end now. A tier that is closed finishes
// its scan anyway while there is a purge to apply to the files not seen yet
// (until Close gives up waiting).
func (d *diskTier) stopScan() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dead || d.closed && len(d.tombs) == 0
}

func (d *diskTier) scanFolder() {
	shards, err := os.ReadDir(d.dir)
	if err != nil {
		return
	}
	for _, sh := range shards {
		if !sh.IsDir() || len(sh.Name()) != 2 || !isHex(sh.Name()) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(d.dir, sh.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if d.stopScan() {
				return
			}
			name, ok := strings.CutSuffix(f.Name(), diskExt)
			if !f.Type().IsRegular() || !ok || len(name) != sha256.Size*2 || !isHex(name) || name[:2] != sh.Name() {
				continue
			}
			if scanHook != nil {
				scanHook()
			}
			d.scanFile(name)
		}
	}
}

func (d *diskTier) scanFile(name string) {
	path := d.file(name)
	f, err := os.Open(path)
	if err != nil {
		return
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return
	}
	meta, bodyLen, err := readHead(f, fi.Size(), d.maxBody())
	f.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dead {
		return
	}
	if _, z := d.zombies[name]; z {
		return // already condemned
	}
	if d.recs[name] != nil {
		return // written since the scan began
	}
	if err != nil || meta.name() != name || !meta.Until.After(d.now()) {
		d.deleteFileLocked(name, fi.Size())
		if err != nil {
			d.corrupt.Add(1)
		}
		return
	}
	for _, t := range d.tombs {
		if t.hits(meta.Host, meta.Path) {
			d.deleteFileLocked(name, fi.Size())
			return
		}
	}
	d.insertLocked(&diskRec{
		name: name, pk: meta.Host + "\x00" + meta.Path, variant: meta.Variant, host: meta.Host, path: meta.Path,
		vary: meta.Vary, varyVal: meta.VaryVal, stored: meta.Stored, made: meta.Made, fresh: meta.Fresh, until: meta.Until,
		noStale: meta.NoStale, size: fi.Size(), bodyLen: bodyLen, used: fi.ModTime(),
	})
}
