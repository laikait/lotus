# Troubleshooting

Start with the log: `journalctl -u lotus -n 100` (Linux), `C:\Program Files\Lotus\logs\lotus.log` (Windows), or the Logs page of the web admin. Then `lotus config validate FILE` and `lotus status`.

## The server will not start

| Symptom | Cause and fix |
|---|---|
| `bind: address already in use` | Another program holds the port (Apache or IIS on 80, XAMPP). `sudo ss -ltnp \| grep ':80 '` (Linux), `netstat -ano \| findstr :80` (Windows). Stop it, or use another port on the Listeners page. |
| `bind: permission denied` on port 80 or 443 | Not run by the unit (no `CAP_NET_BIND_SERVICE`), or FreeBSD (see [linux-install.md](linux-install.md)). |
| `configuration is invalid` | The message names the file, line and column. Fix it, or restore from `history/` or your backup. |
| `refusing to include an unsafe file` | A file in `sites.d` is owned by another account than root or the one running `lotus`. On Linux run the command as `lotus` (`sudo -u lotus ...`) or fix the owner. |
| The Windows service stops at once | Read `lotus.log`. Usual causes: a port in use, a `root` folder that does not exist. |
| `the admin has no accounts` in the log | Make one: `lotus admin passwd NAME`, then restart. |

## A site does not answer as expected

| Symptom | Cause and fix |
|---|---|
| The 404 page for every request | No site matches the `Host` header. `lotus config explain main.conf http://example.com/` shows which site, route and action a request gets. A new install has no site and no default site; add one, or choose a default on the Settings page. |
| 403 | The web directory has no `index.html` (directory listings are not supported), or the service account cannot read the folder. |
| 404 for a file that exists | The case of the name (Linux is case sensitive), a `route` that takes the path first, or `root` points to the wrong folder. `lotus config explain` shows the route. |
| 502 or 504 from a proxy site | The backend is down, slow, or the address is wrong. The Load Balancer page shows each server. Check `connect_timeout` and `response_timeout`. |
| 429 | A `rate_limit` or a connection limit; the response has `Retry-After`. |
| The wrong client address in logs | The load balancer in front is not in `trusted_proxies`. |
| A change does not show | Did the reload succeed? The web admin reports a refused change; the command line prints the reason. A browser may keep an old copy: test with `curl -i`. |

## PHP

| Symptom | Cause and fix |
|---|---|
| A blank page or the 500 page | A PHP fatal error with `display_errors` off. LOTUS logs a line with PHP's own message; read the log. |
| `php-cgi` not found, pool not starting | The PHP page shows the pool state. Check the program path and that the PHP version is installed (Windows: the Visual C++ runtime is needed). |
| Pretty URLs (WordPress, Laravel) give 404 | The site type is "Static" instead of PHP/WordPress/Laravel, or the `try_files` route was removed. |
| Uploads fail on Linux | The unit makes the file system read-only: add the upload folder with `ReadWritePaths=` (`sudo systemctl edit lotus`). |
| Wrong file owner or permissions | PHP runs as the `lotus` account; give it the site folder (`chown -R lotus:lotus`). |

## HTTPS and certificates

| Symptom | Cause and fix |
|---|---|
| No certificate is obtained | The domain's DNS must point to this server, and port 80 (HTTP-01) or 443 (TLS-ALPN-01) must be reachable from the internet. Try the test certificate authority first. |
| Rate limited by the CA | Use the test authority while you experiment; the real ones limit failed attempts. |
| `lotus certs` exits 8 | A certificate is missing, expired or close to expiry. Read the server log for the renewal error. |
| A browser warns about the test certificate | Expected while "use the test certificate authority" is on; turn it off for production. |
| A handshake fails for an unknown name | With no default site, an unknown server name is refused on purpose. |

## The web admin

| Symptom | Cause and fix |
|---|---|
| Cannot sign in | `lotus admin users` lists accounts; `lotus admin passwd NAME` sets a password. Repeated wrong passwords lock the address out for a while. |
| Inputs on the Settings page are locked "in a configuration file" | That setting is written by hand in `main.conf` or another file, and a setting can exist only once. Delete it there, then enter it on the page. |
| "Restart needed" does not go away | The service has not restarted since the change. Use the Restart button, or restart by hand. |
| The Restart button is missing | LOTUS was not started by a service manager (systemd or the Windows service), so it cannot bring itself back. |
| It will not save (Linux) | `/etc/lotus` is not writable for the service: `chown -R lotus:lotus /etc/lotus`, and the unit needs `ReadWritePaths=/etc/lotus` (`lotus service install --force`). |
| `lotus reload` says no running server answered | Run it as the service account (`sudo -u lotus`) or, on Windows, from an Administrator shell: the control socket belongs to the service account. |

## Windows specifics

- "Unknown publisher" at install: the programs are not signed yet. Compare the SHA-256 with `SHA256SUMS`.
- Static files are slower on Windows than on Linux (antivirus scanning); see [benchmarks.md](benchmarks.md).
- HTTP/3 can fail to start when Windows refuses the UDP port; the other protocols keep working.

## Still stuck

Collect `lotus version`, the output of `lotus config validate`, `lotus status` and the last log lines (remove secrets) and open an issue at the project page. For a security problem follow [SECURITY.md](../SECURITY.md) instead.
