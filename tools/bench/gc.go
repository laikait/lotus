package main

import (
	"bufio"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// gcSample is what the server's metrics say about garbage collection.
type gcSample struct{ cycles, pauseSeconds, maxSeconds float64 }

// scrapeGC reads go_gc_cycles_total, go_gc_pause_seconds_total and go_gc_pause_max_seconds.
func scrapeGC(url string) (gcSample, bool) {
	var g gcSample
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return g, false
	}
	defer resp.Body.Close()
	found := 0
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		name, val, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err != nil {
			continue
		}
		switch name {
		case "go_gc_cycles_total":
			g.cycles, found = v, found+1
		case "go_gc_pause_seconds_total":
			g.pauseSeconds, found = v, found+1
		case "go_gc_pause_max_seconds":
			g.maxSeconds, found = v, found+1
		}
	}
	return g, found == 3
}

// delta gives the cycles of the scenario, the average pause in milliseconds and the longest recent pause.
func (before gcSample) delta(after gcSample) (cycles int, avgMs, maxMs float64) {
	n := after.cycles - before.cycles
	if n <= 0 {
		return 0, 0, after.maxSeconds * 1000
	}
	return int(n), (after.pauseSeconds - before.pauseSeconds) / n * 1000, after.maxSeconds * 1000
}
