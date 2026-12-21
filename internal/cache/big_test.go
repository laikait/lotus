package cache

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Responses above the memory limit that the disk tier keeps (disk_max_entry_size).

const (
	bigMem  = 1 << 14 // the memory limit of an entry in these tests
	bigDisk = 1 << 20 // the disk limit of an entry
)

// bigBody is a recognisable body of n bytes.
func bigBody(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

// sized is a backend that sends body with its Content-Length.
func sized(body []byte, kv ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i+1 < len(kv); i += 2 {
			w.Header().Add(kv[i], kv[i+1])
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}
}

func bigEnv(t *testing.T, dir string) *env {
	t.Helper()
	e := newEnv(t, 1<<22, bigMem)
	e.s.SetDiskMaxEntry(bigDisk)
	e.withDisk(dir, 1<<24)
	return e
}

func tmpLeft(t *testing.T, dir string) []string {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	var out []string
	for _, x := range ents {
		out = append(out, x.Name())
	}
	return out
}

func TestBigEntryLivesOnDiskOnly(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(200 << 10)
	h := sized(body, "Content-Type", "application/octet-stream", "ETag", `"v1"`)
	first := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(first) != "MISS" || !bytes.Equal(first.Body.Bytes(), body) {
		t.Fatalf("first: %s, %d bytes", xcache(first), first.Body.Len())
	}
	e.waitFiles(1)
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("memory holds %d entries: a large response must stay on disk only", n)
	}
	e.advance(3 * time.Second)
	second := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(second) != "HIT" || !bytes.Equal(second.Body.Bytes(), body) {
		t.Fatalf("second: %s, %d bytes", xcache(second), second.Body.Len())
	}
	if second.Header().Get("ETag") != `"v1"` || second.Header().Get("Age") != "3" || second.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("headers: %v", second.Header())
	}
	if e.calls.Load() != 1 {
		t.Fatalf("backend ran %d times, want 1", e.calls.Load())
	}
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("a hit put the large response into memory (%d entries)", n)
	}
	if st := e.s.Stats(); st.Hits != 1 || st.Disk.Hits != 1 {
		t.Fatalf("counters: hits %d, disk hits %d", st.Hits, st.Disk.Hits)
	}
	if left := tmpLeft(t, dir); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestBigEntryRangeHeadAndConditional(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	h := sized(body, "ETag", `"v1"`)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	e.advance(time.Second)

	rec := e.do("GET", "/big.bin", defaults(), func(r *http.Request) { r.Header.Set("Range", "bytes=1000-1999") }, h)
	if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), body[1000:2000]) || xcache(rec) != "HIT" {
		t.Fatalf("range: %d %s %d bytes", rec.Code, xcache(rec), rec.Body.Len())
	}
	if rec.Header().Get("Content-Range") != "bytes 1000-1999/"+strconv.Itoa(len(body)) {
		t.Fatalf("content-range: %q", rec.Header().Get("Content-Range"))
	}
	rec = e.do("HEAD", "/big.bin", defaults(), nil, h)
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != strconv.Itoa(len(body)) || xcache(rec) != "HIT" {
		t.Fatalf("head: %d %s len=%q body=%d", rec.Code, xcache(rec), rec.Header().Get("Content-Length"), rec.Body.Len())
	}
	rec = e.do("GET", "/big.bin", defaults(), func(r *http.Request) { r.Header.Set("If-None-Match", `"v1"`) }, h)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional: %d", rec.Code)
	}
	if e.calls.Load() != 1 {
		t.Fatalf("backend ran %d times, want 1", e.calls.Load())
	}
}

func TestBigEntrySurvivesARestart(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(300 << 10)
	h := sized(body)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	e.s.Close()
	e.s = New(1<<22, bigMem)
	e.s.SetClock(func() time.Time { return time.Unix(0, e.now.Load()).UTC() })
	e.s.SetDiskMaxEntry(bigDisk)
	e.withDisk(dir, 1<<24)
	e.advance(5 * time.Second)
	rec := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(rec) != "HIT" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("after restart: %s, %d bytes", xcache(rec), rec.Body.Len())
	}
	if e.calls.Load() != 1 {
		t.Fatalf("backend ran %d times, want 1", e.calls.Load())
	}
}

func TestBigEntryIsNotKeptWhenNotAllowed(t *testing.T) {
	body := bigBody(100 << 10)
	cases := []struct {
		name string
		tune func(e *env)
		h    http.HandlerFunc
	}{
		{"switched off", func(e *env) { e.s.SetDiskMaxEntry(0) }, sized(body)},
		{"above the disk limit", func(e *env) { e.s.SetDiskMaxEntry(50 << 10) }, sized(body)},
		{"length not known", func(e *env) {}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Transfer-Encoding", "chunked")
			_, _ = w.Write(body)
		}},
		{"not a 200", func(e *env) {}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "max-age=60")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusNonAuthoritativeInfo)
			_, _ = w.Write(body)
		}},
		{"cut short", func(e *env) {}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body[:len(body)/2])
		}},
		{"longer than it said", func(e *env) {}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)/2))
			_, _ = w.Write(body)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := tmpDir(t)
			e := bigEnv(t, dir)
			c.tune(e)
			e.do("GET", "/big.bin", defaults(), nil, c.h)
			time.Sleep(100 * time.Millisecond) // a write that was wrongly queued would show by now
			if n := len(diskFiles(t, dir)); n != 0 {
				t.Fatalf("%d files written", n)
			}
			if left := tmpLeft(t, dir); len(left) != 0 {
				t.Fatalf("temporary files left: %v", left)
			}
			if rec := e.do("GET", "/big.bin", defaults(), nil, c.h); xcache(rec) == "HIT" {
				t.Fatal("served from the cache")
			}
		})
	}
}

func TestBigEntryExpiresAndIsNeverServedStale(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	o := defaults()
	o.StaleIfError = time.Hour
	o.Revalidate = time.Hour
	o.StaleWhileRevalidate = time.Hour
	h := sized(body, "ETag", `"v1"`)
	e.do("GET", "/big.bin", o, nil, h)
	e.waitFiles(1)
	e.advance(2 * time.Minute) // past its lifetime
	var sawCond bool
	fail := func(w http.ResponseWriter, r *http.Request) {
		sawCond = sawCond || r.Header.Get("If-None-Match") != ""
		w.WriteHeader(http.StatusBadGateway)
	}
	rec := e.do("GET", "/big.bin", o, nil, fail)
	if rec.Code != http.StatusBadGateway || xcache(rec) == "STALE" {
		t.Fatalf("an expired large response was served: %d %s", rec.Code, xcache(rec))
	}
	if sawCond {
		t.Fatal("a large response was revalidated")
	}
	waitFor(t, "the file to go", func() bool { return len(diskFiles(t, dir)) == 0 })
}

func TestBigEntryPurgeAndWrites(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	h := sized(body)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	e.s.Purge(Match{All: true})
	if rec := e.do("GET", "/big.bin", defaults(), nil, h); xcache(rec) != "MISS" {
		t.Fatalf("after purge: %s", xcache(rec))
	}
	e.waitFiles(1)
	// A write to the URL makes the stored copy stale.
	e.do("POST", "/big.bin", defaults(), nil, page("ok"))
	if rec := e.do("GET", "/big.bin", defaults(), nil, h); xcache(rec) != "MISS" {
		t.Fatalf("after POST: %s", xcache(rec))
	}
}

func TestBigEntryDamagedFileIsAMiss(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	h := sized(body)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	f := diskFiles(t, dir)[0]
	if err := os.Truncate(f, 5000); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(rec) != "MISS" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("damaged file: %s, %d bytes", xcache(rec), rec.Body.Len())
	}
	if e.s.Stats().Disk.Corrupt == 0 {
		t.Fatal("the damage was not counted")
	}
	// The file was fetched and written again.
	e.waitFiles(1)
	e.advance(time.Second)
	if rec := e.do("GET", "/big.bin", defaults(), nil, h); xcache(rec) != "HIT" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("after the rewrite: %s", xcache(rec))
	}
}

func TestBigEntryRemovedFileIsAMiss(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	h := sized(body)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	if err := os.Remove(diskFiles(t, dir)[0]); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(rec) != "MISS" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("removed file: %s, %d bytes", xcache(rec), rec.Body.Len())
	}
}

func TestBigEntryReplacesASmallerCopy(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	o := defaults()
	o.ClientRefresh = time.Second
	small := []byte("small")
	e.do("GET", "/x", o, nil, sized(small))
	e.waitFiles(1)
	if e.s.Stats().Entries != 1 {
		t.Fatal("the small copy is not in memory")
	}
	// The page grew, and a hard refresh fetches it while the small copy is still fresh.
	e.advance(5 * time.Second)
	body := bigBody(100 << 10)
	rec := e.do("GET", "/x", o, func(r *http.Request) { r.Header.Set("Cache-Control", "no-cache") }, sized(body))
	if xcache(rec) != "MISS" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("grown page: %s", xcache(rec))
	}
	waitFor(t, "the large copy to be written", func() bool { return e.s.Stats().Disk.Writes >= 2 })
	if n := e.s.Stats().Entries; n != 0 {
		t.Fatalf("memory still holds %d entries", n)
	}
	e.advance(time.Second)
	rec = e.do("GET", "/x", o, nil, sized(small))
	if xcache(rec) != "HIT" || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("served %d bytes (%s) instead of the grown copy", rec.Body.Len(), xcache(rec))
	}
}

func TestBigEntryPurgedWhileItWasBeingFetched(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(100 << 10)
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body[:1000])
		e.s.Purge(Match{All: true}) // the visitor's copy may have been made from what the purge removes
		_, _ = w.Write(body[1000:])
	}
	e.do("GET", "/big.bin", defaults(), nil, h)
	time.Sleep(100 * time.Millisecond)
	if n := len(diskFiles(t, dir)); n != 0 {
		t.Fatalf("%d files written after a purge during the fetch", n)
	}
	if left := tmpLeft(t, dir); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestBigEntryPlacesAreLimited(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	d := e.s.disk.Load()
	for i := 0; i < maxBigCopies; i++ {
		if !d.acquireBig() {
			t.Fatalf("place %d refused", i)
		}
	}
	body := bigBody(100 << 10)
	e.do("GET", "/big.bin", defaults(), nil, sized(body))
	time.Sleep(100 * time.Millisecond)
	if n := len(diskFiles(t, dir)); n != 0 {
		t.Fatalf("%d files written with no place free", n)
	}
	for i := 0; i < maxBigCopies; i++ {
		d.releaseBig()
	}
	e.do("GET", "/big.bin", defaults(), nil, sized(body))
	e.waitFiles(1)
	// The place is given back when the write is over.
	waitFor(t, "the place to be free", func() bool {
		ok := d.acquireBig()
		if ok {
			d.releaseBig()
		}
		return ok && len(d.bigSem) == 0
	})
}

func TestBigEntryClientGoneAndStreamedRead(t *testing.T) {
	dir := tmpDir(t)
	e := bigEnv(t, dir)
	body := bigBody(500 << 10)
	h := sized(body)
	e.do("GET", "/big.bin", defaults(), nil, h)
	e.waitFiles(1)
	e.advance(time.Second)
	// A reader that stops half way leaves the cache intact.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/big.bin", nil)
	e.s.Serve(&limitWriter{ResponseWriter: rec, left: 1000}, req, keyOf(req), defaults(), func(http.ResponseWriter, *http.Request) { t.Error("backend called") })
	rec2 := e.do("GET", "/big.bin", defaults(), nil, h)
	if xcache(rec2) != "HIT" || !bytes.Equal(rec2.Body.Bytes(), body) {
		t.Fatalf("after a cut-off reader: %s", xcache(rec2))
	}
}

// limitWriter fails after left bytes, as a client that went away does.
type limitWriter struct {
	http.ResponseWriter
	left int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.left <= 0 {
		return 0, io.ErrClosedPipe
	}
	if len(p) > w.left {
		p = p[:w.left]
	}
	n, err := w.ResponseWriter.Write(p)
	w.left -= n
	if err == nil && w.left <= 0 {
		err = io.ErrClosedPipe
	}
	return n, err
}
