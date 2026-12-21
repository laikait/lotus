package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// watched lists the series that are read from every scrape.
var watched = []string{
	"go_goroutines",
	"go_memstats_heap_inuse_bytes",
	"process_resident_memory_bytes",
	"process_open_fds",
	"process_start_time_seconds",
}

// ParseMetrics reads the series without labels that the soak test watches
// from Prometheus text. Lines it does not know are ignored; a value that is
// not a number is an error, so a broken endpoint is not read as "no growth".
func ParseMetrics(r io.Reader) (map[string]float64, error) {
	want := map[string]bool{}
	for _, n := range watched {
		want[n] = true
	}
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		name, rest, ok := strings.Cut(line, " ")
		if !ok || !want[name] {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return nil, fmt.Errorf("no value for %s", name)
		}
		v, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		out[name] = v
	}
	return out, sc.Err()
}

// scrape fetches and parses the metrics endpoint once.
func scrape(ctx context.Context, client *http.Client, url string) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("metrics answered %s", resp.Status)
	}
	return ParseMetrics(resp.Body)
}
