// Command soak runs a lotus program under a steady mixed load for a long time
// and fails if its goroutines, resident memory, open file descriptors or heap
// keep growing (docs/soak-test.md describes the method and its limits).
//
//	go build -o bin/lotus ./cmd/lotus
//	go run ./tools/soak -lotus bin/lotus                  # 72 hours
//	go run ./tools/soak -lotus bin/lotus -duration 10m -interval 5s   # a short check
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// Report is the whole run, written with -json.
type Report struct {
	OS         string    `json:"os"`
	Arch       string    `json:"arch"`
	CPUs       int       `json:"cpus"`
	Go         string    `json:"go"`
	Workers    int       `json:"workers"`
	PlannedS   float64   `json:"planned_seconds"`
	RanS       float64   `json:"ran_seconds"`
	Requests   int64     `json:"requests"`
	Errors     int64     `json:"errors"`
	Scrapes    int       `json:"scrapes"`
	ScrapeFail int       `json:"scrape_failures"`
	Reloads    int       `json:"reloads"`
	Problems   []string  `json:"problems,omitempty"`
	Verdicts   []Verdict `json:"verdicts"`
	Samples    []Sample  `json:"samples"`
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("soak", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lotus := fs.String("lotus", "", "the lotus program to run (required)")
	duration := fs.Duration("duration", 72*time.Hour, "how long to run")
	interval := fs.Duration("interval", time.Minute, "time between two scrapes of /metrics")
	workers := fs.Int("connections", 32, "simultaneous load workers")
	reloadEvery := fs.Duration("reload-every", 10*time.Minute, "reload the configuration this often (0 = never)")
	jsonOut := fs.String("json", "", "write the report, with every sample, to this file")
	minPoints := fs.Int("min-samples", 10, "samples needed in the second half; fewer is an invalid run, not a pass")
	minWindow := fs.Duration("min-window", time.Hour, "the second half must span at least this long; a shorter run is inconclusive (exit code 3), not a pass or a fail")
	maxGor := fs.Float64("max-goroutine-growth", 2, "goroutines per hour")
	maxRSS := fs.Float64("max-rss-growth", 8, "resident memory, MiB per hour")
	maxFD := fs.Float64("max-fd-growth", 1, "open file descriptors per hour")
	maxHeap := fs.Float64("max-heap-growth", 4, "heap in use, MiB per hour")
	maxErr := fs.Float64("max-error-rate", 0.01, "fraction of requests that may fail")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *lotus == "" {
		fmt.Fprintln(stderr, "soak: -lotus is required (build it first: go build -o bin/lotus ./cmd/lotus)")
		return 1
	}
	if *duration <= 0 || *interval <= 0 || *workers < 1 || *minPoints < 2 || *reloadEvery < 0 || *minWindow < 0 {
		fmt.Fprintln(stderr, "soak: duration, interval, connections and min-samples must be positive")
		return 1
	}
	if *duration/(*interval) < time.Duration(2**minPoints) {
		fmt.Fprintf(stderr, "soak: %v with a scrape every %v gives too few samples for -min-samples %d (the second half is judged)\n", *duration, *interval, *minPoints)
		return 1
	}
	for name, v := range map[string]float64{"max-goroutine-growth": *maxGor, "max-rss-growth": *maxRSS, "max-fd-growth": *maxFD, "max-heap-growth": *maxHeap, "max-error-rate": *maxErr} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			fmt.Fprintf(stderr, "soak: -%s must be a number\n", name)
			return 1
		}
	}
	exe, err := filepath.Abs(*lotus)
	if err == nil && runtime.GOOS == "windows" && filepath.Ext(exe) == "" {
		// make builds bin/lotus; Windows names the program lotus.exe.
		if _, serr := os.Stat(exe + ".exe"); serr == nil {
			exe += ".exe"
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	e, err := startEnv(ctx, exe)
	if err != nil {
		fmt.Fprintln(stderr, "soak:", err)
		return 1
	}
	defer e.stop()

	rep := Report{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Go: runtime.Version(), Workers: *workers, PlannedS: duration.Seconds()}
	problem := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		rep.Problems = append(rep.Problems, msg)
		fmt.Fprintln(stderr, "soak:", msg)
	}

	runCtx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	var ld load
	ld.start(runCtx, e.baseURL, *workers)

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	start := time.Now()
	var firstStart float64
	haveStart := false
	died := false
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	var reloadC <-chan time.Time
	if *reloadEvery > 0 {
		rt := time.NewTicker(*reloadEvery)
		defer rt.Stop()
		reloadC = rt.C
	}

	// one scrape, now
	sample := func() {
		rep.Scrapes++
		vals, err := scrape(runCtx, client, e.metricsURL)
		if runCtx.Err() != nil {
			// The load stopped (or the run was interrupted) during the scrape:
			// the figures may show the connections closing. Drop it, and do not
			// count it as a failed scrape.
			rep.Scrapes--
			return
		}
		if err != nil {
			rep.ScrapeFail++
			fmt.Fprintf(stderr, "soak: scrape failed: %v\n", err)
			return
		}
		if st, ok := vals["process_start_time_seconds"]; ok {
			if !haveStart {
				firstStart, haveStart = st, true
			} else if st != firstStart {
				problem("the server restarted during the run (start time changed): the figures are not one process's")
				firstStart = st
			}
		}
		rep.Samples = append(rep.Samples, Sample{Elapsed: time.Since(start).Seconds(), Values: vals})
	}
	sample()
	fmt.Fprintf(stdout, "soak: %s for %v, %d workers, a scrape every %v\n", exe, *duration, *workers, *interval)

loop:
	for {
		select {
		case <-runCtx.Done():
			break loop
		case err := <-e.exited:
			e.exited <- err
			problem("the server stopped during the run: %v", err)
			died = true
			cancel()
			break loop
		case <-tick.C:
			if runCtx.Err() != nil {
				break loop // the load has stopped: a sample now would show the connections closing
			}
			sample()
			if n := len(rep.Samples); n > 0 && n%10 == 0 {
				last := rep.Samples[n-1]
				fmt.Fprintf(stdout, "  %8s  requests %d, errors %d, goroutines %.0f, rss %.1f MiB, fds %.0f\n",
					time.Since(start).Round(time.Second), ld.requests.Load(), ld.errors.Load(),
					last.Values["go_goroutines"], last.Values["process_resident_memory_bytes"]/(1<<20), last.Values["process_open_fds"])
			}
		case <-reloadC:
			rep.Reloads++
			if err := e.reload(runCtx); err != nil && runCtx.Err() == nil {
				problem("%v", err)
			}
		}
	}
	cancel()
	ld.wait()
	rep.RanS = time.Since(start).Seconds()
	rep.Requests, rep.Errors = ld.requests.Load(), ld.errors.Load()

	interrupted := ctx.Err() != nil
	if interrupted {
		problem("interrupted after %v of %v: judged on what was measured", time.Since(start).Round(time.Second), *duration)
	}
	// A server that ended without being stopped is a failure however the figures look.
	if !died {
		select {
		case err := <-e.exited:
			e.exited <- err
			problem("the server stopped during the run: %v", err)
		default:
		}
	}
	if rep.Requests == 0 {
		problem("no request was sent")
	} else if rate := float64(rep.Errors) / float64(rep.Requests); rate > *maxErr {
		problem("%d of %d requests failed (%.2f%%, limit %.2f%%)", rep.Errors, rep.Requests, rate*100, *maxErr*100)
	}
	// Holes in the evidence, at the end as well: samples that stop early would
	// move the judged half backwards and leave the end of the run unwatched.
	allowedGap := math.Max(5*interval.Seconds(), 30)
	maxGap, prev := 0.0, 0.0
	for _, sm := range rep.Samples {
		maxGap, prev = math.Max(maxGap, sm.Elapsed-prev), sm.Elapsed
	}
	maxGap = math.Max(maxGap, rep.RanS-prev)
	if maxGap > allowedGap {
		problem("no sample for %.0f s at one point of the run (limit %.0f s): the judged window has a hole", maxGap, allowedGap)
	}
	if rep.ScrapeFail*10 > rep.Scrapes {
		problem("%d of %d scrapes failed", rep.ScrapeFail, rep.Scrapes)
	}

	// Linux and Windows report the process_* series; if they are missing there
	// the run is invalid, not skipped.
	hasProc := runtime.GOOS == "linux" || runtime.GOOS == "windows"
	rep.Verdicts = Evaluate(rep.Samples, []Limit{
		{Metric: "go_goroutines", Label: "goroutines", PerHour: *maxGor, Unit: "per hour", Scale: 1, Required: true},
		{Metric: "process_resident_memory_bytes", Label: "resident memory", PerHour: *maxRSS, Unit: "MiB per hour", Scale: 1.0 / (1 << 20), Required: hasProc},
		{Metric: "process_open_fds", Label: "open descriptors", PerHour: *maxFD, Unit: "per hour", Scale: 1, Required: hasProc},
		{Metric: "go_memstats_heap_inuse_bytes", Label: "heap in use", PerHour: *maxHeap, Unit: "MiB per hour", Scale: 1.0 / (1 << 20), Required: true},
	}, *minPoints, minWindow.Seconds(), allowedGap, rep.RanS)

	code := 0
	fmt.Fprintf(stdout, "\nran %v: %d requests (%d failed), %d reloads, %d samples\n", time.Duration(rep.RanS*float64(time.Second)).Round(time.Second), rep.Requests, rep.Errors, rep.Reloads, len(rep.Samples))
	fmt.Fprintf(stdout, "%-18s %-8s %14s %14s %10s %10s\n", "series", "result", "growth/hour", "limit/hour", "first", "last")
	for _, v := range rep.Verdicts {
		fmt.Fprintf(stdout, "%-18s %-8s %14.2f %14.2f %10.1f %10.1f  %s\n", v.Metric, v.Status, v.SlopePerHour, v.LimitPerHour, v.First, v.Last, v.Unit)
		if v.Note != "" {
			fmt.Fprintf(stdout, "    %s\n", v.Note)
		}
		if v.Status == "fail" || v.Status == "invalid" {
			code = 2
		}
		if v.Status == "inconclusive" && code == 0 {
			code = 3
		}
	}
	if len(rep.Problems) > 0 {
		code = 2
	}
	// Nothing was judged: that is not a pass.
	judged := 0
	for _, v := range rep.Verdicts {
		if v.Status == "pass" || v.Status == "fail" {
			judged++
		}
	}
	if judged == 0 && code == 0 {
		fmt.Fprintln(stderr, "soak: no series could be judged")
		code = 2
	}
	switch code {
	case 0:
		fmt.Fprintln(stdout, "PASS")
	case 3:
		fmt.Fprintln(stdout, "INCONCLUSIVE: the run was too short to judge growth (not a pass)")
	default:
		fmt.Fprintln(stdout, "FAIL")
	}
	if *jsonOut != "" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := os.WriteFile(*jsonOut, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return code
}
