# The soak test

A long run under steady load that fails when the server leaks: goroutines, memory or file descriptors that keep growing. It is the "72-hour soak" of spec §15.5 and checklist row 20. `tools/soak` is the runner.

## Run it

```sh
go build -o bin/lotus ./cmd/lotus
make soak                              # 72 hours, writes soak-result.json
make soak SOAK_DURATION=3h SOAK_INTERVAL=30s   # a shorter look
go build -o bin/soak ./tools/soak
bin/soak -lotus bin/lotus -duration 24h -interval 30s     # exit code: 0 pass, 2 fail, 3 inconclusive
```

The runner makes a temporary directory with a small site, a stub backend and a configuration with a loopback metrics listener, starts the `lotus` program you name, and removes everything when it ends. It needs no root and no network. Stop it early with Ctrl-C: it then reports what it measured, and the run counts as failed (it did not run as long as planned).

Flags: `-duration` (72h), `-interval` between scrapes (1m), `-connections` load workers (32), `-reload-every` (10m, 0 = never), `-json FILE` (the report with every sample), `-min-samples` (10), `-min-window` (1h), and the limits below.

Exit codes: 0 pass, 2 fail, 3 inconclusive (too short to judge), 1 bad arguments or the server did not start. Ctrl-C and SIGTERM stop the run cleanly (the server and the temporary files are removed).

## What it does

- **Load.** The workers cycle through ten kinds of request: a fixed answer, static files of 1 KiB and 256 KiB, a gzip-compressed text file, a proxied answer, two cached answers whose entries expire every 5 s (so the cache fills and evicts all the time), a conditional request, a range request and a 404. A quarter of the workers open a new connection for every request, the others keep theirs. The runner keeps only counters, so it does not grow either.
- **Reloads.** Every `-reload-every` the runner runs `lotus reload`, as an operator does, so a leak per reload shows up too (the generation of upstreams, caches and listeners is rebuilt each time).
- **Scrapes.** Every `-interval` it reads `/metrics`: `go_goroutines`, `go_memstats_heap_inuse_bytes`, `process_resident_memory_bytes`, `process_open_fds` and `process_start_time_seconds` (see [metrics](architecture/metrics.md)).

## How it decides

The first half of the run is **warm-up** and is ignored: caches fill, the heap finds its size, the GC settles. A straight line is fitted (least squares, on the real time of each sample) through the second half, and its slope is the growth per hour. A series fails when its slope is above its limit.

| Series | Default limit |
|---|---|
| goroutines | 2 per hour |
| resident memory | 8 MiB per hour |
| open descriptors | 1 per hour |
| heap in use | 4 MiB per hour |

The limits are a first guess (see "Calibration"). Over 72 hours the second half is 36 hours, so 2 goroutines an hour is at most about 72 more goroutines by the end: a real leak per request or per reload is far larger than that.

**A run is inconclusive** (exit code 3) when the judged second half spans less than `-min-window` (1 hour by default, so a run needs at least 2 hours): a flat server and a leaking one look alike over a few minutes, because the noise of a busy server (tens of goroutines, several MiB) is far larger than any limit once it is extrapolated to an hour. It is never reported as a pass.

**A run fails** (exit code 2) when any series fails, when a series has too few samples in the second half (`invalid`: holes prove nothing), when a series that Linux and Windows must report (the Go figures everywhere, the `process_*` ones on those two) never appears, when more than 1% of requests fail (`-max-error-rate`), when more than a tenth of the scrapes fail or any stretch longer than five intervals (at least 30 s) has no sample, for all series together or for one of them (also at the end), when the server stops or restarts (its start time changes), when a reload fails, when the run is interrupted, or when no series could be judged. On FreeBSD and macOS the `process_*` series are `skipped` (the server does not have them there); if nothing is left to judge the run fails. The last sample is the last one taken while the load runs: closing the workers' connections at the end would show as a drop and could hide a leak.

## Limits of this test

- **Short runs say nothing.** A few minutes extrapolated to an hour is dominated by start-up and noise: see the measurements below. Use `-duration` of hours for a verdict. The tool refuses a run that gives fewer than twice `-min-samples` samples and calls one with a short window inconclusive.
- **It watches growth, not speed.** Latency and throughput are `tools/bench`.
- **One load shape, loopback, HTTP/1.1 and plain HTTP.** No TLS, HTTP/2, HTTP/3, PHP, WebSocket or ACME traffic, and no slow or hostile clients. Those paths can leak without this test seeing it.
- **Memory the process does not own is not seen.** Only the server process is measured, not the PHP processes it manages.
- **A straight line.** A leak that only happens after many hours, or a step (a cache that is allowed to fill late), can pass; a harmless slow staircase can fail. Read the JSON samples when a verdict is in doubt.
- **The limits are not calibrated on a full run yet** (see below).

## Calibration

The defaults are guesses. The noise seen in the 8-minute run (goroutines ±15, descriptors ±20) gives, if the noise were independent between samples, a standard error of the slope of about 0.02 per hour over a 36-hour window of 2,160 samples, far below the limits, but only a full run shows whether the real server drifts (the heap's sawtooth, the cache filling late). Change a limit with its flag and note the value in the release notes.

## Measurements

| Date | Platform | Duration | Result |
|---|---|---|---|
| 2026-12-20 | Linux (native), Go 1.27 | 90 s, plumbing check | 2.08 million requests, 0 errors, 5 reloads. Resident memory read as +255 MiB/h (start-up) |
| 2026-12-20 | same | 8 min, scrape every 5 s, reload every 60 s | 10.8 million requests, 0 errors, 7 reloads. Goroutines moved between 60 and 91, descriptors between 30 and 72, RSS between 46 and 50 MiB, heap in use 22 to 25 MiB: flat, but the 4-minute window extrapolated to +111 goroutines/h and +73 descriptors/h. That is why short runs are inconclusive now |

The first 72-hour run has **not** been made.
