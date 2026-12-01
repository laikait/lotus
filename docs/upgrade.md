# Upgrade guide

LOTUS never changes your configuration when it is upgraded. The program is replaced and the service restarts. **There is no zero-downtime binary upgrade yet** (passing the listening sockets to a new process is on the 1.0 checklist): a restart means a brief moment when new connections wait, and requests in flight get up to 30 s to finish.

## Before

1. Read the release notes for the new version.
2. Back up the configuration ([operations.md](operations.md)).
3. Check that the current configuration is valid: `lotus config validate /etc/lotus/main.conf`.
4. Compare the download with `SHA256SUMS`.

## Windows

Run the new setup program over the old one. It stops and removes the old service, replaces the program, registers the service again and starts it. `main.conf`, `sites.d`, the web directory and your PHP versions are never replaced. A configuration made by an older installer keeps working; a setting written by hand in `main.conf` shows read-only on the Settings page (to move it there, delete the block from `main.conf` and enter it on the page).

## Linux

Package: install the newer one (`sudo apt install ./lotus_X_amd64.deb`, `sudo dnf install ./lotus-X-1.x86_64.rpm`). It keeps `/etc/lotus` and restarts the service. A unit file you changed by hand: put your changes in a drop-in (`sudo systemctl edit lotus`), because the package replaces the unit.

By hand: `sudo install -m 0755 lotus /usr/local/bin/lotus && sudo systemctl restart lotus`. If the systemd unit came from an older LOTUS, make it again with `sudo lotus service install --force` (newer units let the web admin save into the configuration folder).

## FreeBSD and macOS

Replace the program, then `service lotus restart` (FreeBSD) or stop and start it by hand (macOS).

## After

- `lotus version`, `lotus status`.
- `lotus config validate` on the configuration.
- Open a few of your sites; look at the log for errors.
- The web admin may show "Restart needed" until the service has restarted once with new settings.

## The configuration language version

The first line of `main.conf` is `lotus_config_version 1`. When a future LOTUS reads a newer language, `lotus config migrate --check FILE` tells what would change and `lotus config migrate --write FILE` does it. There is only version 1 so far, so there are no steps yet.

## Roll back

Install the earlier package or setup program again, or put the old program file back, and restart. The configuration stays compatible as long as you did not use a directive that only the newer version has (`lotus config validate` with the old program says so). Settings you changed after upgrading are in `history/` and in your backup.

## From another web server

Apache and Nginx: `lotus compat nginx convert nginx.conf` translates an Nginx configuration and lists what needs review; `lotus compat htaccess check .htaccess` reports which `.htaccess` directives LOTUS applies. An Apache `httpd.conf` translator is not built.
