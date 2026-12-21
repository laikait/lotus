# Security audit log

LOTUS writes a security audit log (spec §4.10.5): one JSON line for each failed sign-in, each request refused by a
password or address rule, each refused PROXY protocol connection, and each change made through the web admin, the
`lotus` command (control channel) or a Unix signal. It is a file of its own, apart from the access and error logs, so
it can be kept longer and given to whoever reviews security.

## Turning it on

```
server {
    audit_log "/var/log/lotus/security-audit.jsonl"
}
```

- Off when `audit_log` is absent. New installs turn it on: the Linux packages write
  `/var/log/lotus/security-audit.jsonl` (the package makes `/var/log/lotus`, owned by the `lotus` account), the
  Windows installer `logs\security-audit.jsonl` in the program folder. An existing configuration is not changed: add
  the line yourself.
- A relative path is taken from the main configuration file's folder.
- It applies on a reload: turned on, turned off or moved to another file without a restart.
- A missing folder is created (mode 0750). A file LOTUS can't use stops the start, or makes the reload fail and keeps
  the running configuration: on Linux, FreeBSD and macOS LOTUS creates the file with mode 0600 and refuses a symbolic
  link, anything that is not a regular file (a FIFO is refused at once, not waited on), a file with more than one
  name (a hard link could make it append to a file somebody else chose), a file owned by another user than the one
  LOTUS runs as (or root), and a file that others may write. On Windows it refuses a link or other reparse point, a
  folder, and a file with more than one name; it does not check the file's owner or permissions: the file takes those
  of its folder (in the program folder: Administrators and SYSTEM may change it, users may read it). Only the last
  part of the path is checked for a link: the folders above it are yours to protect (no other user may be able to
  write them).
- Turning it off (a reload without `audit_log`) keeps the file open for one more minute for the records already
  queued and the operator records still coming, such as the reload that turned it off; then it is closed. Stopping
  the server writes what is queued, waiting at most two seconds, then closes the file. A record still waiting after
  that is counted as dropped (`off`).
- A write that hangs (a stuck file system) holds up no request, reload, reopen or stop: only the audit writer
  waits, and only the file it is writing to stays open until the write ends (a file replaced meanwhile is closed at
  once). When a reload or reopen switches to another file meanwhile, a new writer carries on with that file; the
  stuck one ends when its write returns. Records still queued at a stop are counted as dropped (`off`).
- The audit file must be a file of its own. `lotus config validate` refuses a site `access` or `error` log with the
  same path. The server also refuses, at the start or the reload, the same file under another spelling of its
  path, the file LOTUS's own output goes to (on Windows the service writes it to `logs\lotus.log`), a site log of
  the running configuration that is still open, and, as a site log, the file of an audit log that was just turned
  off (for its minute) or that a write still in progress uses.
- The web admin shows it on the Logs page as "Security audit log" (admin role only, like every log there).

## Rotating it

Rename the file, then run `lotus logs reopen` (or send SIGUSR1 to the LOTUS process on Linux, FreeBSD and macOS;
under systemd not with a plain `systemctl kill`, which signals every process of the service, including the PHP
processes LOTUS runs). LOTUS opens a new file
under the configured name; nothing is lost between the two steps (records go to the renamed file until the reopen).
On Windows the file can be renamed while LOTUS has it open. Don't copy and truncate it: a record written between the
copy and the truncation would be lost.

A logrotate example (Linux):

```
/var/log/lotus/security-audit.jsonl {
    weekly
    rotate 3
    compress
    delaycompress
    missingok
    notifempty
    nocopytruncate
    postrotate
        /usr/bin/lotus logs reopen >/dev/null
    endscript
}
```

## A record

```json
{"v":1,"time":"2026-12-11T16:31:53.2138687Z","event":"http.htaccess_denied","channel":"http","source_ip":"203.0.113.9","site":"example.com","outcome":"denied","status":403}
{"v":1,"time":"2026-12-11T16:35:02.1012345Z","event":"site.update","channel":"admin","actor":"ann","source_ip":"198.51.100.4","target":"example.com","outcome":"success","status":200}
```

| Field | |
|---|---|
| `v` | 1. Fields may be added; a field's meaning does not change within a version. |
| `time` | UTC, when the decision was made. |
| `event` | What happened (the table below). |
| `channel` | `http` (a request to a site), `admin` (the web admin), `control` (the `lotus` command), `signal`, `audit` (the log itself). |
| `actor` | The signed-in admin account. Absent for anonymous requests, the control channel and signals. |
| `source_ip` | The client address the decision used: behind `trusted_proxies`, the forwarded client; on a PROXY protocol listener, the address from the header, except for the refusals of the PROXY protocol itself, which name the connection's own address. The web admin's address is the connection's (it never reads forwarding headers). |
| `site`, `listener` | The site or listener concerned. |
| `target` | What was changed: the name in the admin URL (a site, an account, a listener, a PHP version). Recorded only for a change that was accepted. |
| `outcome` | `success`, `accepted` (started; it finishes later: a PHP install, a restart), `denied` (no right: a wrong password, an address not allowed, a policy), `refused` (invalid: a bad value, a configuration that fails its check), `failed`. |
| `reason` | A fixed code (`allow_list`, `csrf`, `role`, `no_session`, `too_many_failures`, `untrusted_peer`, `invalid_header`, `policy_changed`, `code_<n>` for a control-channel error code). Never text a client sent. |
| `status` | The HTTP status of the decision. For a refused request it is the status the rule chose; an `error_page` or `ErrorDocument` may answer with another (a redirect, or 404 when the error page is missing). |
| `uid`, `pid` | The local user and process of a control-channel call, where the operating system says (Linux). |
| `dropped` | On `audit.dropped`: records not written since the last such line, by reason. |

What is never written: passwords (also not the name tried at a failed sign-in, which may be a password typed in the
wrong box), password hashes, session and CSRF tokens, cookies, request headers and bodies, URLs and query strings,
configuration text, and error messages. A string field is at most 128 bytes, control and format characters are
replaced, and a line is at most 1,536 bytes, so a value a client chose can neither start a line of its own nor hide
text when the file is shown.

## Events

| Event | Channel | When |
|---|---|---|
| `admin.login_failed` | admin | A wrong name or password. |
| `admin.login_lockout` | admin | The wrong password that locked the address out (5 within 10 minutes). The attempts refused during the lock-out are not recorded one by one. |
| `admin.login_succeeded`, `admin.logout` | admin | A sign-in (`reason` names the role) and a sign-out. A viewer's are rate limited like the events anybody can cause (a viewer signing in and out in a loop can't use up the room kept for admins' changes); an admin's are not. |
| `admin.token_denied` | admin | An API token request that was refused. `reason`: `route` (not a token route), `plain_http`, `mixed_credentials`, `scheme`, `bad_token`, `expired`, `source`, `store` (the tokens file is unusable), `address`. `target` is the route pattern. Neither the token nor its id is recorded. Rate limited. |
| `admin.token_lockout` | admin | The wrong token that locked an address out of token use (5 within 10 minutes). |
| `admin.access_denied` | admin | An address outside `admin { allow }` (`allow_list`), a change without the session's CSRF token (`csrf`), a change that needs the admin role (`role`), a change without a session (`no_session`; a page reading without one is not recorded). `target` is the route pattern (none for `allow_list`, which is decided before routing), never the URL. |
| `config.reload`, `config.save`, `site.*`, `settings.*`, `listener.*`, `upstream.*`, `cache.zone_*`, `https.*`, `php.*`, `account.*`, `cert.renew`, `cache.purge`, `logs.reopen`, `server.restart` | admin | Every change made in the web admin: one line per request, with the account, the outcome and the status. A test fails when a new admin route that changes something has no event. |
| `config.reload`, `server.stop`, `server.upgrade`, `logs.reopen`, `cache.purge`, `cert.renew` | control | Every operator call of the `lotus` command. |
| `config.reload`, `logs.reopen`, `server.upgrade` | signal | SIGHUP, SIGUSR1, SIGUSR2. |
| `http.basic_auth_failed` | http | A wrong name or password for `.htaccess` Basic authentication. A request without credentials (the browser being asked for them) is not a failure. |
| `http.basic_auth_lockout` | http | The wrong password that locked the address out (`auth_failures` within `auth_lockout`). The 429 answers during the lock-out are not recorded. |
| `http.htaccess_denied` | http | A 403 from `.htaccess`: `Require`/`Deny` rules, a `RewriteRule ... [F]`, and the request for a `.ht*` file. |
| `http.client_ip_denied` | http | A `match client_ip` block that answers its own `return 403` or `return 401` (recorded when that answer is sent, not when a rewrite or a limit answers first). |
| `tls.client_auth_denied` | http | A TLS handshake refused by a site's `client_auth` policy (`no_certificate`, `untrusted`, `depth`, `fingerprint`, `subject`, `san`, `revoked`, `crl_missing`, `crl_expired`); see [mtls.md](mtls.md). |
| `http.client_auth_misdirected` | http | A request on a connection that does not satisfy the site's current `client_auth` policy, answered 421 (`site_mismatch`, or the reason above when a reload or an expiry changed the answer). |
| `http.proxy_protocol_denied` | http | A connection to a `proxy_protocol` listener from an address not in `proxy_protocol_from` (`untrusted_peer`), one whose header was invalid (`invalid_header`), and a request refused because a reload changed the listener's PROXY protocol settings (`policy_changed`). |
| `audit.dropped` | audit | Records that were not written (below). |

Counted in the metrics only, because they say nothing about who may do what and a flood of them is normal under
attack: `rate_limit` refusals, connection limits, PROXY protocol header timeouts and the pending-header limit, sign-ins
refused while busy or locked out.

## Floods and a full disk

Writing never makes a request wait: records go to a queue and one goroutine writes them. A write that hangs (a
stuck file system) holds up neither a reload, a reopen nor a stop.

- Events that anybody can cause (the `http` ones, failed sign-ins, `admin.access_denied`) are rate limited: at most
  a burst of 20 and then 2 a second over all sources, and per source address and event a burst of 3 and then one
  every 10 seconds (4,096 sources remembered). A flood of wrong passwords from one address leaves three lines and a
  count, and does not use up what other addresses may record (a record over its source's limit costs nothing of the
  global one). A flood from many addresses at once still fills the global limit: the records over it are counted,
  not written.
- What an admin account, the control channel or a signal does is not rate limited and has a queue of its own (1,024
  records), so a flood can't push it out.
- The file stops growing at 32 MiB until it is rotated: rate-limited events stop at 24 MiB, the rest is kept for
  operator records and the `audit.dropped` line.
- Every record not written is counted by reason (`rate`, `queue`, `file_full`, `write_error`, `off`): in
  `lotus_audit_dropped_total{reason}` and in an `audit.dropped` line, written at most once a minute with the next
  record after a drop. Alert on `file_full` and `write_error`: the first means the rotation is not running.

The audit log is a record of what happened, best effort under overload: a flood that exceeds the limits is counted,
not written line by line.

## Known limits

- **Not tamper-evident.** Anybody who can write the file (root, the LOTUS account, Administrators) can change it.
  Ship it to another machine (syslog, a log collector) if that matters.
- **Changes made without LOTUS** (a configuration file edited by hand, the `lotus site` and `lotus listener` commands,
  which write files without the running server) are not recorded: only what the running server does is.
- **Admin outcomes come from the HTTP status.** A change refused by its check is `refused`; a change saved and then
  undone because the reload failed is reported as the handler answers it (`refused` or `failed`), without a separate
  "rolled back" outcome. A PHP install records that it started (`accepted`); its end is not recorded.
- **During a binary upgrade** both processes append to the same file for a moment; each line is one write in append
  mode, so lines are not mixed, but each process keeps its own size count for the 32 MiB cap.
- **The cap can be a few lines off** after `lotus logs reopen` without a rename (the same file opened again): the
  count carries on from the old handle, so only lines another process (a binary upgrade) wrote meanwhile are
  missed. Two rarer cases can also put the file a few lines over the cap: turning the log back on with the same
  file by a reload that is still being built when the one-minute retirement ends (lines written after the reload
  read the file's size are not counted), and switching to another file and back while a write to the first handle
  is still under way.
- **A file system that hangs while LOTUS opens the file** holds up that reload or reopen, and a stop that comes
  meanwhile, as it does for the access and error logs: files are opened while a reload holds its lock. Writing to
  the file, once open, holds up nothing but the audit writer.
- **A short write whose repair also fails** leaves a piece of a line; the next record starts with a newline to end
  it. That note can be lost when the file is reopened in the middle of such a write, so a record can be joined to
  the piece (one invalid line). It needs two failed writes in a row on the same file.
- **At a stop**, a record admitted a moment before the file closes can be lost without being counted.
- **A binary upgrade** checks the new configuration in the new process only: it does not see the logs the old
  process still has open while it finishes its requests. A configuration that, at the same upgrade, gives an old
  site log's file to the audit log, or the old audit file to a site log, can mix a few lines in while the old
  process finishes. Move a log file between the two in a reload of its own, before the upgrade or after the old
  process has exited (`lotus upgrade` returns while it may still be finishing its requests).
- **LOTUS's own output** is compared with the audit file only when it is a regular file that could be read at the
  start; output to a terminal, a pipe or the journal is not a file the audit log could share.
- **Each write that hangs keeps its file open** until it returns. A reload or reopen meanwhile hands the queue to a
  new writer, so a file system where every write hangs keeps one file per such switch.
- **After such a hand-over**, the same `audit.dropped` counts can be written twice (the metrics count each drop
  once).
- **The `audit.dropped` line** is written with the next record after a minute has passed; when nothing else is
  recorded, the count is in the metrics only.
- **Windows:** the control channel does not know the caller's user (`uid` is absent), and the file has the program
  folder's permissions (users may read it). A reader holding the file open (the web admin's Logs page, for the moment
  it reads) makes a rename fail; try again.

## Code and tests

- `internal/audit`: the record, the queues, the rate limits, the cap, the drop counts, `Open` (`open_unix.go`,
  `open_windows.go`).
- `internal/server`: the file follows the configuration (`buildGeneration` opens it, `publish` hands it over),
  the `http.*` events (`htaccess.go`, `route.go`, `proxy_protocol.go`, `handler.go`), the metrics.
- `internal/admin/audit.go`: the route-to-event table and the recorder in `auth`; sign-ins in `handler.go`.
- `internal/control/server.go`: operator calls. `cmd/lotus/start.go`: signals, SIGUSR1, the final flush.
- Tests: `internal/audit/audit_test.go` (flood, cap, rotation, line forging), `open_unix_test.go`
  (`TestSecurityAuditRejectsUnsafeFile`), `internal/server/audit_test.go` (Basic auth, `.htaccess`, `client_ip`
  with and without a trusted proxy, PROXY protocol, reload and reopen, a file that can't be opened),
  `internal/admin/audit_test.go` (sign-ins, changes, refusals, every change route has an event),
  `internal/control/control_test.go` (`TestOperatorCallsGoToTheAuditLog`).
