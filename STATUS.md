# Project Status

Written 2026-11-28 from `git log`, `CLAUDE.md` and `docs/roadmap/1.0-checklist.md`, **not from a work session**: the recent sessions were on ATLAS and LBM. Items marked "unknown" need the owner.

## What this is
**LOTUS** (Laika Optimized Transport & Unified Server): a web server written in Go (module `github.com/laikait/lotus`, binary `lotus`, `.conf` files, LOTUS Licence: source-available, free for personal use and up to five business sites). It targets PHP and shared hosting and migration from Apache/Nginx. Linux is Tier 1; FreeBSD and Windows are Tier 2. Never write "LWS" or "Laika Web Server".

## Current Goal
Reach the **1.0 core server**. The checklist (2026-11-25) counts 9 criteria done, 10 partial, 2 missing. The latest work (all 2026-11-26) is the **web admin and the Windows install**, to make LOTUS usable as a panel-managed server.

## Recent Completed Work (from `git log`, newest first)
- 2026-11-26 Default web directory `C:\www\public_html`, new sites in `C:\www\<site>` and `/var/www/<site>`.
- Admin site types LPHP, Symfony, Drupal and Joomla; a default PHP pool; restart waits for new processes.
- Admin PHP settings page, raw `php.ini`, ionCube Loader, full-width forms.
- PHP versions managed from the panel on Windows and Linux (use or install packages); application tests for WordPress and Laravel (`internal/apptest`).
- PHP pools (add, edit, delete, restart), HTTPS wizard, site listeners.
- Configuration history with restore, a Users page, site types and advanced site settings.
- Live Traffic page, certificate renewal (`lotus certs renew`), Logs viewer and Configuration editor, Cache, PHP and Server pages.
- Web admin listener with accounts, sessions and dashboard; Windows installer (Inno Setup) and Windows test running.
- Test fixes: traffic test no longer needs non-zero latency (coarse Windows clock); phpproc restart test waits for the counter (race under `-race`).
- 2026-11-25 Benchmark harness (`tools/bench`, `make bench`).
- Working tree: only this file is untracked (also stray `live.log` and `staticfiles.test.exe`; check if they are committed).

## Key Architecture Decisions & Gotchas (from CLAUDE.md)
- The owner commits and pushes; never do either. Give a suggested commit message. End replies with "Next:".
- Decisions already made, do not re-ask: PHP and shared hosting positioning; `.htaccess` subset with Nginx `location` precedence; Wasm (wazero) plus out-of-process extensions; ACME through certmagic; PHP on Windows through a managed `php-cgi` pool.
- Paths: Windows `C:\Program Files\Lotus\main.conf`; Linux `/etc/lotus/main.conf`, binary `/usr/local/bin/lotus`.
- Full check before handover: `gofmt -l .`, `go vet ./...`, cross-vet for linux/freebsd/darwin/windows, `staticcheck ./...`, `go test ./...`, `bash scripts/test-linux-wsl.sh` (can fail with "Cannot allocate memory"; rerun). `-race` is left to CI. `make docs` must be rerun when directives change (a test fails if the pages are stale).
- Files are LF; after a `git stash` they can return as CRLF (`sed -i 's/\r$//' FILE`). Write files with the Write/Edit tools, not heredocs.
- Windows file access is slow (antivirus); see `docs/benchmarks.md`.

## Biggest gaps to 1.0 (from the checklist)
- **Missing:** the built-in module interface (spec §11: build it or move to 1.x), the external security review and a named security suite.
- **Partial:** `.deb`/`.rpm`/MSI/FreeBSD packages and Windows signing; Symfony, Drupal and Joomla application tests and running them in CI; filesystem cache and stale-while-revalidate; mTLS, audit log and PROXY protocol; binary upgrade and the 1,000-reloads test; no FreeBSD test run; benchmark gate in CI; quick start, operations and upgrade guides; 72-hour soak test.

## Unknown, needs the owner
- Whether CI is green on `513dafc` and the HTTPS and Linux runs of the admin listener were done.
- Whether the new site types (Symfony, Drupal, Joomla) have been run against real applications.

## Next Tasks (In Order)
1. Run the full check and push; confirm CI (`-race`) is green on the admin and PHP-pool work.
2. Add the **Symfony, Drupal and Joomla** application tests (`internal/apptest`), since the admin already offers those site types, and run them in CI.
3. Run the admin listener over HTTPS and on Linux (checklist item 15).
4. Then the packaging work (`.deb`/`.rpm`, creating the `lotus` user and directories) and the quick start and operations docs.
5. Ask the owner to decide item 16 (module architecture now or in 1.x).
