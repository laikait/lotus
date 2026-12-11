// Package audit writes the security audit log: one JSON object per line for every failed sign-in, refused request
// and change made by an operator (docs/architecture/audit.md).
//
// Writing never blocks the caller. Records go to one of two queues and a single goroutine appends them to the file:
//
//   - Record is for events that anybody on the network can cause (a wrong password, a refused connection). They are
//     rate limited, over all sources and per source address and event, so a flood cannot fill the disk or crowd out
//     the rest.
//   - Operator is for what a signed-in account, the local control channel or a signal did. It is not rate limited
//     (only whoever already controls the server can cause it) and has its own queue and its own part of the file.
//
// The file is capped: request-path records stop at OrdinaryLimit, operator records at MaxFileSize, until the file is
// rotated (renamed, then reopened). Every record that is not written is counted by reason; the counts are in the
// metrics and in an audit.dropped record written at most once a minute.
package audit

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxFileSize is the most the active file grows to; operator records may use all of it.
	MaxFileSize = 32 << 20
	// OrdinaryLimit is where records that anybody can cause stop, keeping the rest for operator records.
	OrdinaryLimit = 24 << 20
	// MaxLine is the longest record, newline included; longer string fields are cut to fit.
	MaxLine = 1536

	maxField      = 128  // bytes of one string field
	ordinaryQueue = 256  // request-path records waiting for the writer
	operatorQueue = 1024 // operator records waiting for the writer
	maxKeys       = 4096 // sources remembered by the per-source rate limit
	summaryEvery  = time.Minute
)

// Global limit for request-path records: a burst of 20, then 2 a second.
const (
	globalBurst = 20
	globalRate  = 2.0
)

// Per source address and event: a burst of 3, then one every 10 seconds.
const (
	keyBurst = 3
	keyEvery = 10 * time.Second
)

// Outcomes.
const (
	Success  = "success"  // done
	Accepted = "accepted" // started; it finishes later (an install, a restart)
	Denied   = "denied"   // refused for lack of a right: no or a wrong password, an address not allowed, a policy
	Refused  = "refused"  // refused as invalid (a bad value, a name that does not exist, a configuration that fails)
	Failed   = "failed"   // tried and did not work
)

// Channels.
const (
	ChannelHTTP    = "http"    // a request to a site
	ChannelAdmin   = "admin"   // the web admin
	ChannelControl = "control" // the local control channel (the lotus command)
	ChannelSignal  = "signal"  // a Unix signal
	ChannelAudit   = "audit"   // the audit log itself
)

// Drop reasons (the label of lotus_audit_dropped_total).
const (
	DropRate      = "rate"        // over the rate limit for request-path records
	DropQueue     = "queue"       // the writer is behind and the queue is full
	DropFileFull  = "file_full"   // the file reached its cap; it needs rotating
	DropWriteFail = "write_error" // the file could not be written
	DropOff       = "off"         // the log was turned off (or its file switched) before a queued record was written
)

// DropReasons lists every drop reason, in a fixed order.
var DropReasons = []string{DropRate, DropQueue, DropFileFull, DropWriteFail, DropOff}

// Indexes into DropReasons.
const (
	dropRate = iota
	dropQueue
	dropFileFull
	dropWriteFail
	dropOff
	nDrop
)

// Record is one line of the audit log. Only Event, Channel and Outcome are always set.
type Record struct {
	V        int       `json:"v"`
	Time     time.Time `json:"time"`
	Event    string    `json:"event"`
	Channel  string    `json:"channel"`
	Actor    string    `json:"actor,omitempty"`     // the signed-in account; empty when nobody is
	SourceIP string    `json:"source_ip,omitempty"` // the client address the decision used
	Site     string    `json:"site,omitempty"`
	Listener string    `json:"listener,omitempty"`
	Target   string    `json:"target,omitempty"` // what was changed: a name from the configuration or the URL
	Outcome  string    `json:"outcome"`
	Reason   string    `json:"reason,omitempty"` // a fixed code, never free text from a client
	Status   int       `json:"status,omitempty"` // the HTTP status the decision chose (an error page may send another)
	UID      *int      `json:"uid,omitempty"`    // the local user of a control-channel call, when the OS says
	PID      int       `json:"pid,omitempty"`    // the local process of a control-channel call, when the OS says
	// Dropped is set on audit.dropped: records not written since the last such line, by reason.
	Dropped map[string]uint64 `json:"dropped,omitempty"`
}

// IP formats an address for SourceIP ("" for none).
func IP(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.Unmap().WithZone("").String()
}

// Log is the audit log of one process. The zero value is not usable; a nil *Log records nothing.
type Log struct {
	now func() time.Time

	ordq     chan []byte
	opq      chan []byte
	inflight atomic.Int32 // writes under way, by any writer (Flush waits for them)

	// pmu guards which file records go to and the state of every handle. It is never held during I/O, so turning the
	// log on or off, a reload and a stop never wait for a file system that is stuck.
	pmu sync.Mutex
	cur *handle
	// retiring is the file of a log that was just turned off (a reload without audit_log, a stop). Until
	// retireUntil, the records already queued and the operator records still coming (the reload that turned the log
	// off is recorded after it) are written there; then it is closed.
	retiring    *handle
	retireUntil time.Time
	// The writer goroutine that owns the queues is the one started with epoch, while running. ownerBusy says that it
	// is in a write. A switch to a new file during such a write (maybe stuck: a hung file system) hands the queues to
	// a new writer with the next epoch; the old one ends as soon as its write returns, and every writer checks its
	// epoch under pmu before it touches the queues' ownership again.
	running   bool
	epoch     uint64
	ownerBusy bool
	writes    map[*handle]int // handles with a write under way (a replaced one stays here until its write returns)

	lmu     sync.Mutex // guards the rate limits
	global  bucket
	perKey  map[string]*bucket
	written atomic.Uint64
	dropped [nDrop]atomic.Uint64 // by DropReasons index

	// Under pmu.
	reported    [nDrop]uint64 // drop counts already written in an audit.dropped record
	lastSummary time.Time
}

// handle is one open audit file. Only the single writer goroutine writes to it, one line at a time; a handle that is
// replaced while that write runs is closed by the writer when the write ends, any other at once. So at most one
// replaced file waits on a stuck write, however many reloads come meanwhile, and no file is closed under a write.
type handle struct {
	f  *os.File
	id os.FileInfo // the file's identity, taken when it was given to the log (nil if it could not be read)
	// Under pmu.
	size    int64 // bytes in the file, including the room reserved for the line being written
	busy    bool  // the writer is writing to it
	closing bool  // replaced: close it (the writer does when busy)
	unended bool  // a write left a piece of a line without its newline
}

// release marks h as no longer used, under pmu, and reports whether the caller closes it now; a busy handle is
// closed by the writer when its write ends.
func (h *handle) release() bool {
	if h == nil || h.closing {
		return false
	}
	h.closing = true
	return !h.busy
}

// writeGate, when set (tests only), runs before every write to f, to simulate a write that hangs.
var writeGate func(f *os.File)

type bucket struct {
	tokens float64
	last   time.Time
}

// New returns a Log that writes nowhere until SetFile gives it a file.
func New() *Log {
	return &Log{now: time.Now, ordq: make(chan []byte, ordinaryQueue), opq: make(chan []byte, operatorQueue),
		perKey: map[string]*bucket{}, writes: map[*handle]int{}}
}

// admits reports whether request-path records (on) and operator records (operator) are taken now.
func (l *Log) admits(now time.Time) (on, operator bool) {
	l.pmu.Lock()
	defer l.pmu.Unlock()
	on = l.cur != nil
	return on, on || (l.retiring != nil && now.Before(l.retireUntil))
}

// Enabled reports whether records are being written.
func (l *Log) Enabled() bool {
	if l == nil {
		return false
	}
	on, _ := l.admits(l.now())
	return on
}

// Written is the number of records written since the process started.
func (l *Log) Written() uint64 {
	if l == nil {
		return 0
	}
	return l.written.Load()
}

// Dropped is the number of records not written for the given reason since the process started.
func (l *Log) Dropped(reason string) uint64 {
	if l == nil {
		return 0
	}
	for i, r := range DropReasons {
		if r == reason {
			return l.dropped[i].Load()
		}
	}
	return 0
}

// Files returns the identities (from Stat, taken when each file was given to the log, so this does no I/O) of the
// files the log may still write to: its file, the retiring one, and any file with a write under way.
func (l *Log) Files() []os.FileInfo {
	if l == nil {
		return nil
	}
	l.pmu.Lock()
	defer l.pmu.Unlock()
	var ids []os.FileInfo
	add := func(h *handle) {
		if h != nil && h.id != nil {
			ids = append(ids, h.id)
		}
	}
	add(l.cur)
	add(l.retiring)
	for h := range l.writes {
		add(h)
	}
	return ids
}

// retireAfter is how long the file of a log that was turned off still takes operator records.
var retireAfter = time.Minute

// SetFile makes f the file records go to; the Log owns f from now on. The file used so far is closed, or, when f is
// nil (the log is turned off), kept for retireAfter for the operator records still coming. It never waits for a
// write; when the writer is stuck in a write to the file being replaced, a new writer carries on with the new file.
//
// The size of the new file is taken from the file system; when it is the same file opened again (a reopen without a
// rename, a reload that keeps audit_log), the count of the old handle carries on if it is larger.
func (l *Log) SetFile(f *os.File) {
	var fi os.FileInfo
	if f != nil {
		fi, _ = f.Stat()
	}
	l.SetFileInfo(f, fi)
}

// SetFileInfo is SetFile with the file's Stat already taken (its identity, for Files, and its size).
func (l *Log) SetFileInfo(f *os.File, fi os.FileInfo) {
	var nh *handle
	if f != nil {
		nh = &handle{f: f}
		if fi != nil {
			nh.id, nh.size = fi, fi.Size()
		}
	}
	now := l.now()
	l.pmu.Lock()
	old, retiring := l.cur, l.retiring
	if nh == nil && old == nil {
		l.pmu.Unlock() // already off (a file that is retiring keeps its time)
		return
	}
	var closing []*os.File
	var takeover uint64
	if retiring.release() {
		closing = append(closing, retiring.f)
	}
	if nh != nil {
		// The same file opened again (a reopen without a rename, a reload that keeps audit_log): its size was read
		// before the reload's other work, so carry on with the live count, and with the note that a piece of a line
		// still needs its newline. Identities were taken earlier: no I/O under pmu.
		for _, h := range []*handle{old, retiring} {
			if h != nil && h.id != nil && nh.id != nil && os.SameFile(h.id, nh.id) {
				nh.size = max(nh.size, h.size)
				nh.unended = nh.unended || h.unended
			}
		}
	}
	if nh == nil {
		l.cur, l.retiring, l.retireUntil = nil, old, now.Add(retireAfter)
		time.AfterFunc(retireAfter, func() { l.expire(old) })
	} else {
		if l.running && l.ownerBusy {
			// The writer is in a write, maybe stuck there (a hung file system): the queues go on to the new file with a
			// new writer. (Its file may already be out of cur and retiring: a retired file that expired.)
			l.epoch++
			takeover = l.epoch
			l.ownerBusy = false
		}
		if old.release() {
			closing = append(closing, old.f)
		}
		l.cur, l.retiring = nh, nil
	}
	l.pmu.Unlock()
	for _, c := range closing {
		go c.Close()
	}
	switch {
	case takeover != 0:
		go l.write(takeover) // running stays true: the new writer owns the queues
	case nh != nil:
		l.kick() // records counted as dropped while there was no room may be reported now
	}
}

// expire closes a retiring file once its time is up (unless the log was turned on again meanwhile).
func (l *Log) expire(h *handle) {
	l.pmu.Lock()
	if l.retiring != h {
		l.pmu.Unlock()
		return
	}
	l.retiring = nil
	now := h.release()
	l.pmu.Unlock()
	if now {
		h.f.Close()
	}
}

// Record queues a record of an event that anybody can cause. It is rate limited and never waits.
func (l *Log) Record(r Record) {
	if l == nil {
		return
	}
	now := l.now()
	if on, _ := l.admits(now); !on {
		return
	}
	if !l.allow(r.SourceIP+"\x00"+r.Event, now) {
		l.drop(dropRate)
		return
	}
	l.enqueue(l.ordq, r, now)
}

// Operator queues a record of what an operator did. It is not rate limited and never waits. Just after the log was
// turned off it still goes to the old file (see retireAfter).
func (l *Log) Operator(r Record) {
	if l == nil {
		return
	}
	now := l.now()
	if _, operator := l.admits(now); !operator {
		return
	}
	l.enqueue(l.opq, r, now)
}

// Flush waits until the queued records are written, at most for d.
func (l *Log) Flush(d time.Duration) {
	if l == nil {
		return
	}
	deadline := time.Now().Add(d)
	for l.busyNow() {
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Close writes what is queued and closes the files, waiting at most d in all. A file whose write is stuck (a hung
// file system) is closed when that write ends, or with the process.
func (l *Log) Close(d time.Duration) {
	if l == nil {
		return
	}
	deadline := time.Now().Add(d)
	l.Flush(d)
	l.pmu.Lock()
	var closing []*os.File
	for _, h := range []*handle{l.cur, l.retiring} {
		if h.release() {
			closing = append(closing, h.f)
		}
	}
	l.cur, l.retiring = nil, nil
	l.pmu.Unlock()
	// Records still queued (the flush ran out of time behind a stuck write) are not written now: count them here, as
	// the writer may not get to them before the process ends.
	for drained := false; !drained; {
		select {
		case <-l.opq:
			l.drop(dropOff)
		case <-l.ordq:
			l.drop(dropOff)
		default:
			drained = true
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, f := range closing {
			f.Close()
		}
	}()
	t := time.NewTimer(max(time.Until(deadline), 0))
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

func (l *Log) enqueue(q chan []byte, r Record, now time.Time) {
	r.V = 1
	if r.Time.IsZero() {
		r.Time = now
	}
	r.Time = r.Time.UTC()
	line := Encode(r)
	select {
	case q <- line:
	default:
		l.drop(dropQueue)
		return
	}
	l.kick()
}

func (l *Log) drop(i int) {
	l.dropped[i].Add(1)
}

// allow applies the two rate limits of request-path records. The global one is checked first, so a flood from many
// addresses uses no memory per address once it is over the global limit; but its token is spent only when the
// source's own limit lets the record through too, so one noisy source can't use up the records of the others.
func (l *Log) allow(key string, now time.Time) bool {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	if l.global.last.IsZero() {
		l.global.tokens, l.global.last = globalBurst, now
	}
	if refill(&l.global, now, globalBurst, globalRate) < 1 {
		return false
	}
	b := l.perKey[key]
	if b == nil {
		if len(l.perKey) >= maxKeys {
			// Forget the sources whose bucket is full again (they would be allowed a burst anyway); if none, refuse
			// the new one rather than let a flood of new addresses push out the ones being limited.
			for k, o := range l.perKey {
				if refill(o, now, keyBurst, 1/keyEvery.Seconds()) >= keyBurst {
					delete(l.perKey, k)
				}
			}
			if len(l.perKey) >= maxKeys {
				return false
			}
		}
		b = &bucket{tokens: keyBurst, last: now}
		l.perKey[key] = b
	}
	if !take(b, now, keyBurst, 1/keyEvery.Seconds()) {
		return false
	}
	l.global.tokens--
	return true
}

func refill(b *bucket, now time.Time, burst, perSecond float64) float64 {
	if d := now.Sub(b.last); d > 0 {
		b.tokens = min(burst, b.tokens+d.Seconds()*perSecond)
		b.last = now
	}
	return b.tokens
}

func take(b *bucket, now time.Time, burst, perSecond float64) bool {
	if b.last.IsZero() {
		b.tokens, b.last = burst, now
	}
	if refill(b, now, burst, perSecond) < 1 {
		return false
	}
	b.tokens--
	return true
}

// busyNow reports whether records are queued, a writer runs, or a write is under way.
func (l *Log) busyNow() bool {
	// All under pmu: ownership passes to a new writer only while the old one has a write under way (inflight), so
	// one look sees either the old writer's write or the new writer running.
	l.pmu.Lock()
	defer l.pmu.Unlock()
	return len(l.opq) > 0 || len(l.ordq) > 0 || l.inflight.Load() > 0 || l.running
}

// kick starts a writer goroutine unless one owns the queues.
func (l *Log) kick() {
	l.pmu.Lock()
	if l.running {
		l.pmu.Unlock()
		return
	}
	l.running = true
	l.epoch++
	epoch := l.epoch
	l.pmu.Unlock()
	go l.write(epoch)
}

// write appends the queued records, operator ones first, and ends when both queues are empty, or right after a write
// during which another writer took over (see epoch).
func (l *Log) write(epoch uint64) {
	for {
		var line []byte
		limit := int64(MaxFileSize)
		select {
		case line = <-l.opq:
		default:
			select {
			case line = <-l.ordq:
				limit = OrdinaryLimit
			default:
			}
		}
		if line == nil {
			if l.summary(epoch) {
				return
			}
			// End only with both queues empty, seen under pmu: a record queued meanwhile found running still true
			// and started nothing, so this writer takes it.
			l.pmu.Lock()
			if l.epoch != epoch {
				l.pmu.Unlock()
				return
			}
			if len(l.opq) == 0 && len(l.ordq) == 0 {
				l.running = false
				l.pmu.Unlock()
				return
			}
			l.pmu.Unlock()
			continue
		}
		ok, gone := l.append(line, limit, true, epoch)
		if ok {
			l.written.Add(1)
		}
		if gone {
			return
		}
	}
}

// append writes one line if the file has room for it under limit. count says whether a line that can't be written
// is counted as dropped (not for the audit.dropped line itself: that would count the same loss again). gone reports
// that another writer took over during the write: the caller must end without touching the queues again.
func (l *Log) append(line []byte, limit int64, count bool, epoch uint64) (ok, gone bool) {
	fail := func(i int) (bool, bool) {
		if count {
			l.drop(i)
		}
		return false, false
	}
	// Choose the file, reserve the room and mark the handle busy under pmu; then write without any lock. A handle
	// replaced meanwhile stays open until this write ends, so the record still goes to the file it was meant for.
	now := l.now()
	l.pmu.Lock()
	h := l.cur
	if h == nil && l.retiring != nil && now.Before(l.retireUntil) {
		h = l.retiring
	}
	if h == nil {
		l.pmu.Unlock()
		return fail(dropOff) // turned off before the record was written
	}
	unended := h.unended
	need := int64(len(line))
	if unended {
		need++ // the newline that ends an earlier piece of a line
	}
	if h.size+need > limit {
		l.pmu.Unlock()
		return fail(dropFileFull)
	}
	h.size += need
	h.busy = true
	l.ownerBusy = l.epoch == epoch
	l.inflight.Add(1)
	l.writes[h]++
	l.pmu.Unlock()

	if writeGate != nil {
		writeGate(h.f)
	}
	var err error
	written := 0
	if unended {
		// An earlier write to this file left a piece of a line: end it first, so this record starts a line of its own.
		var m int
		if m, err = h.f.Write([]byte{'\n'}); err == nil {
			unended = false
		}
		written += m
	}
	if err == nil {
		var n int
		n, err = h.f.Write(line)
		written += n
		if err != nil && n > 0 {
			unended = true
			if m, e := h.f.Write([]byte{'\n'}); e == nil {
				unended = false
				written += m
			}
		}
	}

	l.pmu.Lock()
	h.size += int64(written) - need
	h.busy = false
	h.unended = unended
	closeNow := h.closing
	gone = l.epoch != epoch
	if !gone {
		l.ownerBusy = false
	}
	l.inflight.Add(-1)
	if l.writes[h]--; l.writes[h] <= 0 {
		delete(l.writes, h)
	}
	l.pmu.Unlock()
	if closeNow {
		go h.f.Close() // replaced while this write ran; a close that hangs must not hold up the next record
	}
	if err != nil {
		reason := dropWriteFail
		if errors.Is(err, os.ErrClosed) {
			reason = dropOff // the file was closed while this record waited
		}
		if count {
			l.drop(reason)
		}
		return false, gone
	}
	return true, gone
}

// summary writes an audit.dropped record when records were dropped since the last one, at most once a minute. It
// uses the operator part of the file. The counts are marked reported only once the line is written.
func (l *Log) summary(epoch uint64) (gone bool) {
	now := l.now()
	l.pmu.Lock()
	last, reported := l.lastSummary, l.reported
	l.pmu.Unlock()
	if !last.IsZero() && now.Sub(last) < summaryEvery {
		return false
	}
	var cur [nDrop]uint64
	counts := map[string]uint64{}
	for i := range cur {
		cur[i] = l.dropped[i].Load()
		if d := cur[i] - reported[i]; d > 0 {
			counts[DropReasons[i]] = d
		}
	}
	if len(counts) == 0 {
		return false
	}
	r := Record{V: 1, Time: now.UTC(), Event: "audit.dropped", Channel: ChannelAudit, Outcome: Failed, Dropped: counts}
	ok, gone := l.append(Encode(r), MaxFileSize, false, epoch)
	if ok {
		l.written.Add(1)
		// A writer that was taken over during this line may finish it after its successor wrote one too: keep the
		// higher counts and the later time.
		l.pmu.Lock()
		for i := range cur {
			l.reported[i] = max(l.reported[i], cur[i])
		}
		if now.After(l.lastSummary) {
			l.lastSummary = now
		}
		l.pmu.Unlock()
	}
	return gone
}

// Encode formats a record as one line: string fields are cut to a bounded length and stripped of control and
// format characters, and the whole line is at most MaxLine bytes.
func Encode(r Record) []byte {
	for _, p := range []*string{&r.Event, &r.Channel, &r.Actor, &r.SourceIP, &r.Site, &r.Listener, &r.Target, &r.Outcome, &r.Reason} {
		*p = clean(*p, maxField)
	}
	b, err := json.Marshal(r)
	if err != nil || len(b)+1 > MaxLine {
		// Only Target and Actor can be long enough to matter after clean; drop them rather than lose the record.
		r.Target, r.Actor = "", ""
		b, _ = json.Marshal(r)
	}
	return append(b, '\n')
}

// clean cuts s to at most n bytes (on a character boundary) and removes control and format characters, so a value
// a client chose can neither break the line nor hide text when the file is shown.
func clean(s string, n int) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	for _, c := range s {
		if c == utf8.RuneError || unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			c = '?'
		}
		if b.Len()+utf8.RuneLen(c) > n {
			break
		}
		b.WriteRune(c)
	}
	return b.String()
}
