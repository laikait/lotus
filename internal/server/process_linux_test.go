//go:build linux

package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseProcStat(t *testing.T) {
	// The program name holds spaces and parentheses on purpose.
	line := "1234 (my (odd) prog) S 1 1234 1234 0 -1 4194560 100 0 0 0 " +
		"250 50 0 0 20 0 9 0 7777 123456789 4321 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n"
	ps, err := parseProcStat(line)
	if err != nil {
		t.Fatal(err)
	}
	if ps.utime != 250 || ps.stime != 50 || ps.startTicks != 7777 || ps.rssPages != 4321 {
		t.Fatalf("parsed %+v", ps)
	}
}

func TestParseProcStatRejectsBadInput(t *testing.T) {
	for _, s := range []string{
		"",
		"1234 no parentheses S 1",
		"1234 (x) S 1 2 3",
		"1234 (x) S 1 1234 1234 0 -1 4194560 100 0 0 0 abc 50 0 0 20 0 9 0 7777 1 4321",
		"1234 (x) S 1 1234 1234 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 9 0 7777 1 -5",
	} {
		if _, err := parseProcStat(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestParseBootTime(t *testing.T) {
	got, ok := parseBootTime("cpu  1 2 3\nbtime 1700000000\nprocesses 5\n")
	if !ok || got != 1700000000 {
		t.Fatalf("got %v %v", got, ok)
	}
	if _, ok := parseBootTime("cpu 1 2 3\n"); ok {
		t.Fatal("found a btime that is not there")
	}
	if _, ok := parseBootTime("btime xyz\n"); ok {
		t.Fatal("accepted a bad btime")
	}
}

func TestCountFDsTracksOpenFiles(t *testing.T) {
	before, ok := countFDs("/proc/self/fd")
	if !ok {
		t.Skip("/proc/self/fd not readable")
	}
	var files []*os.File
	for i := 0; i < 10; i++ {
		f, err := os.Open(filepath.Join(t.TempDir(), ".."))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	after, _ := countFDs("/proc/self/fd")
	for _, f := range files {
		f.Close()
	}
	if after-before != 10 {
		t.Fatalf("before %d, after opening 10 files %d", before, after)
	}
	if _, ok := countFDs("/proc/self/no-such-dir"); ok {
		t.Fatal("counted a missing directory")
	}
}
