# Response cache

Status: built for routes that proxy (`proxy`) or run PHP (`php`), with an optional disk
tier (2026-12-20, "The disk tier" below). Not built: background revalidation (`stale-while-revalidate`), revalidating a stale entry
with the backend (`If-None-Match`), purge by tag, a custom cache key, caching of
static files (the operating system already caches those), sharing a cache between
LOTUS processes.

A cache keeps a copy of a response and sends it again to the next visitor who asks
for the same URL, so the backend (an application server, or PHP) does the work once.
It is the difference between a WordPress site that falls over at a few dozen
visitors a second and one that serves thousands from memory.

## Configuration

A **zone** is a memory budget, and with `path` also a folder on disk. It belongs to the server (only an administrator can
define one). A route uses a zone by naming it.

```
server {
    cache "pages" {
        max_size 256mib            # default 64mib
        max_entry_size 4mib        # default 1mib
        path "/var/cache/lotus/pages"   # optional: keep a copy on disk
        disk_max_size 10gib             # required with path
    }

    site "example.com" {
        route "/blog/" {
            proxy "app"
            cache "pages" {
                ttl 5m                       # for responses that give no lifetime of their own
                negative_ttl 30s             # the same for 404 and 410 (default: not kept)
                stale_if_error 1h            # serve an old copy when the backend fails
                revalidate 1h                # ask the backend "has it changed?" instead of fetching in full
                stale_while_revalidate 30s   # serve the old copy at once, refresh in the background
                lock_timeout 5s              # one request fetches, the others wait
                bypass_cookies [ "wordpress_logged_in_*", "PHPSESSID" ]
            }
        }
    }
}
```

See `configs/examples/cache.conf` for a commented configuration. `cache` is an error in a route that has no `proxy` and no `php`: only what a backend
produced is kept.

| Directive | Default | Meaning |
|---|---|---|
| `max_size` | `64mib` | Memory for the zone's bodies, headers and bookkeeping, together with responses that are being copied. When it is full the least recently used entries go. |
| `max_entry_size` | `1mib` | Largest body that is kept. Bigger responses are passed on and not stored. Can't exceed `max_size`. |
| `path` | none | A folder for the disk tier (see below). A relative path is taken from the main configuration file's folder. Every zone needs a folder of its own, and none may lie inside another's. |
| `disk_max_size` | none | The most disk space the zone's files may use. Needed with `path` and the other way round. Can't be smaller than `max_entry_size`. |
| `disk_max_entry_size` | `max_entry_size` | Largest body kept on disk. A body above `max_entry_size` and up to this is kept **on disk only** (see "Large responses"). Needs `path`; between `max_entry_size` and `disk_max_size`. |
| `ttl` | `0s` | Lifetime of a response that has none of its own. With `0s`, only responses that say how long they are good for (`max-age`, `s-maxage`, `Expires`) are kept. |
| `negative_ttl` | `0s` | The same for 404 and 410. |
| `stale_if_error` | `0s` | How long past its lifetime an entry may still be served when the backend fails. |
| `stale_while_revalidate` | `0s` | How long past its lifetime an entry is served at once (`X-Cache: STALE`) while a refresh runs in the background. |
| `revalidate` | `0s` | How long past its lifetime an entry that has an `ETag` or `Last-Modified` is kept so the backend can be asked whether it changed (see below). |
| `client_refresh` | `0s` | A visitor's `Cache-Control: no-cache`, `max-age=0` or `Pragma: no-cache` (a hard refresh) on a plain GET goes to the backend (conditionally when the copy has a validator) when the stored copy is at least this old; a younger copy is served. Anyone can send the header, so this is also the most often a URL can be pushed to the backend this way. Off by default. |
| `lock_timeout` | `5s` | How long a request waits for one that is fetching the same URL. `0s` turns waiting off. |
| `bypass_cookies` | `any` | `any`: a request with a cookie never uses the cache. `none`: cookies are ignored. A list: only the named cookies matter (a trailing `*` matches a prefix). |

## Which requests use it

A request uses the cache only when all of this holds:

- it is a `GET` or a `HEAD` (a `HEAD` is answered from a stored `GET`; on a miss it
  goes to the backend and stores nothing);
- it has no `Authorization` header and doesn't ask for an `Upgrade` (WebSocket);
- it has no body;
- `bypass_cookies` doesn't exclude it (by default any `Cookie` header does);
- for a miss to be **stored**, it is a whole-body request: a `Range` request on a miss
  goes to the backend and stores nothing. On a hit, `Range`, `If-None-Match` and
  `If-Modified-Since` are answered from the stored copy (206 and 304).

Other requests pass through: the response carries `X-Cache: BYPASS` when it was the
request that kept it out, and nothing is stored. The client's own `Cache-Control:
no-cache` or `max-age=0` is **ignored**, as it is by Nginx: a visitor must not be able
to make every request reach the backend.

**Writes invalidate.** A successful `POST`, `PUT`, `PATCH` or `DELETE` (status 200 to
399) to a URL removes everything stored for that path (every query string, scheme and
variant), as RFC 9111 section 4.4 asks. Pages that list or show the thing that
changed show it at once. A response whose fetch **began before** such a write (or before
a purge) is not stored when it ends: it may have been made from what the write replaced.

## What is stored

A response is stored only when it can be shared and has a lifetime:

| It is stored | It is never stored |
|---|---|
| status 200, 203, 204, 301, 308 | 206 and other statuses (302, 307, 4xx except below, 5xx) |
| 404 and 410, with `negative_ttl` or their own lifetime | `Cache-Control: private`, `no-store` or `no-cache` (even with field names) |
| lifetime from `s-maxage`, else `max-age`, else `Expires`, else `ttl` | a response with `Set-Cookie` (a session) |
| the entire body (a body cut short by the backend is dropped) | `Vary: *`, or a response that varies on more than six headers |
| a body up to `max_entry_size` | a `Trailer`, a `Content-Range`, `text/event-stream` |
| | a response the client didn't receive in full |

`max-age=0`, a past `Expires`, an invalid lifetime and an `Age` as big as the
lifetime all mean "not fresh", so nothing is stored. Where the backend's headers
disagree (two `max-age` values) the smaller one wins.

A response copied while it streams does not slow the client: the copy is made as the
bytes pass. If it grows past `max_entry_size`, or too many responses are being copied
at once (together they may use at most `max_size`), the copy is dropped and the
response goes on to the client as it would have without a cache.

## The key

Two requests are the same when they have the same **scheme**, **host name** (the
site's, lower case, without a port), **path** and **query string** as the client sent
them, and the same values in the request headers the response names in `Vary`. The
scheme is part of the key because a backend may answer http and https differently (a
redirect to https).

- The key comes from the request as the client sent it, not from what routing made of
  it, so a front controller (`/pretty/url` handled by `index.php`) caches each pretty
  URL separately.
- `Vary: Accept-Encoding` is compared as the set of codings the client accepts, so
  `gzip, br`, `br,gzip` and `br;q=1, gzip;q=0.5` share a copy.
- A URL keeps at most eight variants; the oldest goes when a ninth arrives, so a
  header with endless values can't fill the zone.
- Every site has its own entries even in a shared zone; a page of one site is never
  served for another.

## Freshness and old copies

A fresh entry is served without asking the backend (`X-Cache: HIT`). When it is past
its lifetime the next request goes to the backend (`MISS`) and replaces it.

With `stale_if_error`, an entry stays for that long after its lifetime, and covers for
a backend that fails: a `500`, `502`, `503` or `504` answer, or no answer at all
(connection refused, timeout) on a proxy route. The client gets the old copy with
`X-Cache: STALE` and the log says so. Other statuses (400, 404, 501...) are the
backend's real answer and are passed on. A response with `must-revalidate` is never
served stale. A failure inside PHP's own gateway (FastCGI unreachable) is not covered;
a script that returns a 5xx is.

## Asking the backend: revalidation

With `revalidate`, an entry that has an `ETag` or a `Last-Modified` is kept that long
past its lifetime. The next request sends the backend a conditional request
(`If-None-Match` with the stored `ETag`, `If-Modified-Since` with the stored
`Last-Modified`, replacing any such header of the visitor's). If the backend answers
`304 Not Modified` the stored copy is kept and gets a new lifetime, without the body
travelling again; the visitor gets the stored response with `X-Cache: REVALIDATED`.
If the backend sends a new response (`200`) it replaces the copy as usual (`MISS`).
A backend that ignores conditions simply sends the full response.

The headers of the 304 replace the same headers of the stored response, except those
that describe the body (`Content-Type`, `Content-Encoding`, `Content-Language`,
`Content-Range`, `Vary`) and the per-response ones (`Date`, `Age`, `Content-Length`,
hop-by-hop). The lifetime is worked out again from the merged headers (counting the 304's `Age`, when
the backend is a cache itself), so a 304 with a new `Cache-Control: max-age` changes it;
a 304 that says `no-store` or `private` removes the copy from memory and disk and LOTUS
asks again in full. A 304 that does not match the stored response (a different `ETag`, a
`Set-Cookie`, a changed `Vary`) is not used: LOTUS asks again without conditions. A
response with `must-revalidate` or `s-maxage` is asked about this way but is never
served without asking (see below).

A request that carries conditions of its own (`If-None-Match`, `If-Modified-Since`,
`If-Match`, `If-Unmodified-Since`, `If-Range`) is not revalidated this way: the
visitor's conditions go to the backend unchanged and the response is handled as a
miss. A full answer that varies on other headers than the copy it replaces (a new
`Vary`) replaces that copy; the entry that was looked up is always the one replaced, and
only if it is still the stored one: a response that was stored meanwhile (a request that
missed at the same time) is never overwritten by a slower one.

## Serving the old copy while refreshing

With `stale_while_revalidate`, a GET, a HEAD or a Range request for an entry within that
window past its lifetime is answered at once from the old copy (`X-Cache: STALE`) and
a refresh starts in the background: a conditional request when `revalidate` applies,
otherwise a full one. Only one refresh per URL runs, at most eight run in a zone
(further stale requests are served the old copy and start nothing), and a refresh that
has not finished after a minute is cut. The refresh runs on a copy of the request that
is no longer tied to the visitor (it goes on when the visitor is gone), without a
body and without conditions. If it fails, nothing changes: the copy stays and the next
stale request tries again. A refresh that began before a purge, or before a write to
the URL, is not stored, and it never replaces a copy that was stored after it began.
A visitor's own conditions (`If-None-Match` and so on) are answered from the old copy like
any other stale answer, so a visitor whose ETag matches the old copy gets a 304 and sees
the change on the next request. Responses with `must-revalidate` or `s-maxage` are never served stale (RFC 9111 treats
`s-maxage` as `proxy-revalidate`), neither here nor by `stale_if_error`.

The windows are measured from the end of the lifetime and are read from the current
configuration, so shortening one at a reload takes effect at once; an entry is kept
for the longest window that applied when it was stored, and is removed when that
passes.

## One fetch for many requests

When a popular page expires, hundreds of requests may ask for it in the same
moment. With `lock_timeout` the first goes to the backend and the others wait for its
answer, so the backend sees one request. When the answer is stored they are served
from it (`HIT`). When it can't be stored (private, an error, too big) they are
released as soon as the status is known and each fetches for itself, so one slow
uncacheable page does not queue its visitors. A waiter that has waited
`lock_timeout` goes to the backend without storing. When the backend failed and an
old copy exists, the waiters get that copy.

## The disk tier

With `path` and `disk_max_size`, a zone keeps its responses on disk as well as in memory:

- Every response the memory tier stores is written to a file in the background. The
  client never waits for the write.
- A request looks in memory first, then in the disk index. A response found on disk
  is read back, answered (`X-Cache: HIT`, or `STALE` for a backend failure) and put
  into memory, so the next request is a memory hit. This is what makes a cache of
  more than `max_size` worthwhile, and what keeps it across a restart.
- A restart (or a new binary: `lotus upgrade`) finds the files again. A scan reads
  their descriptions in the background; the server answers at once, and responses are
  found on disk as the scan goes. A file that is past its stale window, damaged,
  not named after what it holds, or too big for `max_entry_size` is deleted by the
  scan. `lotus_cache_disk_scanning` is 1 meanwhile.
- When the files use more than `disk_max_size`, the least recently used go first.
  After a restart, "recently used" is the file's modification time.
- A purge or a write to a URL removes the files too, and counts a response that is in
  both tiers once. Before a purge returns, nothing it matched can be served.
- Only responses that fit `max_entry_size` are kept in memory. A larger one is kept at all
  only with `disk_max_entry_size` (below).

**Large responses.** With `disk_max_entry_size`, a `200` whose body is above `max_entry_size`
and up to that size is kept on disk only:

- Only a response that states its `Content-Length` is kept (a chunked one is passed on).
  The body is copied into a temporary file in the folder's `tmp/` while it is sent to the
  visitor, and written to its final file in the background when it is complete. A body
  that ends early, runs past its length, or is cut off by a purge or a write to the URL
  while it is received is not kept.
- At most 4 such responses are received or waiting to be written at a time; the others
  are passed on. Each needs room for a second copy in the folder while it is written.
- A hit opens the file and streams the body to the visitor, so a large response never
  fills memory. Ranges, `HEAD`, `If-None-Match` and `If-Modified-Since` work as for other
  entries. It is not put into memory.
- It is **not revalidated and never served stale** (`revalidate`, `stale_while_revalidate`
  and `stale_if_error` do not apply): when its lifetime ends the next request fetches it
  again. A visitor's hard refresh with `client_refresh` fetches it again too.
- Its checksum is **not checked** while it is sent (that would read the whole body before
  the first byte). The file's length and its name are checked; a file that fails them is
  deleted and the request goes to the backend. A file damaged inside its body, or one
  rewritten by someone who can write to the folder, is sent as it is.
- A new, larger response replaces a smaller copy of the same URL in memory; a new, smaller
  one replaces the large file as usual.

**A file** is named by the SHA-256 of the key (scheme, host, path, query, the `Vary`
headers and their values) and lives in a sub-folder named by its first two letters:
`ab/ab12....lc`. Nothing a client sent becomes part of a path. A file holds a magic
number, its description (status, headers, times, the key) as JSON, the body, and a
SHA-256 over all of it. A file is written to `tmp/` first and renamed, so a crash
leaves either the old file or the new one. A file that fails any check (length,
checksum, a name that is not the hash of its own key) is deleted and counts as a miss.

**Safety of the folder.** LOTUS creates the folder with mode 0700 and its files with
0600, refuses a folder that is a link, not a folder, or writable by the group or by
others (Linux, FreeBSD, macOS); the scan skips links inside it. On Windows it
takes the folder's permissions: give it to the LOTUS account only. The checksum finds
damage; it cannot tell a rewritten file from the original, so anyone who can write to
the folder can make LOTUS serve what they like. Keep other accounts out of it.

`lotus cache status` shows a second table for such zones. Metrics:

| Series | Type | Meaning |
|---|---|---|
| `lotus_cache_disk_entries{zone}`, `_disk_size_bytes`, `_disk_max_size_bytes` | gauge | files, the space they use, the limit |
| `lotus_cache_disk_hits_total{zone}` | counter | responses sent that were read from a file (a stale file that was not needed because the backend answered is not counted) |
| `lotus_cache_disk_writes_total{zone}` | counter | files written |
| `lotus_cache_disk_dropped_total{zone}` | counter | writes given up: more than 32 MiB waiting, a full queue, or a purge came first (the response was served anyway) |
| `lotus_cache_disk_errors_total{zone}` | counter | writes that failed (full disk, permissions) |
| `lotus_cache_disk_corrupt_total{zone}` | counter | damaged files found and deleted |
| `lotus_cache_disk_evictions_total{zone}` | counter | files deleted to stay within `disk_max_size` |
| `lotus_cache_disk_scanning{zone}` | gauge | 1 while the start-up scan runs |

A reload that changes `disk_max_size` resizes in place (a smaller limit deletes files
at once). A reload that changes `path` opens the new folder before anything is
published (it is not scanned until the new configuration is live); a folder that can't be
used fails the reload with the old configuration still in place, and a reload that fails
for any other reason drops what it prepared: no zone is added, no folder switched. The old
folder's files are left where they are. A folder belongs to one zone at a time: a second
zone naming it, under another spelling or through a link, is refused. Taking `path` out turns the tier off the same way; nothing is
deleted. A zone that is removed from the configuration closes its tier and keeps its
files.

## Compression

Compression (`compression.md`) sits outside the cache: a stored page is kept as the backend
sent it, and each client gets it compressed as it asks. A `Range` request on a hit is
answered from the stored bytes and is not compressed.

## Headers

- `X-Cache: HIT | MISS | STALE | REVALIDATED | BYPASS`. A backend's own `X-Cache` is replaced.
- `Age` on a stored response: seconds since it was made (the backend's own `Age`
  counts).
- Headers the server sets itself (`Server`, the site's `security_headers`) are never
  replaced by stored ones, the same rule as for any proxied response.
- `Date`, `Connection`, `Content-Length` and other hop-by-hop headers are not stored;
  they are made for each response.

## Seeing and emptying it

```
$ lotus cache status
ZONE   ENTRIES  SIZE      LIMIT      HIT RATE  HITS   MISSES  STALE  BYPASS  EVICTED
pages  1204     38.2 MiB  256.0 MiB  93.1%     93110  6890    2      4021    7

$ lotus cache purge --path /blog/hello          # one page, every query string
$ lotus cache purge --prefix /blog/ --host example.com
$ lotus cache purge --all
purged 12 entries
```

`--zone` names the zone and can be left out when there is only one. `--all` must be
written; a purge without `--path`, `--prefix` or `--all` is refused. A path is the
URL path as a browser sends it (percent-encoded). The hit rate counts hits against
misses; requests that bypassed the cache are not in it. `lotus.cache.status` and
`lotus.cache.purge` are the control methods (see `control-protocol.md`); a purge is
audited in the log. `lotus config explain` says whether a route's cache applies to a
request.

Metrics, by zone (labels are zone names from the configuration):

| Series | Type | Meaning |
|---|---|---|
| `lotus_cache_requests_total{zone,result}` | counter | `hit`, `miss`, `stale`, `bypass` |
| `lotus_cache_entries{zone}` | gauge | responses stored |
| `lotus_cache_size_bytes{zone}`, `lotus_cache_max_size_bytes{zone}` | gauge | memory used and the limit |
| `lotus_cache_stored_total{zone}` | counter | responses added |
| `lotus_cache_evictions_total{zone}` | counter | dropped to make room; a steady rate means the zone is too small |
| `lotus_cache_purged_total{zone}` | counter | removed by a purge or a write |

## Reloads

A zone belongs to the server, not to one configuration: a reload keeps what is stored.
A zone that is resized gets its new limit at once (a smaller one evicts at once), and a
zone that is gone from the configuration is dropped with its entries. A route that
changes zone starts from that zone's contents.

## Security

A cache sends one visitor's response to another, so every rule above errs on the side
of not storing:

- A request with credentials never reaches the cache, and a response that sets a
  cookie or is marked private is never kept. `bypass_cookies` defaults to `any`:
  switch it to `none` or to a list only for routes where cookies (analytics, a theme)
  don't change the page, or name the session cookie.
- The key has only what the client sent in the URL, the host and the headers the
  response varies on. **A backend that changes its answer by a header it doesn't list
  in `Vary`** (the user agent, a custom header) will have one variant served to
  everyone. LOTUS sets `X-Forwarded-*` itself, so those can't be forged to poison an
  entry.
- Static files are never cached here, so a file's access rules (`.htaccess`, dotfile
  and symlink policy) can't be bypassed by an old copy.
- Memory is bounded: by `max_size` for stored entries, and by the same limit for
  responses being copied. Labels in metrics are zone names, never client input.
- Tenants (included files) can neither define a zone nor turn the cache on.

## Limits

- Responses up to `max_entry_size` are read whole into memory when they come back from disk.
  Larger ones (`disk_max_entry_size`) are streamed, are not revalidated, and their checksum
  is not verified when they are sent (see "Large responses").
- A purge deletes files one by one while the disk index is locked. A purge of hundreds of
  thousands of files holds up requests that need the disk (memory hits go on) for as long
  as the file system takes to delete them. After a crash in the middle of a purge a few
  matched files can remain, and the next start would serve them; a purge that returned
  is complete.
- The start-up scan holds an index record in memory per file (about 300 bytes plus the
  length of the host name and path) and sorts the records once at its end, which pauses
  disk lookups for well under a second per million files. Lookups during the scan only
  see the files read so far.
- A purge or a write to a URL made while the start-up scan is still running is remembered
  in memory. The scan finishes applying it even when LOTUS is told to stop meanwhile, for as
  long as the two seconds that a stop allows; after that the files not yet seen can come
  back at the next start. The scan normally ends within seconds.
- A file that cannot be deleted (on Windows while it is being read; on Unix for lack of
  permission) is taken out of the index, counted in `_errors_total`, kept in the disk size
  and retried every few seconds. If LOTUS stops before that succeeds, the next start finds
  the file again.
- While the scan runs the disk budget is not applied (it does not know every file yet); it
  is applied when the scan ends. At most 8 files are read at a time, and requests for the
  same file share one read.
- A stop gives the queued writes two seconds; what is still queued is lost (it was served
  anyway). A reload that moves a zone to another folder does the same for the old tier.
- A file that the scan could not read (a transient I/O error) is not indexed, so a purge
  does not see it; it is found by the next start. A purge made while the scan runs reports
  only what the index held at that moment, not the files the scan deleted afterwards.
- A response whose headers or key are not valid UTF-8 is kept in memory only (the file
  format is JSON and would change them).
- A new configuration is published before its disk changes are applied (a moment, while
  the old tier closes); a write to a URL in that moment is applied to the old tier.
- A file in use cannot be replaced on Windows: that write fails (counted in `_errors_total`)
  and the older copy stays.
- The files are not encrypted, and the scan trusts what the folder holds up to the checks
  above. Two LOTUS processes on one folder are not supported: they would not see each
  other's purges. That includes the moments of a `lotus upgrade`: the old process still writes
  what it had queued, and a purge made in the new process in that time can be undone by it.
- `proxy_cache_path` in `lotus compat nginx convert` still becomes a memory zone.
- The folder is set in the configuration files only; the Cache page of the panel does not
  show or change it.
- Entries expire lazily: an expired entry that nobody asks for stays until the space
  is needed.
- A stale entry is replaced after a miss, not refreshed in the background, and not
  revalidated with `If-None-Match`; the backend sends the full response again.
- `lotus cache purge` walks the whole zone, so a purge in a zone of hundreds of
  thousands of entries takes a few milliseconds while the zone is locked. The
  invalidation by a write (a `POST` to the URL) is a direct lookup and costs nothing
  like that.
- One lock guards a zone. Hits take it for a map lookup and a list update; zones for
  unrelated sites can be separate to share nothing.
- HEAD and Range requests revalidate too (2026-12-21): the backend gets the conditional request (a Range
  request keeps its `Range`, so a changed resource comes back as the part asked for) and a 304 renews the copy
  and answers from it. Only a plain GET stores a new response: a HEAD or Range answer from the backend that
  is not a 304 is passed on and the old copy stays until the next plain GET replaces it. A background refresh
  made for a HEAD or Range visitor is a whole GET.
- A visitor's own `Cache-Control: no-cache` or `max-age=0` is looked at only with `client_refresh` (above).
  A response that is already expired when it arrives (`max-age=0`, or a `Age` that uses
  its lifetime up) is not stored, so it can't be revalidated later.
- A 304 whose `Vary` differs from the stored one is not used (LOTUS asks again in full).
- Files on the disk tier carry the time LOTUS stored them as well as the response's own
  age; of two files of one key the later one wins. Files written before this was added
  are ordered by the response's own time.
- A background refresh that comes after a reload talks to the upstream of the
  configuration it started under; if that is gone it fails and nothing changes.
- A stored copy that was read from the disk tier by several requests at once is renewed
  only through the request that put it into memory; the others see the renewal at their
  next request.
- `lotus compat nginx convert` maps `proxy_cache_revalidate on` to `revalidate 1h`
  and `proxy_cache_background_update on` (with `updating` in
  `proxy_cache_use_stale`) to `stale_while_revalidate 1h`, both flagged as
  approximated: Nginx keeps an expired entry for as long as it stays in the
  zone, LOTUS for the window you set. The `fastcgi_` forms are mapped the same way.
