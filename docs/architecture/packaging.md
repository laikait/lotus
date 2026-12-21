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
