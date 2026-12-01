# LOTUS: notes for any AI agent

LOTUS (Laika Optimized Transport & Unified Server) is a web server in Go (module `github.com/laikait/lotus`, binary `lotus`, `.conf` files). Read `STATUS.md` first (state and next task), then `CLAUDE.md` (the full rules and decisions, shared with Claude) and `docs/roadmap/1.0-checklist.md`.

## Rules
- The owner commits and pushes. Never commit or push; give a suggested commit message.
- The owner drives step by step ("go next"): do the recommended next step, do not ask what to do. End each reply with "Next:".
- Report honestly what was tested and what was not (for example, the Windows service has only been run by the owner).
- Never write "LWS" or "Laika Web Server": the product is LOTUS.
- Decisions already made, do not re-ask: PHP and shared-hosting focus; `.htaccess` subset with Nginx `location` precedence; ACME through certmagic; the LOTUS Licence (source-available, free for personal use and up to five business sites; see CLAUDE.md); Linux Tier 1, FreeBSD and Windows Tier 2; PHP on Windows through a managed `php-cgi` pool.
- Files are LF. Write files with an editor tool, not shell heredocs (backslashes get lost).
- Keep personal names and e-mail addresses out of the repo and out of outside requests.

## Check before handover
`gofmt -l .` (nothing), `go vet ./...`, cross-vet with `GOOS=linux|freebsd|darwin|windows`, `staticcheck ./...`, `go test ./...`, and `bash scripts/test-linux-wsl.sh` for Linux (rerun if it fails with "Cannot allocate memory"). If directives changed, run `make docs`. `-race` runs in CI only.
