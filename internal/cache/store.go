package cache

import (
	"container/list"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// entryOverhead is what an entry costs besides its body and headers (the
// structs, map slots and list element). It is a round estimate; the point is
// that a cache of many tiny responses can't use far more than its limit.
const entryOverhead = 512

// maxVariants is the most stored variants of one URL (different Vary values).
const maxVariants = 8

// Key says which response a request is about. Two requests with the same Key
// (and the same values in the headers the response varies on) get the same
// stored response.
type Key struct {
	Host   string // the site's host name, lower case
	Path   string // the path as the client sent it (percent-encoded)
	Query  string // the raw query string
	Scheme string // "http" or "https": a backend may answer them differently
}

func (k Key) pathKey() string { return k.Host + "\x00" + k.Path }
func (k Key) variant() string { return k.Scheme + "\x00" + k.Query }

// State is what a lookup found.
type State int

const (
	Miss  State = iota // nothing usable
	Fresh              // within its lifetime
	Stale              // past its lifetime but still inside the stale window
)

// Entry is a stored response. Everything in it is read-only once it has been
// added to a Store, so requests can share it without copying.
type Entry struct {
	status  int
	header  http.Header
	body    []byte
	stored  time.Time // the moment the response was made (now minus its Age)
	made    time.Time // the moment LOTUS stored or renewed it: of two copies of one key the later one is newer
	fresh   time.Time // end of its lifetime
	until   time.Time // end of the stale window
	lastMod time.Time
	noStale bool
	vary    []string
	varyVal string
	host    string
	path    string
	variant string
	size    int64
	elem    *list.Element
	pk      string
	hash    string // the name of its file on the disk tier

	// bigRec is set on a response too large for memory: it has no body here, its file is
	// opened when it is sent. Such an entry is never put in memory.
	bigRec *diskRec

	fromDisk    bool        // read from a file
	diskCounted atomic.Bool // its first answer has been counted as a disk hit
}

// Stats is the state and the counters of a Store.
type Stats struct {
	Entries  int
	Bytes    int64
	Max      int64
	MaxEntry int64
	Hits     uint64
	Misses   uint64
	Stale    uint64 // requests answered with a stale entry because the backend failed
	// Revalidated counts the conditional requests the backend answered with 304:
	// the stored copy was kept and given a new lifetime.
	Revalidated uint64
	// Updating counts the requests answered with a stale entry while a refresh ran.
	Updating uint64
	// Refreshes counts the background refreshes that were started; Skipped those
	// that were not (another request was refreshing it already, or too many
	// refreshes were running).
	Refreshes, RefreshesSkipped uint64
	Bypass                      uint64
	Stored                      uint64
	Evicted                     uint64
	Purged                      uint64
	Disk                        DiskStats
}

// Store holds the responses of one cache zone.
type Store struct {
	mu    sync.Mutex
	max   int64
	used  int64
	n     int
	paths map[string]map[string][]*Entry // by Key.pathKey, then Key.variant
	lru   *list.List                     // of *Entry, most recently used first

	maxEntry  atomic.Int64
	diskEntry atomic.Int64 // the largest body kept on disk (0: the same as maxEntry)
	maxBytes  atomic.Int64 // the same as max, readable without the lock
	capturing atomic.Int64 // bytes held by responses that are being stored
	clock     atomic.Pointer[func() time.Time]

	flMu    sync.Mutex
	flights map[string]*flight

	hit, miss, stale, bypass, stored, evicted, purged atomic.Uint64
	revalidated, updating, refreshes, refreshSkipped  atomic.Uint64

	// Background refreshes (stale-while-revalidate).
	bgMu     sync.Mutex
	bgClosed bool
	bgSem    chan struct{}
	bgWG     sync.WaitGroup
	bgCtx    context.Context
	bgStop   context.CancelFunc

	// epoch counts the purges and invalidations. A response whose fetch began
	// before one of them is not stored: it may have been made from what the
	// purge was meant to remove.
	epoch atomic.Uint64

	diskMu sync.Mutex // serializes the changes of the disk tier
	disk   atomic.Pointer[diskTier]
}

// New returns a Store that keeps at most max bytes, and no entry larger than
// maxEntry bytes.
func New(max, maxEntry int64) *Store {
	s := &Store{
		max:     max,
		paths:   map[string]map[string][]*Entry{},
		lru:     list.New(),
		flights: map[string]*flight{},
		bgSem:   make(chan struct{}, maxRefreshes),
	}
	s.bgCtx, s.bgStop = context.WithCancel(context.Background())
	s.maxEntry.Store(maxEntry)
	s.maxBytes.Store(max)
	return s
}

// Configure changes the limits of a running Store (a reload). A smaller limit
// evicts at once.
func (s *Store) Configure(max, maxEntry int64) {
	s.maxEntry.Store(maxEntry)
	s.maxBytes.Store(max)
	s.mu.Lock()
	s.max = max
	s.evictLocked()
	s.mu.Unlock()
}

// SetDiskMaxEntry sets the largest body the disk tier keeps (a reload). Bodies
// above the memory limit up to this size live on disk only.
func (s *Store) SetDiskMaxEntry(n int64) { s.diskEntry.Store(n) }

// bodyLimit is the largest body the disk tier may hold.
func (s *Store) bodyLimit() int64 {
	if n, m := s.diskEntry.Load(), s.maxEntry.Load(); n > m {
		return n
	}
	return s.maxEntry.Load()
}

// SetClock replaces the time source. Tests use it.
func (s *Store) SetClock(f func() time.Time) { s.clock.Store(&f) }

func (s *Store) now() time.Time {
	if f := s.clock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

func (s *Store) limit() int64 { return s.maxBytes.Load() }

// Stats returns the current state.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	st := Stats{Entries: s.n, Bytes: s.used, Max: s.max}
	s.mu.Unlock()
	st.MaxEntry = s.maxEntry.Load()
	st.Hits, st.Misses, st.Stale, st.Bypass = s.hit.Load(), s.miss.Load(), s.stale.Load(), s.bypass.Load()
	st.Stored, st.Evicted, st.Purged = s.stored.Load(), s.evicted.Load(), s.purged.Load()
	st.Revalidated, st.Updating = s.revalidated.Load(), s.updating.Load()
	st.Refreshes, st.RefreshesSkipped = s.refreshes.Load(), s.refreshSkipped.Load()
	if d := s.disk.Load(); d != nil {
		st.Disk = d.stats()
	}
	return st
}

// lookup finds the stored response for a request. An entry that is past its
// stale window is removed on the way.
func (s *Store) lookup(k Key, req http.Header, now time.Time) (*Entry, State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.paths[k.pathKey()][k.variant()] {
		if e.varyVal != varyValue(e.vary, req) {
			continue
		}
		switch {
		case now.Before(e.fresh):
			s.lru.MoveToFront(e.elem)
			return e, Fresh
		case now.Before(e.until):
			s.lru.MoveToFront(e.elem)
			return e, Stale
		}
		s.removeLocked(e)
		return nil, Miss
	}
	return nil, Miss
}

// add stores an entry, replacing the variant it supersedes and evicting the
// least recently used entries to stay within the limit. The entry is written to
// the disk tier too, when there is one.
func (s *Store) add(e *Entry, epoch uint64, expect *Entry) bool {
	d := s.disk.Load()
	var gen uint64
	if d != nil {
		gen = d.generation() // before the insert: a purge in between must stop the write
	}
	e.hash = fileName(e.pk, e.variant, e.vary, e.varyVal)
	if !s.insert(e, nil, 0, &epoch, nil, expect) {
		return false
	}
	if d != nil {
		d.enqueue(e, gen)
	}
	return true
}

// promote puts an entry that was read from the disk tier into memory, unless a
// purge has run since it was found.
func (s *Store) promote(e *Entry, d *diskTier, gen uint64, r *diskRec) {
	s.insert(e, d, gen, nil, r, nil)
}

// bumpEpoch records that a purge or an invalidation has begun.
func (s *Store) bumpEpoch() {
	s.mu.Lock()
	s.epoch.Add(1)
	s.mu.Unlock()
}

// insert puts an entry into memory. epoch, when given, is the store's purge count
// when the fetch that made the entry began; the entry is refused if a purge has
// begun since (checked under the lock that the purge's sweep takes).
//
// expect, when given, is the entry that this one refreshes: it is refused if that
// entry is no longer in memory (it was replaced, evicted or purged meanwhile), so
// that a refresh never puts an older copy over a newer one.
func (s *Store) insert(e *Entry, from *diskTier, gen uint64, epoch *uint64, rec *diskRec, expect *Entry) bool {
	e.size = int64(len(e.body)) + int64(len(e.pk)+len(e.variant)+len(e.varyVal)+entryOverhead)
	for k, v := range e.header {
		e.size += int64(len(k))
		for _, x := range v {
			e.size += int64(len(x))
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.size > s.max {
		return false
	}
	if epoch != nil && s.epoch.Load() != *epoch {
		return false
	}
	var superseded *Entry
	if expect != nil {
		for _, v := range s.paths[e.pk][e.variant] {
			if v.sameVersion(expect) {
				superseded = v
				break
			}
		}
		if superseded == nil {
			return false // replaced, evicted or purged since: what it was made from is out of date
		}
	}
	if from != nil && (s.disk.Load() != from || !from.current(rec, gen)) {
		return false // a purge, a newer file, or another folder, since the file was found
	}
	if superseded != nil {
		s.removeLocked(superseded) // also when the new response varies on other headers
	}
	// The new entry replaces the stored variant that has the same Vary values.
	for _, old := range s.paths[e.pk][e.variant] {
		if old.varyVal == e.varyVal && strings.Join(old.vary, ",") == strings.Join(e.vary, ",") {
			if from != nil {
				return false // memory has a copy already, perhaps a newer one: keep it
			}
			s.removeLocked(old)
			break
		}
	}
	if vs := s.paths[e.pk][e.variant]; len(vs) >= maxVariants {
		oldest := vs[0]
		for _, v := range vs {
			if v.stored.Before(oldest.stored) {
				oldest = v
			}
		}
		s.removeLocked(oldest)
	}
	byVariant := s.paths[e.pk]
	if byVariant == nil {
		byVariant = map[string][]*Entry{}
		s.paths[e.pk] = byVariant
	}
	byVariant[e.variant] = append(byVariant[e.variant], e)
	e.elem = s.lru.PushFront(e)
	s.used += e.size
	s.n++
	if from == nil {
		s.stored.Add(1)
	}
	s.evictLocked()
	return true
}

// find looks in memory and then on disk. A response found on disk is put into
// memory so that the next request is a memory hit.
func (s *Store) find(k Key, req http.Header, now time.Time) (*Entry, State) {
	if e, st := s.lookup(k, req, now); st != Miss {
		return e, st
	}
	d := s.disk.Load()
	if d == nil {
		return nil, Miss
	}
	r, st, gen := d.find(k.pathKey(), k.variant(), req, now)
	if st == Miss {
		return nil, Miss
	}
	if r.bodyLen > s.maxEntry.Load() {
		// Too large for memory: it is read from its file as it is sent and never kept here.
		return &Entry{bigRec: r, made: r.version(), stored: r.stored, fresh: r.fresh, until: r.until, fromDisk: true}, st
	}
	e := d.load(r)
	if e == nil {
		return nil, Miss
	}
	s.promote(e, d, gen, r)
	return e, st
}

// PendingDisk is a change of the disk tier that has been checked and prepared but
// not applied: the new folder is open and its scan has begun, the store still uses
// the old tier. Commit applies it, Abort drops it. A reload prepares every zone
// first, so that a reload that fails leaves nothing changed.
type PendingDisk struct {
	s      *Store
	nd     *diskTier // a new tier, or nil
	off    bool      // turn the tier off
	resize bool      // keep the folder, change the limit
	max    int64
	done   bool
}

// PrepareDisk prepares the disk tier for dir (empty: none) with room for max bytes.
func (s *Store) PrepareDisk(dir string, max int64) (*PendingDisk, error) {
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	cur := s.disk.Load()
	switch {
	case dir == "" && cur == nil:
		return &PendingDisk{s: s, done: true}, nil
	case dir == "":
		return &PendingDisk{s: s, off: true}, nil
	case cur != nil && cur.dir == filepath.Clean(dir):
		return &PendingDisk{s: s, resize: true, max: max}, nil
	}
	nd, err := openDisk(dir, max, s.maxEntry.Load, s.bodyLimit, s.now)
	if err != nil {
		return nil, err
	}
	return &PendingDisk{s: s, nd: nd, max: max}, nil
}

// Commit applies the change. The old tier gets a moment to finish its writes.
func (p *PendingDisk) Commit() {
	s := p.s
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	if p.done {
		return
	}
	p.done = true
	switch {
	case p.nd != nil:
		p.nd.start()
		if cur := s.disk.Swap(p.nd); cur != nil {
			cur.close(2 * time.Second)
		}
	case p.off:
		if cur := s.disk.Swap(nil); cur != nil {
			cur.close(2 * time.Second)
		}
	case p.resize:
		if cur := s.disk.Load(); cur != nil {
			cur.configure(p.max)
		}
	}
}

// Abort drops a change that was not committed.
func (p *PendingDisk) Abort() {
	p.s.diskMu.Lock()
	defer p.s.diskMu.Unlock()
	if p.done {
		return
	}
	p.done = true
	if p.nd != nil {
		p.nd.close(0)
	}
}

// SetDisk prepares and applies a change at once.
func (s *Store) SetDisk(dir string, max int64) error {
	p, err := s.PrepareDisk(dir, max)
	if err != nil {
		return err
	}
	p.Commit()
	return nil
}

// Close stops the disk tier, giving the writes still queued a moment to finish.
func (s *Store) Close() {
	s.bgMu.Lock()
	s.bgClosed = true
	s.bgMu.Unlock()
	s.bgStop()
	done := make(chan struct{})
	go func() { s.bgWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	if d := s.disk.Swap(nil); d != nil {
		d.close(2 * time.Second)
	}
}

// drop removes one stored response from both tiers.
func (s *Store) drop(e *Entry) {
	d := s.disk.Load()
	if d != nil {
		d.forget(e.hash, e.fresh)
	}
	s.mu.Lock()
	for _, v := range s.paths[e.pk][e.variant] {
		if v.sameVersion(e) {
			s.removeLocked(v)
			break
		}
	}
	s.mu.Unlock()
}

// sameVersion reports whether two entries are the same stored response (a copy
// read from the disk tier is another *Entry of the same response).
func (e *Entry) sameVersion(o *Entry) bool {
	return e.hash == o.hash && e.stored.Equal(o.stored) && e.fresh.Equal(o.fresh)
}

// version orders the copies of one key.
func (e *Entry) version() time.Time {
	if e.made.IsZero() {
		return e.stored
	}
	return e.made
}

func (s *Store) evictLocked() {
	for s.used > s.max {
		back := s.lru.Back()
		if back == nil {
			return
		}
		s.removeLocked(back.Value.(*Entry))
		s.evicted.Add(1)
	}
}

func (s *Store) removeLocked(e *Entry) {
	byVariant := s.paths[e.pk]
	vs := byVariant[e.variant]
	for i, v := range vs {
		if v == e {
			vs = append(vs[:i], vs[i+1:]...)
			vsFull := vs[:len(vs)+1]
			vsFull[len(vs)] = nil // the vacated slot must not keep the entry reachable
			break
		}
	}
	if len(vs) == 0 {
		delete(byVariant, e.variant)
		if len(byVariant) == 0 {
			delete(s.paths, e.pk)
		}
	} else {
		byVariant[e.variant] = vs
	}
	s.lru.Remove(e.elem)
	s.used -= e.size
	s.n--
}

// Invalidate removes everything stored for a path (every query string, scheme
// and variant). A write to a URL calls it, since the stored reads are stale then.
func (s *Store) Invalidate(k Key) int {
	s.bumpEpoch()
	// The disk tier goes first: see Purge.
	var gone map[string]bool
	if d := s.disk.Load(); d != nil {
		gone = d.invalidate(k.pathKey())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var doomed []*Entry
	for _, vs := range s.paths[k.pathKey()] {
		doomed = append(doomed, vs...)
	}
	for _, e := range doomed {
		s.removeLocked(e)
		if gone != nil {
			gone[e.hash] = true
		}
	}
	n := len(doomed)
	if gone != nil {
		n = len(gone)
	}
	s.purged.Add(uint64(n))
	return n
}

// Match selects entries to purge. All removes everything. Otherwise Path (one
// path) or Prefix (every path that starts with it) must be set, and Host, when
// set, limits the purge to one site.
type Match struct {
	All    bool
	Host   string
	Path   string
	Prefix string
}

func (m Match) matches(host, path string) bool {
	switch {
	case m.All:
		return true
	case m.Host != "" && !strings.EqualFold(m.Host, host):
		return false
	case m.Path != "" && path == m.Path:
		return true
	case m.Prefix != "" && strings.HasPrefix(path, m.Prefix):
		return true
	}
	return false
}

// Purge removes the matching entries and returns how many. An entry that is in
// memory and on disk counts once.
func (s *Store) Purge(m Match) int {
	s.bumpEpoch()
	// The disk tier goes first. A request that found a file before the purge
	// notices (its generation changed) and does not put the entry back into
	// memory after the sweep below.
	var gone map[string]bool
	if d := s.disk.Load(); d != nil {
		gone = d.purge(m)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var doomed []*Entry
	for el := s.lru.Front(); el != nil; el = el.Next() {
		e := el.Value.(*Entry)
		if m.matches(e.host, e.path) {
			doomed = append(doomed, e)
		}
	}
	for _, e := range doomed {
		s.removeLocked(e)
		if gone != nil {
			gone[e.hash] = true
		}
	}
	n := len(doomed)
	if gone != nil {
		n = len(gone)
	}
	s.purged.Add(uint64(n))
	return n
}

// flight is a miss that one request is fetching while others wait for it.
type flight struct {
	s      *Store
	key    string
	done   chan struct{}
	once   sync.Once
	failed atomic.Bool // the backend failed and a stale entry was used
}

func (s *Store) joinFlight(k Key) (*flight, bool) {
	key := k.pathKey() + "\x00" + k.variant()
	s.flMu.Lock()
	defer s.flMu.Unlock()
	if f, ok := s.flights[key]; ok {
		return f, false
	}
	f := &flight{s: s, key: key, done: make(chan struct{})}
	s.flights[key] = f
	return f, true
}

// finish releases the requests waiting for the flight. It is safe to call twice.
func (f *flight) finish() {
	f.once.Do(func() {
		f.s.flMu.Lock()
		if f.s.flights[f.key] == f {
			delete(f.s.flights, f.key)
		}
		f.s.flMu.Unlock()
		close(f.done)
	})
}

// send writes a stored response to the client. The first answer made from a file
// counts as a disk hit.
func (s *Store) send(w http.ResponseWriter, r *http.Request, e *Entry, label string) {
	if e.bigRec != nil {
		s.sendBig(w, r, e, label)
		return
	}
	if e.fromDisk && e.diskCounted.CompareAndSwap(false, true) {
		if d := s.disk.Load(); d != nil {
			d.hits.Add(1)
		}
	}
	serveEntry(w, r, e, s.now(), label)
}

// sendBig answers from the file of a large response. It says false, having
// written nothing, when the file can't be used (it was removed or damaged): the
// request is then handled as a miss.
func (s *Store) sendBig(w http.ResponseWriter, r *http.Request, e *Entry, label string) bool {
	d := s.disk.Load()
	if d == nil {
		return false
	}
	f, meta, body, err := d.openBody(e.bigRec)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.dropBad(e.bigRec, errors.Is(err, errBadFile))
		}
		return false
	}
	defer f.Close()
	d.hits.Add(1)
	big := &Entry{status: meta.Status, header: meta.Header, stored: meta.Stored, lastMod: meta.LastMod}
	serveBody(w, r, big, body, s.now(), label)
	return true
}

// dropMemory removes the copies of a response from memory: a new copy exists
// that is kept on disk only, and the old one must not be served before it.
func (s *Store) dropMemory(pk, variant, varyVal string, vary []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, old := range append([]*Entry(nil), s.paths[pk][variant]...) {
		if old.varyVal == varyVal && strings.Join(old.vary, ",") == strings.Join(vary, ",") {
			s.removeLocked(old)
		}
	}
}
