# Packaging, services and releases

**Status:** `lotus service`, the Windows service mode, `scripts/release.sh` and the release workflow are implemented. `.deb` and `.rpm` packages are built with nfpm (`scripts/build-packages.sh`, `packaging/`). Signed binaries are not built yet.

## Running as a service

```text
lotus service unit      [--config FILE] [--user NAME] [--binary PATH]   print the definition
lotus service install   [--config FILE] [--user NAME] [--binary PATH] [--force]
lotus service uninstall
```

**Linux (systemd).** `sudo lotus service install` writes `/etc/systemd/system/lotus.service` and prints what to run next (create the `lotus` account, `systemctl enable --now lotus`). The unit runs the server as that account, not root; `CAP_NET_BIND_SERVICE` lets it bind ports 80 and 443. `ExecReload` is `lotus reload` and `ExecStop` is `lotus stop` (graceful, 30 s for requests to finish). The control socket is `/run/lotus/control.sock` (`RuntimeDirectory=lotus`), certificates and state go to `/var/lib/lotus`, logs to `/var/log/lotus`. Hardening: `NoNewPrivileges`, `ProtectSystem=strict` (the file system is read-only except those directories: add your document roots' upload and log directories with `ReadWritePaths=`), `ProtectHome=read-only`, `PrivateTmp`, `PrivateDevices`, kernel and control-group protection, address families limited to IP and Unix sockets.

**FreeBSD.** `lotus service unit` prints an `rc.d` script; save it as `/usr/local/etc/rc.d/lotus`, make it executable and set `lotus_enable="YES"` in `/etc/rc.conf`.

**Windows.** In an administrator shell, `lotus service install --config C:\Program Files\Lotus\main.conf` registers the `LOTUS` service: starts at boot, restarts after a crash (after 2 s, 10 s, then a minute). Start it with `net start LOTUS`. Under the service manager the server's output goes to `C:\Program Files\Lotus\logs\lotus.log` (a service has no console), a stop request from the manager is a graceful stop, and `lotus reload` / `lotus status` work as on any platform. PHP through `php_backend { command ... }` needs no PHP-FPM (`docs/architecture/php.md`).

`install` never starts the service and never creates accounts or directories outside the one file or registration it describes.

Install steps for Linux, FreeBSD and macOS by hand: [../linux-install.md](../linux-install.md). The Windows installer: [../windows-installer.md](../windows-installer.md). Making a release by hand: [../releasing.md](../releasing.md).

## .deb and .rpm packages

`scripts/build-packages.sh [VERSION]` builds `lotus_VERSION_{amd64,arm64}.deb` and `lotus-VERSION-1.{x86_64,aarch64}.rpm` into `dist/` with [nfpm](https://nfpm.goreleaser.com) (the release workflow installs v2.49.0; `scripts/release.sh` calls the script when nfpm is on PATH). The definition is `packaging/nfpm.yaml`.

| What | Where |
|---|---|
| Program | `/usr/bin/lotus` |
| Unit | `/usr/lib/systemd/system/lotus.service` (`packaging/lotus.service`; a test keeps it equal to `lotus service unit --user lotus --binary /usr/bin/lotus --config /etc/lotus/main.conf`) |
| Configuration | `/etc/lotus/main.conf` (kept on upgrade, `noreplace`), `/etc/lotus/sites.d/` |
| Licences, README, examples | `/usr/share/doc/lotus/` |

The post-install script makes the `lotus` system account, and on a **first install** the first listener (80, or 8080 when busy) and, when somebody is at a terminal, asks for the first admin account and turns the web admin on at `0.0.0.0:7080` over HTTPS with a self-signed certificate (`lotus setup --tty`; with no terminal nothing is asked and the admin stays off until `lotus setup` is run; no site is made), gives `/etc/lotus` to `lotus`, enables and starts the service. An **upgrade** keeps every file and restarts the service (the unit is `Type=notify`; a restart-free switch to the new program is `lotus upgrade` after the files are in place, see [binary-upgrade.md](binary-upgrade.md)). Removing the package stops and disables the service; the configuration, certificates, logs, web directories and the account stay, also on a purge. The packages are not signed and declare no dependencies (PHP is the owner's choice, see `php.md`).

## Installing PHP from the web admin (the root helper)

The service runs as the `lotus` account with `NoNewPrivileges` and a read-only system, so it cannot run `apt-get` or `dnf`. The PHP page's **Install** button still works through a small root helper, with no sudo and no setuid file:

1. The panel writes a request, `/var/lib/lotus/php-requests/<16 hex>.req` (JSON: an id and one package prefix such as `php8.3`; for dnf `php` or `php83-php`).
2. `lotus-php-install.path` (`PathExistsGlob=…/*.req`) notices it and starts `lotus-php-install.service`, a one-shot unit that runs `lotus php-helper` as root.
3. The helper checks the request and runs `apt-get` or `dnf` itself. It writes progress to `/run/lotus-php-install/<id>.json` (a folder only root can write); the panel reads it and shows the progress bar.

What the helper refuses and does: the prefix must match `^php[0-9]{1,2}\.[0-9]{1,2}$` (apt) or `^(php[0-9]{1,3}-)?php$` (dnf), nothing else; the package list is built by the helper (the prefix's `-cgi` plus a fixed list of extension packages that the repository has), never taken from the request; a request is read without following links, at most 4 KiB, as a regular file, with unknown fields refused; every `*.req` file is deleted whether valid or not (otherwise the path unit would start the helper again); at most 8 requests per run; one run at a time (systemd serialises the unit). `lotus php-helper` itself refuses to run unless it is root and Linux.

**Limits, said plainly:** anything that runs as the `lotus` account, **including PHP scripts** (php-cgi runs as `lotus`), can write a request, so it can make root install (or update) the PHP packages of the system's repositories. It cannot choose another package, a version string or a repository, and package scripts are the distribution's own, but it is a way to make root run apt. The unit is not sandboxed (apt and dpkg write everywhere); the helper is only as safe as its checks (tested, with the prefix check and the link refusal mutation-checked). If you do not want this, `systemctl disable --now lotus-php-install.path`: the page then tells the person to install the package by hand. The packages enable the path unit; `lotus service install` writes the units too. Where systemd or the units are missing (a foreground run, a container) the button stays blocked and the page says why.

### More PHP versions: the Ondřej Surý repository button

Ubuntu and Debian carry only the PHP of their own release (Ubuntu 24.04: 8.3; Debian 12: 8.2), so the PHP page lists one version. On those systems the page shows a **More PHP versions** card with a button that adds Ondřej Surý's PHP repository (a PPA on Ubuntu, `packages.sury.org` on Debian), after a confirmation that says the server will then install and update software from it as root. It is a second action of the same helper (`add_php_repo` in the request; the request carries nothing else, so the repository is fixed in the code, `internal/phpinstall/repo.go`). Ubuntu: `add-apt-repository -y ppa:ondrej/php` (installing `software-properties-common` first when needed), then `apt-get update`. Debian: downloads `debsuryorg-archive-keyring.deb` over HTTPS (at most 1 MiB), `dpkg -i`, writes `/etc/apt/sources.list.d/php.sources` signed by that keyring, then `apt-get update`. **It is refused when the repository has no packages for the release** (the panel and the helper both check that `…/dists/<codename>/Release` exists), because a new release is often missing for months and adding the repository would only make `apt update` print errors. On Fedora, RHEL and clones the card explains that Remi's repository has to be added by hand (not built). **Extra limit:** anything running as `lotus` can ask root to add this one repository (not another), and after that root installs from it on request and on every `apt upgrade`. **Tested:** unit tests with a fake package manager, probe and downloader (Ubuntu, Debian, a missing release, other systems, already added, a failed step, the helper round trip, odd requests refused, mutation-checked). **Not tested:** a real `add-apt-repository`, a real Launchpad or sury.org, the Debian path on a real Debian, the card in a browser.

## Release installers

There are no compressed archives: each platform has an installer. `make dist` (or `scripts/release.sh VERSION`) builds the Linux `.deb` and `.rpm` packages and `SHA256SUMS`. The other installers are built on their own systems: `scripts/build-installer.ps1` (Windows, Inno Setup), `scripts/build-macos-pkg.sh` (macOS, `pkgbuild`, not signed), `scripts/build-freebsd-pkg.sh` (FreeBSD, `pkg`). Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`, which tests, builds all four on their own runners and creates a **draft** GitHub release with the files and `SHA256SUMS`; a person reads it and publishes it. The macOS and FreeBSD jobs and the Windows installer job have never run in CI.

Verify a download:

```text
sha256sum -c SHA256SUMS --ignore-missing          (Linux)
Get-FileHash lotus-X.Y.Z-windows-amd64-setup.exe  (Windows; compare with SHA256SUMS)
```

## "Unknown publisher" on Windows

The program is not signed yet, so Windows shows "Unknown publisher" (when it asks for administrator rights) and SmartScreen may warn about a download. Neither means the file is bad; it means nobody vouches for it. Until releases are signed:

- check the SHA-256 against `SHA256SUMS` from the release page;
- after checking, remove the download mark with `Unblock-File lotus.exe`.

The plan for signed releases: Authenticode-sign `lotus.exe` with a timestamp in the release workflow, using a certificate whose key lives in a hardware module or a signing service (SignPath Foundation offers signing to open-source projects free of charge; Azure's managed signing service and an OV/EV certificate are the alternatives). A signature gives the publisher name; SmartScreen reputation still needs downloads over time with a stable signer. The release workflow already has the signing steps; they switch on when the SignPath variables exist (`docs/code-signing.md`).

## Not built yet

a FreeBSD package, an MSI/MSIX for Windows, a Homebrew formula, build provenance attestations, and the signing step above.
