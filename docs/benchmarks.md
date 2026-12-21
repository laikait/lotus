# Benchmarks: method and limits

**Status:** the harness exists (`tools/bench`). Published results and the CI regression gate do not yet; see "What is not here".

```text
make bench                                    # builds bin/lotus, runs every scenario for 5 s each
go run ./tools/bench -lotus bin/lotus -only ping,proxy -duration 10s -connections 128
go run ./tools/bench -lotus bin/lotus -json mine.json                      # keep the result
go run ./tools/bench -lotus bin/lotus -baseline mine.json                  # later: fail on a regression
```

## What it measures

The tool starts the `lotus` program you give it (so you measure the binary you would ship, not a test build), a stub backend that answers 1 KiB, and writes the files below. For each scenario, N connections each send one request after the other (a *closed loop*: a new request goes out when the last answer has been read completely) for a warm-up of 1 s that is not counted, then for the measured time.

| Scenario | Request | What it shows |
|---|---|---|
| `ping` | `GET /ping`, a route that returns `ok` | the cost of the server itself: accept, parse, route, write |
| `static-1k` | a 1 KiB file | the static path: path resolution, open, headers, send |
| `static-100k` | a 100 KiB file that does not compress | throughput of large files |
| `static-gzip` | a 100 KiB text file with `Accept-Encoding: gzip` | on-the-fly compression |
| `proxy` | a proxied 1 KiB answer | the proxy path, with a keep-alive connection to the backend |
| `proxy-cached` | the same answer, served from the response cache | the cache hit path |
| `tls-ping` | `GET /ping` over TLS 1.3 and HTTP/1.1, connections reused | the cost of encryption on a warm connection |
| `tls-handshake` | the same, a new connection and handshake for every request | the cost of a handshake (a self-signed ECDSA P-256 certificate) |
| `h2-ping` | the same over HTTP/2 | one connection carries all workers' requests as streams: HTTP/2's framing cost, and no connection-per-worker parallelism |
| `h2-static-100k` | a 100 KiB file over HTTP/2 | large bodies through HTTP/2 flow control |
| `php-fcgi` | `GET /hello.php`, answered by a FastCGI stub in the bench process (1 KiB) | LOTUS's FastCGI side: script lookup, parameters, connection to the backend. **Not PHP**: real PHP is slower and varies with the application |
| `h3-ping` | the same over HTTP/3 (QUIC over UDP, one connection) | HTTP/3's cost; the client is quic-go, so client CPU is part of the number |
| `h3-static-100k` | a 100 KiB file over HTTP/3 | large bodies over QUIC |
| `not-found` | a 404 | the error path |

The TLS scenarios talk to a second site (`secure.bench.test`, manual certificate made at start) on a loopback https listener; the client does not verify the certificate. A TLS or HTTP/2 scenario whose answer did not come over TLS, or not over HTTP/2 (or HTTP/3) when it should, counts as failed. Client and server share the machine's CPUs, and Go's HTTP/2 client is itself a cost; compare runs of the same scenario, not scenarios with each other. The HTTP/3 scenarios use the quic-go client against the same port number over UDP; its CPU use is part of the number.
Per scenario it reports requests per second, latency percentiles (p50, p90, p99, max) measured from sending the request to reading the last byte of the body, and megabytes per second of body. A scenario with any failed request (connection errors, 5xx, an unexpected 4xx) is marked and the run exits with 2: its numbers say nothing.

`-json` writes the results with the machine description (OS, architecture, CPU count, Go version, LOTUS version). `-baseline file` compares a run with such a file and exits with 3 if a scenario got more than `-max-rps-drop` percent (default 25) fewer requests per second or more than `-max-p99-rise` percent (default 50) higher p99. Runs from different machines are not compared at all.

## How to read the numbers

- **The load generator runs on the same machine.** It uses CPU that the server could use, and Go's HTTP client is not the fastest there is. Numbers are for comparing one LOTUS build with another on one machine, not for comparing LOTUS with other servers, and not absolute capacity. A fair comparison with Nginx or Caddy means running them with equivalent configuration, on a separate load machine, with a tool such as `wrk2` or `oha`: that is a separate, later exercise and the methodology for it will be written then.
- **Loopback, one connection pool, no TLS, HTTP/1.1.** TLS, HTTP/2 and HTTP/3 are not measured yet.
- **A closed loop hides queueing.** When the server stalls, the clients stall too, so the reported p99 is lower than what users with independent arrivals would see (the "coordinated omission" problem). Treat latencies as relative.
- **Short runs are noisy.** Use 10 s or more and run more than once; differences below roughly 10% are noise on a desktop. Close other programs. On laptops, plug in and disable power saving.
- **Timer resolution:** on Windows the clock has a coarse tick, so very small latencies read as 0.

## First observation (not a published result)

On the development machine, one run of 2–3 seconds per scenario showed these requests per second (32 connections):

| Scenario | Windows 11 | Linux (WSL2 Ubuntu, same machine) |
|---|---|---|
| ping | 25,900 | 17,100 |
| static-1k | 4,000 | 15,300 |
| proxy | 9,000 | 7,300 |
| proxy-cached | 19,900 | 23,100 |
| not-found | 15,100 | 24,200 |

The one number worth acting on was `static-1k` on Windows, about a fifth of `ping` and a quarter of Linux: a small static file was slower than a proxied request.

**What the profile showed.** Almost all of the time of a small-file request on Windows is in system calls: closing a file handle (about half), reading, and the per-component `Lstat` of the path check. That is the cost of the platform (very likely antivirus scanning on open and close), and Go's own `http.FileServer` pays it too: on the same machine it needs about 166 µs per request in `internal/staticfiles`' benchmark, where LOTUS needed about 238 µs.

**What was fixed.** Resolving a path made four file-system calls where three are needed: the final `Stat` repeated what the walk had already learned. Dropping it cut `fspath.Open` from about 198 µs to 87 µs and the request from about 238 µs to about 180 µs, within about 10% of the standard library's handler. The safety checks are unchanged: every component is still looked at with `Lstat`, and the opened file is still checked for being a regular file or a directory (the check that matters for a swap between the look and the open).

**What is left.** The remaining cost is the platform's. Linux is not affected. Reducing it further would need an open-file cache like Nginx's `open_file_cache`, which trades freshness and some of the symlink guarantees for speed; that is a decision for later, not a fix. Use `go test ./internal/fspath ./internal/staticfiles -bench .` to see the numbers on another machine.

These runs were short and on a shared machine; they are a starting point, not a result to quote.

## Memory per idle connection

After the scenarios, on Linux, the tool starts a fresh server for each of two runs (plain HTTP and TLS), opens 8,000 connections (`-idle N`; `0` turns it off), sends one request on each, keeps them open and idle, and compares the server's resident memory (`VmRSS`) before and after. It checks that the server did not close the connections. First look on a shared machine: about 13 KiB per plain connection and about 32 KiB per TLS connection. These are resident-memory figures, so they include slack from the Go garbage collector; with a few thousand connections or fewer that slack is larger than the signal, which is why the default is high. The results go into the JSON file under `memory`; they are not compared with a baseline yet.

## What is not here

- A published results page for a fixed reference machine (needs a dedicated machine and a procedure for it).
- A CI gate. CI runners are shared and noisy; a gate with the 25% and 50% limits would fail at random. It needs either a self-hosted runner or a longer, repeated measurement with a statistical test. Until then `-baseline` is a local tool.
- WebSocket scenarios, HTTP/3 loss or migration, real PHP (the `php-fcgi` scenario uses a stub), and many connections that are *busy* at once.
- Memory and GC measurements (`GOMEMLIMIT`, cache size against pause times), which the spec asks for in §13.2.
