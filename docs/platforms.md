# Platforms and their differences

| | Linux | FreeBSD | Windows | macOS |
|---|---|---|---|---|
| Support level for 1.0 | **Tier 1** | Tier 2 | Tier 2 | development only |
| Release files | `.tar.gz` (amd64, arm64), `.deb`, `.rpm` | `.tar.gz` (amd64) | `.zip`, setup program | `.tar.gz` (arm64) |
| Service | systemd unit (`lotus service install`) | rc.d script (`lotus service unit`) | Windows service (`lotus service install`, the installer) | none: run by hand |
| Install guide | [linux-install.md](linux-install.md) | [linux-install.md](linux-install.md) ("by hand") | [windows-installer.md](windows-installer.md) | [linux-install.md](linux-install.md) (notes) |
| Tested in CI | build, tests with the race detector | built and vetted only, **no test run** | tests with the race detector | tests with the race detector |
| Tested on real systems | WSL Ubuntu 24.04 (no systemd), CI | not at all | the owner's machine (service, installer) | not at all |

**Tier 1** means the project tests it and fixes problems first. **Tier 2** means it is built and supported with the limitations below. What "tested" covers is stated honestly here: see "Not tested" at the end.

## What differs

| Area | Linux and FreeBSD | Windows |
|---|---|---|
| Default configuration path | `/etc/lotus/main.conf` (FreeBSD `/usr/local/etc/lotus/main.conf`) | `C:\Program Files\Lotus\main.conf` |
| Service account | `lotus` (not root; low ports through `CAP_NET_BIND_SERVICE` on Linux) | `SYSTEM` |
| Control channel | Unix socket `/run/lotus/control.sock`, mode 0660; the peer identity is read for the audit log | a Unix socket in the program folder; only Administrators and SYSTEM can connect, so run `lotus reload` from an Administrator shell |
| Restart button of the web admin | the process exits with code 11 and systemd starts it again | a detached `lotus service restart` through the service manager |
| PHP | PHP-FPM (a Unix socket or TCP) or LOTUS-managed `php-cgi`; the panel installs PHP packages with apt or dnf when the service is root | LOTUS starts and watches `php-cgi` itself (in a job object, so they die with LOTUS); the panel downloads PHP and checks the SHA-256 |
| PHP location | the distribution's | `C:\php\<version>` for PHP installed by LOTUS; an existing PHP (XAMPP, WAMP, Laragon, ...) is used in place with its own php.ini copy |
| File names | case sensitive | case insensitive; `fspath` refuses Windows-only hazards (alternate data streams, reserved names, short names) |
| Static file speed | fastest | slower for small files (the platform's file-system cost, antivirus) |
| Log of the server | the journal (systemd) | `C:\Program Files\Lotus\logs\lotus.log` |
| Certificates | `/var/lib/lotus/certs` | `C:\Program Files\Lotus\certs` |
| HTTP/3 | UDP port as configured | the OS may refuse the UDP port; the other protocols keep working |
| Binary upgrade without a restart | `lotus upgrade` or `SIGUSR2` (Linux; FreeBSD only in the foreground, refused under rc.d; [binary-upgrade.md](architecture/binary-upgrade.md)) | not available: restart the service (requests get 30 s) |
| Signed programs | no signing for Linux packages yet | not signed yet: "Unknown publisher" at install |

## Not tested

- FreeBSD: the program, the rc.d script and the installation steps have never run on a FreeBSD host.
- macOS: nothing beyond the Go tests in CI. A launchd plist (`lotus service install`) and an installer-package script exist (2026-12-21) but have never run on a Mac; no signing or notarization.
- Linux: the packages under real systemd (including `lotus upgrade` handing the main process over to the new pid), `dnf` installs of PHP, a non-root service run of the PHP installer.
- Windows: the installer wizard and an upgrade over an older install have been run by the owner only; the service restart button has been tried by the owner only.

The list is kept in [roadmap/1.0-checklist.md](roadmap/1.0-checklist.md) and [../CLAUDE.md](../CLAUDE.md).
