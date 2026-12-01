# Operations guide

Running LOTUS day to day. Paths are for Linux (`/etc/lotus`); on Windows the program folder is `C:\Program Files\Lotus`, on FreeBSD `/usr/local/etc/lotus`.

## Reload, restart, stop

| Action | What happens | How |
|---|---|---|
| **Reload** | the new configuration is checked and published; running requests finish on the old one; no connection is dropped. A configuration that fails the check is refused and the old one keeps running. | `lotus reload`, `systemctl reload lotus`, `SIGHUP`, the Reload button |
| **Restart** | the process is replaced; requests in flight get up to 30 s to finish, new connections wait a moment | `systemctl restart lotus`, `lotus service restart` (Windows), the Restart button of the Server page |
| **Stop** | graceful: stops accepting, lets requests finish (`--now` does not wait) | `lotus stop`, `systemctl stop lotus` |

A reload applies sites, routes, listeners, PHP pools, runtime, trusted proxies and compression. These **need a restart**: limits and timeouts, `tls min_version`, the admin and metrics listeners, the control socket, and the ACME block. The web admin shows a "Restart needed" box with the waiting items until the service restarts. A reload does not refuse such a change; it applies the rest and keeps the running value of those.

## Logs

- A site writes its own files with a `logs { access "..." }` block (see the [directive reference](configuration/directives/logs.md)). The server's own log is the journal under systemd (`journalctl -u lotus`), `C:\Program Files\Lotus\logs\lotus.log` on Windows.
- The Logs page of the web admin shows them (administrator accounts only).
- **Rotation:** rotate with your tool (`logrotate` and others), then run `lotus logs reopen` so LOTUS opens the new files. Without that it keeps writing to the old, renamed file.
- The web admin and control channel record who did what (sign-ins, changes) in the server log.

## Backups

Back up these, together:

| What | Where |
|---|---|
| The configuration | `/etc/lotus/` (`main.conf`, `sites.d/`, `admin-users.txt`, `history/`) |
| Certificates and account keys | `/var/lib/lotus/certs` (Windows: `Program Files\Lotus\certs`); private keys: keep the backup private |
| Your sites | the web directories (`/var/www/...`) and their databases |

`history/` keeps the last 20 saved versions of each file the web admin edits, so a bad save can also be undone from the Configuration page. To restore, put the files back and run `lotus config validate`, then `lotus reload`.

## Certificates

- `lotus certs` lists the certificates in use and when they expire; it exits with 8 when one is missing, expired or about to expire (`--warn-days N`), so a monitoring job can run it.
- Renewal is automatic. `lotus certs renew DOMAIN` (or the Renew button) forces one; it will not run twice within 24 hours.
- The server must stay reachable on the challenge port (80 or 443) and the DNS must point to it.

## Monitoring

- **Metrics:** turn on the `metrics` group (Settings page, or a `metrics { address "127.0.0.1:9180" }` block) and let Prometheus scrape it. Families and how to read them: [architecture/metrics.md](architecture/metrics.md). Keep it on a private address or give it a `bearer_token`.
- **Health:** `lotus status` (also `--json`) shows the running version, uptime and listeners. `GET /v1/health` on the admin listener answers without a sign-in.
- **Load balancer:** the Load Balancer page shows each server up or down, its running requests and totals.
- **Alert on:** `lotus certs` exit 8, 5xx rate, a backend down, the process restarting.

## Accounts and access

- Web admin accounts: `lotus admin passwd NAME`, `lotus admin users`, or the Users page (roles `admin` and `viewer`; the last admin cannot be removed). A password change signs that account out everywhere.
- Keep the admin on `127.0.0.1` and reach it through an SSH tunnel. If you must open it, use HTTPS and the `allow` list of the admin setting.
- Run configuration commands as the service account on Linux (`sudo -u lotus lotus ...`); root refuses config files that `lotus` owns.

## Hardening checklist

- The service runs as `lotus`, not root (the packages and the unit do this); ports below 1024 work through a capability.
- Give the service write access only to what it needs (`ReadWritePaths=` in the unit).
- Put your own load balancers in `trusted_proxies`, so the client address is right for logs, rate limits and `match client_ip`.
- Set `limits` (connections per address, request body size) and `rate_limit` on login routes. See [architecture/limits.md](architecture/limits.md).
- Keep the metrics and admin listeners off the public network.
- Keep LOTUS and PHP updated ([upgrade.md](upgrade.md)); read [SECURITY.md](../SECURITY.md) for reporting a problem.

## When something is wrong

[troubleshooting.md](troubleshooting.md).
