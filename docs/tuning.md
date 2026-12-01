# Performance tuning

LOTUS needs little tuning. The defaults are safe for a small or medium server. Change one thing at a time and measure; the numbers below are the defaults, not recommendations for your load. The only measurements published so far are in [benchmarks.md](benchmarks.md) (short runs on one machine); do not treat any figure there as capacity.

## Where the settings are

Settings page of the web admin: **Limits** and **Runtime** (and compression). Limits are applied after a restart, runtime and compression at once. By hand: the `limits`, `runtime` and `compression` blocks.

## Limits (restart needed)

| Setting | Default | Notes |
|---|---|---|
| `max_connections` | 10000 | all clients together; a connection over the limit is closed at once |
| `max_connections_per_ip` | none | per client address (IPv6 per /64); connections from `trusted_proxies` are not counted |
| `max_request_body` | 10mib | raise it for sites that take uploads (also check PHP's `upload_max_filesize` and `post_max_size`) |
| `max_header_bytes` | 64kib | |
| `header_timeout` | 15s | time to send the request headers; lower it against slow-header attacks |
| `read_timeout`, `write_timeout` | 60s | |
| `idle_timeout` | 120s | a keep-alive connection waits this long |

Raise `max_connections` only together with the operating system's open-file limit. The systemd unit sets `LimitNOFILE=1048576`; on other systems check `ulimit -n`. A very long `idle_timeout` keeps connections open and uses memory.

Rate limits (`rate_limit`, per site or route) protect login pages and APIs: [architecture/limits.md](architecture/limits.md).

## Runtime

| Setting | Default | Notes |
|---|---|---|
| `max_procs` | auto (all CPUs) | lower it on a shared machine, or in a container with a CPU quota (set it to the quota) |
| `memory_limit` | none | a soft limit for the Go memory; set it a little below the memory you can give LOTUS (the cache counts) |

## Compression

Compression costs CPU. Static files can be served from precompressed `.br`, `.zst` and `.gz` copies next to the original (made at deploy time), which costs nothing at request time. Dynamic responses (PHP, proxy) are compressed on the fly; turn compression off for a site whose proxy backend already compresses. See [architecture/compression.md](architecture/compression.md).

## Cache

A cache zone keeps responses in memory (`max_size`, default 64mib; entries over `max_entry_size` are not stored). A route that runs PHP or proxies can use one; a request with a session cookie is never served from it. A hit ratio on the Cache page that stays low usually means cookies, `Vary`, or a TTL that is too short. See [architecture/cache.md](architecture/cache.md).

## PHP pools

A managed pool starts a number of `php-cgi` processes (1 to 64). Each handles one request at a time, so the number is the PHP concurrency. A guide: processes ≈ the number of requests that should run PHP at the same moment, limited by memory (`memory_limit` of PHP times processes must fit in RAM). `max_requests` (default 500) replaces a process after that many requests, which contains memory leaks. A busy pool makes requests wait up to the pool's `timeout`. On Linux with PHP-FPM, size FPM's own pool (`pm.max_children`) instead. See [architecture/php.md](architecture/php.md).

## Reverse proxy and load balancing

Connections to a backend are kept alive and reused. `connect_timeout` and `response_timeout` decide how long a slow backend holds a request. With several servers, use `least_conn` for requests of very different length and `round_robin` for even ones; use `ip_hash` or `uri_hash` only when the application needs the same client or path to reach the same server. Turn health checks on (the default for groups made in the admin) so a dead server leaves the rotation. See [architecture/proxy.md](architecture/proxy.md).

## The operating system

- Open files: see above.
- Network: on a busy server check the connection backlog (`net.core.somaxconn`) and the ephemeral port range if LOTUS proxies a very large number of short connections.
- Windows: small static files are slower than on Linux because of the platform's file-system cost (antivirus); excluding the web directory from real-time scanning helps, at your own risk.
- HTTP/3 needs UDP on the listener's port to be open in the firewall.

## Measure

`make bench` runs the benchmark tool ([benchmarks.md](benchmarks.md)); it compares one build with another on one machine. For your own site use a load tool on **another** machine (`wrk`, `oha`, `k6`), watch the Traffic page and the metrics ([architecture/metrics.md](architecture/metrics.md)), and change one setting per run.
