//go:build linux

package server

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// procClockTicks is USER_HZ: the unit of the times in /proc/PID/stat. The
// kernel exports them in units of 1/100 s on every Linux architecture, whatever
// its internal tick rate (it is what sysconf(_SC_CLK_TCK) returns).
const procClockTicks = 100

// readProcess reads /proc/self. A figure that cannot be read is left out.
func readProcess() processStats {
	var st processStats
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return st
	}
	ps, err := parseProcStat(string(data))
	if err != nil {
		return st
	}
	pageSize := float64(os.Getpagesize())
	st.ResidentBytes, st.HasResident = float64(ps.rssPages)*pageSize, true
	st.CPUSeconds, st.HasCPU = float64(ps.utime+ps.stime)/procClockTicks, true
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		if btime, ok := parseBootTime(string(b)); ok {
			st.StartTimeSeconds, st.HasStartTime = float64(btime)+float64(ps.startTicks)/procClockTicks, true
		}
	}
	if n, ok := countFDs("/proc/self/fd"); ok {
		st.OpenFDs, st.HasOpenFDs = float64(n), true
	}
	return st
}

type procStat struct {
	utime, stime, startTicks uint64
	rssPages                 int64
}

// parseProcStat reads the line of /proc/PID/stat. The second field is the
// program name in parentheses and may itself contain spaces and parentheses,
// so the fields are counted from the last ")".
func parseProcStat(s string) (procStat, error) {
	var ps procStat
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return ps, errors.New("no program name in stat")
	}
	f := strings.Fields(s[end+1:])
	// f[0] is field 3 (state); utime is field 14, stime 15, starttime 22,
	// rss 24 (1-based, proc(5)).
	const rssIdx = 24 - 3
	if len(f) <= rssIdx {
		return ps, errors.New("stat line is too short")
	}
	var err error
	if ps.utime, err = strconv.ParseUint(f[14-3], 10, 64); err != nil {
		return ps, err
	}
	if ps.stime, err = strconv.ParseUint(f[15-3], 10, 64); err != nil {
		return ps, err
	}
	if ps.startTicks, err = strconv.ParseUint(f[22-3], 10, 64); err != nil {
		return ps, err
	}
	if ps.rssPages, err = strconv.ParseInt(f[rssIdx], 10, 64); err != nil {
		return ps, err
	}
	if ps.rssPages < 0 {
		return ps, errors.New("negative rss")
	}
	return ps, nil
}

// parseBootTime returns the "btime" line of /proc/stat: when the machine
// started, in seconds since the epoch.
func parseBootTime(s string) (uint64, bool) {
	for _, line := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// countFDs counts the entries of a directory of descriptors. Listing the
// directory opens one descriptor of its own, which is not counted.
func countFDs(dir string) (int, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return 0, false
	}
	n := len(names) - 1
	if n < 0 {
		n = 0
	}
	return n, true
}
