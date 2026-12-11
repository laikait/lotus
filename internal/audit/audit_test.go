package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Log, string) {
	t.Helper()
	return openTempAt(t, time.Now)
}

// openTempAt is openTemp with a clock, set before the writer can run.
func openTempAt(t *testing.T, now func() time.Time) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	l := New()
	l.now = now
	l.SetFile(f)
	t.Cleanup(func() { l.Close(time.Second) })
	return l, p
}

func readRecords(t *testing.T, p string) []Record {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

func TestNilAndDisabledLogRecordNothing(t *testing.T) {
	var l *Log
	l.Record(Record{Event: "x"})
	l.Operator(Record{Event: "x"})
	l.Flush(time.Second)
	if l.Enabled() || l.Written() != 0 {
		t.Error("a nil log is enabled")
	}
	off := New()
	off.Record(Record{Event: "x"})
	off.Operator(Record{Event: "x"})
	if off.Written() != 0 || off.Dropped(DropQueue) != 0 || off.Dropped(DropRate) != 0 {
		t.Error("a log without a file counted something")
	}
}

func TestRecordsAreWritten(t *testing.T) {
	l, p := openTemp(t)
	l.Operator(Record{Event: "site.add", Channel: ChannelAdmin, Actor: "ann", SourceIP: "192.0.2.1", Target: "a.test", Outcome: Success})
	uid := 0
	l.Operator(Record{Event: "config.reload", Channel: ChannelControl, UID: &uid, PID: 42, Outcome: Success})
	l.Flush(time.Second)
	rs := readRecords(t, p)
	if len(rs) != 2 {
		t.Fatalf("%d records", len(rs))
	}
	if r := rs[0]; r.V != 1 || r.Event != "site.add" || r.Actor != "ann" || r.Time.IsZero() || r.Time.Location() != time.UTC {
		t.Errorf("%+v", r)
	}
	if r := rs[1]; r.UID == nil || *r.UID != 0 || r.PID != 42 {
		t.Errorf("uid 0 must be written: %+v", r)
	}
	if l.Written() != 2 {
		t.Errorf("written = %d", l.Written())
	}
}

// A client chooses some values (a site's host name, a user name in a URL): they can neither start a new line nor
// hide text, and the line stays bounded.
func TestSecurityAuditRecordsCannotBeForged(t *testing.T) {
	r := Record{Event: "x", Channel: ChannelHTTP, Outcome: Denied,
		Target: "a\n{\"event\":\"forged\"}\r\u202e\u0000" + strings.Repeat("é", 2000),
		Actor:  strings.Repeat("a", 5000), Site: strings.Repeat("s", 5000), Reason: "r\tx"}
	line := Encode(r)
	if len(line) > MaxLine {
		t.Errorf("line of %d bytes", len(line))
	}
	if strings.Count(string(line), "\n") != 1 || line[len(line)-1] != '\n' {
		t.Errorf("not one line: %q", line)
	}
	var back Record
	if err := json.Unmarshal(line, &back); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(back.Target, "\n\r\x00\u202e") || strings.Contains(back.Reason, "\t") {
		t.Errorf("control characters kept: %q %q", back.Target, back.Reason)
	}
	if len(back.Target) > maxField || len(back.Site) > maxField {
		t.Errorf("fields not cut: %d %d", len(back.Target), len(back.Site))
	}
}

// A flood of request-path records is limited; operator records still get through, and what was dropped is reported.
func TestSecurityAuditFloodKeepsOperatorRecords(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	l, p := openTempAt(t, clock)
	for i := 0; i < 1000; i++ {
		l.Record(Record{Event: "admin.login_failed", Channel: ChannelAdmin, SourceIP: "198.51.100.7", Outcome: Denied})
	}
	l.Operator(Record{Event: "site.delete", Channel: ChannelAdmin, Actor: "ann", Outcome: Success})
	l.Flush(2 * time.Second)
	// A summary may have been written while the flood ran; the drops after it are reported by the next one, a minute
	// later.
	advance(2 * time.Minute)
	l.Operator(Record{Event: "site.add", Channel: ChannelAdmin, Actor: "ann", Outcome: Success})
	l.Flush(2 * time.Second)
	rs := readRecords(t, p)
	var failed, ops, summaries int
	var reported uint64
	for _, r := range rs {
		switch r.Event {
		case "admin.login_failed":
			failed++
		case "site.delete":
			ops++
		case "audit.dropped":
			summaries++
			reported += r.Dropped[DropRate]
		}
	}
	if failed != keyBurst {
		t.Errorf("%d failures written from one address, want the burst of %d", failed, keyBurst)
	}
	if ops != 1 {
		t.Errorf("operator record lost")
	}
	if summaries < 1 || reported != 1000-keyBurst || l.Dropped(DropRate) != 1000-keyBurst {
		t.Errorf("summaries %d, reported %d, counted %d", summaries, reported, l.Dropped(DropRate))
	}
	// Many addresses: the global limit holds.
	advance(time.Hour)
	for i := 0; i < 500; i++ {
		l.Record(Record{Event: "admin.login_failed", SourceIP: "203.0.113." + string(rune('0'+i%10)) + string(rune('0'+i/10%10)), Outcome: Denied})
	}
	l.Flush(2 * time.Second)
	if got := len(readRecords(t, p)) - len(rs); got > globalBurst+1 { // +1: a summary
		t.Errorf("%d records written from many addresses, want at most the global burst %d", got, globalBurst)
	}
}

func TestRateLimitRefills(t *testing.T) {
	l := New()
	now := time.Unix(1000, 0)
	key := "k"
	for i := 0; i < keyBurst; i++ {
		if !l.allow(key, now) {
			t.Fatal("burst refused")
		}
	}
	if l.allow(key, now) {
		t.Fatal("over the burst allowed")
	}
	if !l.allow(key, now.Add(keyEvery)) {
		t.Fatal("not refilled")
	}
}

func TestPerKeyTableIsBounded(t *testing.T) {
	l := New()
	now := time.Unix(1000, 0)
	l.global.tokens, l.global.last = 1e9, now // the global limit is not under test
	for i := 0; i < maxKeys+100; i++ {
		l.global.tokens = 1e9
		l.allow(string(rune(i+1000)), now)
	}
	if len(l.perKey) > maxKeys {
		t.Errorf("%d keys", len(l.perKey))
	}
	// Once the remembered sources are full again they can be forgotten for new ones.
	l.global.tokens = 1e9
	if !l.allow("new", now.Add(time.Hour)) {
		t.Error("a new source refused although the old ones had refilled")
	}
}

// The file stops growing at its cap: request-path records first, operator records last, each counted.
func TestFileCap(t *testing.T) {
	l, _ := openTemp(t)
	l.pmu.Lock()
	l.cur.size = OrdinaryLimit - 10
	l.pmu.Unlock()
	l.Record(Record{Event: "admin.login_failed", SourceIP: "192.0.2.1", Outcome: Denied})
	l.Operator(Record{Event: "site.add", Outcome: Success})
	l.Flush(time.Second)
	if l.Dropped(DropFileFull) != 1 || l.Written() < 1 {
		t.Errorf("file_full %d, written %d", l.Dropped(DropFileFull), l.Written())
	}
	l.pmu.Lock()
	l.cur.size = MaxFileSize - 10
	l.pmu.Unlock()
	l.Operator(Record{Event: "site.add", Outcome: Success})
	l.Flush(time.Second)
	if l.Dropped(DropFileFull) != 2 {
		t.Errorf("operator record past the cap: file_full %d", l.Dropped(DropFileFull))
	}
}

// Reopening (rotation): records go to the new file, the old one is closed.
func TestSetFileSwitches(t *testing.T) {
	l, p := openTemp(t)
	l.Operator(Record{Event: "one", Outcome: Success})
	l.Flush(time.Second)
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	l.SetFile(f)
	l.Operator(Record{Event: "two", Outcome: Success})
	l.Flush(time.Second)
	if rs := readRecords(t, p); len(rs) != 1 || rs[0].Event != "two" {
		t.Errorf("new file: %+v", rs)
	}
	if rs := readRecords(t, p+".1"); len(rs) != 1 || rs[0].Event != "one" {
		t.Errorf("old file: %+v", rs)
	}
	// Turned off: request-path records stop at once; operator records (the reload that turned it off is recorded
	// after it) still go to the old file for a moment, then nothing is written.
	defer func(d time.Duration) { retireAfter = d }(retireAfter)
	retireAfter = 200 * time.Millisecond
	l.SetFile(nil)
	if l.Enabled() {
		t.Error("still enabled")
	}
	l.Record(Record{Event: "request", SourceIP: "192.0.2.1", Outcome: Denied})
	l.Operator(Record{Event: "three", Outcome: Success})
	l.Flush(time.Second)
	time.Sleep(400 * time.Millisecond)
	l.Operator(Record{Event: "four", Outcome: Success})
	l.Flush(time.Second)
	rs := readRecords(t, p)
	if len(rs) != 2 || rs[1].Event != "three" {
		t.Errorf("after turning it off: %+v", rs)
	}
}

func TestWriterEndsWhenIdle(t *testing.T) {
	l, _ := openTemp(t)
	for i := 0; i < 50; i++ {
		l.Operator(Record{Event: "x", Outcome: Success})
	}
	l.Flush(2 * time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for l.busyNow() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if l.busyNow() {
		t.Error("writer still running")
	}
	if l.Written() != 50 {
		t.Errorf("written %d", l.Written())
	}
}

// One source over its own limit does not use up the global budget: another source's records still get through.
func TestSecurityAuditNoisySourceDoesNotStarveOthers(t *testing.T) {
	l := New()
	now := time.Unix(1000, 0)
	for i := 0; i < 10000; i++ {
		l.allow("198.51.100.7\x00admin.login_failed", now)
	}
	if !l.allow("203.0.113.9\x00http.htaccess_denied", now) {
		t.Error("a quiet source was refused after a noisy one went over its own limit")
	}
}

// stuckWrites makes every write to the log's current file wait, as on a hung file system: entered receives once per
// write that is waiting, and release lets them all go on. Other files are written normally.
func stuckWrites(t *testing.T, l *Log) (entered chan struct{}, release func()) {
	t.Helper()
	l.pmu.Lock()
	stuck := l.cur.f
	l.pmu.Unlock()
	entered = make(chan struct{}, 64)
	gate := make(chan struct{})
	var once sync.Once
	writeGate = func(f *os.File) {
		if f != stuck {
			return
		}
		entered <- struct{}{}
		<-gate
	}
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		release()
		writeGate = nil
	})
	return entered, release
}

// eventually waits up to two seconds for cond (a writer that was taken over and a replaced file's close finish on
// their own goroutines).
func eventually(t *testing.T, cond func() bool, format string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Errorf(format, args...)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func closed(f *os.File) bool {
	_, err := f.Write(nil)
	return errors.Is(err, os.ErrClosed)
}

func waitEntered(t *testing.T, entered chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the writer never started a write")
	}
}

// A write that hangs (a stuck file system) holds up neither a switch of the file (a reload, a reopen) nor Close.
func TestStuckWriteBlocksNeitherSwitchNorClose(t *testing.T) {
	l, p := openTemp(t)
	entered, release := stuckWrites(t, l)
	l.Operator(Record{Event: "first", Outcome: Success})
	waitEntered(t, entered)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f, err := Open(p + ".2")
		if err != nil {
			t.Error(err)
			return
		}
		l.SetFile(f)
		l.Operator(Record{Event: "x", Outcome: Success})
		l.SetFile(nil)
		l.Close(50 * time.Millisecond)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked by a stuck write")
	}
	if rs := readRecords(t, p+".2"); len(rs) != 1 || rs[0].Event != "x" {
		t.Errorf("the record made after the switch did not reach the new file: %+v", rs)
	}
	release()
}

// Records still queued when Close gives up behind a stuck write are counted as dropped.
func TestCloseCountsQueuedRecords(t *testing.T) {
	l, _ := openTemp(t)
	entered, release := stuckWrites(t, l)
	l.Operator(Record{Event: "first", Outcome: Success})
	waitEntered(t, entered)
	for i := 0; i < 3; i++ {
		l.Operator(Record{Event: "queued", Outcome: Success})
	}
	l.Close(50 * time.Millisecond)
	if l.Dropped(DropOff) != 3 {
		t.Errorf("off %d, want 3", l.Dropped(DropOff))
	}
	release()
}

// The same file opened again keeps the note that a piece of a line still needs its newline; a new, empty file (the
// old one was renamed away) does not get a blank first line.
func TestReopenKeepsThePartialLineNote(t *testing.T) {
	l, p := openTemp(t)
	l.Operator(Record{Event: "one", Outcome: Success})
	l.Flush(time.Second)
	l.pmu.Lock()
	l.cur.unended = true
	l.pmu.Unlock()
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	l.SetFile(f)
	l.pmu.Lock()
	same := l.cur.unended
	l.cur.unended = true
	l.pmu.Unlock()
	if !same {
		t.Error("the same file reopened lost the partial-line note")
	}
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	if f, err = Open(p); err != nil {
		t.Fatal(err)
	}
	l.SetFile(f)
	l.pmu.Lock()
	fresh := l.cur.unended
	l.pmu.Unlock()
	if fresh {
		t.Error("a new, empty file was given the partial-line note")
	}
}

// Records accepted while the log was on and still queued when its file closed are counted, not lost silently.
func TestRecordsLeftWhenTheLogCloses(t *testing.T) {
	l, _ := openTemp(t)
	entered, release := stuckWrites(t, l)
	for i := 0; i < 5; i++ {
		l.Operator(Record{Event: "x", Outcome: Success})
	}
	waitEntered(t, entered) // the writer is stuck on the first record
	l.pmu.Lock()
	h := l.cur
	l.cur, l.retiring = nil, nil // the file went away (turned off and expired)
	h.release()
	l.pmu.Unlock()
	release()
	l.Flush(2 * time.Second)
	if l.Dropped(DropOff) != 4 || l.Written() != 1 {
		t.Errorf("off %d, written %d; want 4 and 1 (the record being written when the file went away)",
			l.Dropped(DropOff), l.Written())
	}
}

// A reopen while a record is being written does not lose it: the record goes to the file it was meant for, which
// is closed once the write ends.
func TestSwitchDuringAWriteKeepsTheRecord(t *testing.T) {
	l, p := openTemp(t)
	entered, release := stuckWrites(t, l)
	l.Operator(Record{Event: "one", Outcome: Success})
	waitEntered(t, entered)
	l.pmu.Lock()
	old := l.cur.f
	l.pmu.Unlock()
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	f, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	l.SetFile(f)
	release()
	l.Operator(Record{Event: "two", Outcome: Success})
	l.Flush(2 * time.Second)
	eventually(t, func() bool { return l.Written() == 2 }, "written %d, want 2", l.Written())
	eventually(t, func() bool { return closed(old) }, "the replaced file is still open")
	if l.Dropped(DropOff) != 0 {
		t.Errorf("off %d", l.Dropped(DropOff))
	}
	if rs := readRecords(t, p+".1"); len(rs) != 1 || rs[0].Event != "one" {
		t.Errorf("old file: %+v", rs)
	}
	if rs := readRecords(t, p); len(rs) != 1 || rs[0].Event != "two" {
		t.Errorf("new file: %+v", rs)
	}
}

// Reloads while one write hangs don't pile up open files: only the file being written waits for the write; every
// other replaced file is closed at once.
func TestStuckWriteKeepsOnlyOneReplacedFileOpen(t *testing.T) {
	l, p := openTemp(t)
	entered, release := stuckWrites(t, l)
	l.Operator(Record{Event: "one", Outcome: Success})
	waitEntered(t, entered)
	l.pmu.Lock()
	busy := l.cur.f
	l.pmu.Unlock()
	var replaced []*os.File
	for i := 0; i < 20; i++ {
		f, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		l.SetFile(f)
		replaced = append(replaced, f)
	}
	replaced = replaced[:len(replaced)-1] // the last one is in use
	for i, f := range replaced {
		eventually(t, func() bool { return closed(f) }, "replaced file %d, never written to, is still open", i)
	}
	if closed(busy) {
		t.Error("the file being written was closed under the write")
	}
	release()
	eventually(t, func() bool { return l.Written() == 1 && closed(busy) },
		"after the stuck write ended: written %d (want 1), its file closed %v", l.Written(), closed(busy))
	if l.Dropped(DropOff) != 0 {
		t.Errorf("off %d", l.Dropped(DropOff))
	}
}

// Turned off, its retired file expired while a write to it hangs, then turned on again: the new file is written
// at once, not after the stuck write.
func TestTurnedOnAgainAfterAStuckRetiredWrite(t *testing.T) {
	defer func(d time.Duration) { retireAfter = d }(retireAfter)
	retireAfter = 50 * time.Millisecond
	l, p := openTemp(t)
	entered, release := stuckWrites(t, l)
	l.SetFile(nil)
	l.Operator(Record{Event: "stuck", Outcome: Success}) // goes to the retiring file and hangs there
	waitEntered(t, entered)
	eventually(t, func() bool {
		l.pmu.Lock()
		defer l.pmu.Unlock()
		return l.retiring == nil
	}, "the retired file did not expire")
	f, err := Open(p + ".2")
	if err != nil {
		t.Fatal(err)
	}
	l.SetFile(f)
	l.Operator(Record{Event: "fresh", Outcome: Success})
	eventually(t, func() bool { rs := readRecords(t, p+".2"); return len(rs) == 1 && rs[0].Event == "fresh" },
		"the record made after turning it on again did not reach the new file")
	release()
	eventually(t, func() bool { return !l.busyNow() }, "the stuck writer did not end")
}

// A file replaced while a write to it hangs is still reported by Files until the write returns, so the server does
// not give it to a site log meanwhile.
func TestFilesListsAReplacedFileWithAWriteUnderWay(t *testing.T) {
	l, p := openTemp(t)
	entered, release := stuckWrites(t, l)
	old, err := os.Stat(p)
	must(t, err)
	l.Operator(Record{Event: "stuck", Outcome: Success})
	waitEntered(t, entered)
	f, err := Open(p + ".2")
	must(t, err)
	l.SetFile(f)
	has := func() bool {
		for _, id := range l.Files() {
			if os.SameFile(id, old) {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Error("the replaced file with a write under way is not in Files")
	}
	release()
	eventually(t, func() bool { return !has() }, "the replaced file is still in Files after its write returned")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The same file opened again (a reload that keeps audit_log) carries on with the live size count, not the size read
// when it was opened, which may be older than records written since.
func TestSameFileReopenKeepsTheLiveSize(t *testing.T) {
	l, p := openTemp(t)
	f, err := Open(p)
	must(t, err)
	fi, err := f.Stat()
	must(t, err)
	l.pmu.Lock()
	l.cur.size = OrdinaryLimit // records written after fi was taken
	l.pmu.Unlock()
	l.SetFileInfo(f, fi)
	l.pmu.Lock()
	size := l.cur.size
	l.pmu.Unlock()
	if size != OrdinaryLimit {
		t.Errorf("size after reopening the same file: %d, want %d", size, OrdinaryLimit)
	}
}
