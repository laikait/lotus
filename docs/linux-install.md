# How to install LOTUS on Linux, FreeBSD and macOS

**Linux has packages:** a `.deb` (Debian, Ubuntu) and an `.rpm` (Fedora, RHEL, Rocky, Alma, openSUSE) for amd64 and arm64, built with `scripts/build-packages.sh`. They do the setup for you; see "Install the package" below. FreeBSD and macOS have no package yet: use "Install by hand" (FreeBSD) or the macOS notes. The Windows installer is described in [windows-installer.md](windows-installer.md).

**Tested so far:** the `.deb` installed, reinstalled, removed and purged on Ubuntu 24.04 under WSL (no systemd there, so the service was not started), and the `.rpm` inspected with `rpm -qp` only. **Not tested:** either package under real systemd, an `.rpm` install on Fedora/RHEL, an upgrade from an older package, the FreeBSD rc.d script, anything on macOS.

## Install the package (Linux)

```sh
sudo apt install ./lotus_VERSION_amd64.deb          # Debian, Ubuntu
sudo dnf install ./lotus-VERSION-1.x86_64.rpm       # Fedora, RHEL, Rocky, Alma   (zypper install ./... on openSUSE)
```

Check the file against `SHA256SUMS` from the release page first. The package:

- installs `/usr/bin/lotus`, the systemd unit, `/etc/lotus/main.conf` and `/etc/lotus/sites.d/`, and the licences and examples in `/usr/share/doc/lotus/`;
- makes the system account `lotus` (no login) and gives it `/etc/lotus`;
- on a **first install**, makes the first listener (port 80, or 8080 when something holds 80) and the web admin on `127.0.0.1:7080`, then enables and starts the service. **No site is made**: every request gets the 404 page until you add one;
- on an **upgrade**, keeps all your files and restarts the service;
- on removal, stops the service and leaves your configuration, certificates, logs, web directories and the account alone (a purge too).

Then:

```sh
sudo -u lotus lotus admin passwd admin        # the web admin account (asks for a password)
sudo systemctl restart lotus                   # the admin reads its accounts at start
ssh -L 7080:127.0.0.1:7080 YOUR-SERVER        # from your computer, then open http://127.0.0.1:7080/
sudo mkdir -p /var/www/example.com && sudo chown lotus:lotus /var/www/example.com
sudo -u lotus lotus site add example.com --root /var/www/example.com --aliases www.example.com
sudo systemctl reload lotus
```

**Run the `lotus` commands that change the configuration as the `lotus` account (`sudo -u lotus lotus ...`).** LOTUS refuses to read a configuration file that is owned by another account than root or the one running the command, and the web admin writes its files as `lotus`. Run as root, `lotus config validate` would say "unsafe file". The unit lets the service write `/etc/lotus`; a site that writes files (uploads, caches) still needs its folder added with `sudo systemctl edit lotus` and `ReadWritePaths=`.

Upgrade: install the newer package the same way. Remove: `sudo apt remove lotus` or `sudo dnf remove lotus`. The rest of this page (paths, day to day, troubleshooting) applies to a package install too, with the program at `/usr/bin/lotus`.

## Install by hand (FreeBSD, or Linux without a package)

## Paths used here

| What | Linux | FreeBSD |
|---|---|---|
| Program | `/usr/local/bin/lotus` | `/usr/local/bin/lotus` |
| Configuration | `/etc/lotus/main.conf` | `/usr/local/etc/lotus/main.conf` |
| Managed files (listeners, settings, sites) | `/etc/lotus/sites.d/` | `/usr/local/etc/lotus/sites.d/` |
| Web directories | `/var/www/<site>` | `/usr/local/www/<site>` (your choice) |
| Certificates and state | `/var/lib/lotus` | set by you |
| Logs | `/var/log/lotus` (journal under systemd) | set by you |
| Control socket | `/run/lotus/control.sock` | `/run/lotus/control.sock` |
| Service account | `lotus` | `lotus` |

## 1. Download and check

From the release page, get the archive for your system (`lotus-VERSION-linux-amd64.tar.gz`, `linux-arm64`, `freebsd-amd64`, `darwin-arm64`) and `SHA256SUMS`.

```sh
sha256sum -c SHA256SUMS --ignore-missing        # macOS: shasum -a 256 -c SHA256SUMS --ignore-missing
tar xzf lotus-VERSION-linux-amd64.tar.gz
cd lotus-VERSION-linux-amd64
./lotus version
```

The archive holds `lotus`, `LICENSE`, `LICENSE-APACHE-2.0`, `THIRD_PARTY_NOTICES.md`, `README.md`, `SECURITY.md` and `examples/`. Keep the licence files with the program.

## 2. Put it in place (as root)

```sh
sudo install -m 0755 lotus /usr/local/bin/lotus
sudo useradd --system --no-create-home --shell /usr/sbin/nologin lotus      # FreeBSD: sudo pw useradd lotus -d /nonexistent -s /usr/sbin/nologin
sudo mkdir -p /etc/lotus/sites.d
sudo mkdir -p /usr/local/share/doc/lotus && sudo cp LICENSE* THIRD_PARTY_NOTICES.md /usr/local/share/doc/lotus/
```

Create `/etc/lotus/main.conf` with only this (the same file the Windows installer makes):

```
lotus_config_version 1

server {
    include "sites.d/*.conf"
}
```

The `lotus` account must be able to read `/etc/lotus` and write nothing there except what the web admin saves, so give it the folder: `sudo chown -R lotus:lotus /etc/lotus`.

## 3. Make the first listener, the admin and an account

These write the managed file `sites.d/00-lotus-server.conf`, which the web admin edits later. Run them as root (or as `lotus`) with `--config /etc/lotus/main.conf`; `--config` can be left out on Linux, where that is the default.

```sh
sudo lotus listener add http 0.0.0.0:80 --if-busy 0.0.0.0:8080       # 80, or 8080 when something holds 80
sudo lotus admin enable --address 127.0.0.1:7080
sudo lotus admin passwd admin                                          # asks for the password
sudo chown -R lotus:lotus /etc/lotus
```

The admin listens on this computer only. To reach it from another computer, use an SSH tunnel (`ssh -L 7080:127.0.0.1:7080 server`) rather than opening the port. Like on Windows, **no site is made**: until you add one, every request gets the 404 page.

Add the first site (or use the Sites page of the admin):

```sh
sudo mkdir -p /var/www/example.com && sudo chown lotus:lotus /var/www/example.com
sudo lotus site add example.com --root /var/www/example.com --aliases www.example.com
sudo -u lotus lotus config validate /etc/lotus/main.conf     # as lotus: root refuses files that lotus owns
```

## 4. Run it as a service

### Linux (systemd)

```sh
sudo lotus service install            # writes /etc/systemd/system/lotus.service (never starts it)
sudo systemctl daemon-reload
sudo systemctl enable --now lotus
systemctl status lotus
journalctl -u lotus -f                # the log
```

`lotus service unit` prints the unit without writing it (`--user NAME`, `--binary PATH`, `--config FILE` change what it contains). The unit runs LOTUS as `lotus`, not root; ports 80 and 443 work through `CAP_NET_BIND_SERVICE`. It restarts after a crash (`Restart=on-failure`), and `systemctl reload lotus` runs `lotus reload`. The file system is read-only to the service except `/var/lib/lotus`, `/var/log/lotus` and `/run/lotus`: **a site that writes files (uploads, a cache folder, PHP sessions) needs its folder added** with `sudo systemctl edit lotus`:

```
[Service]
ReadWritePaths=/var/www/example.com/uploads
```

The unit also lets the service write `/etc/lotus`, so the web admin can save. (A unit made by an older LOTUS lacks that line: run `sudo lotus service install --force`.)

The **Restart** button of the web admin works under systemd (the process exits with code 11 and systemd starts it again).

### FreeBSD (rc.d)

```sh
lotus service unit | sudo tee /usr/local/etc/rc.d/lotus > /dev/null
sudo chmod +x /usr/local/etc/rc.d/lotus
sudo sysrc lotus_enable=YES
sudo service lotus start
```

`lotus_user` and `lotus_config` can be set in `/etc/rc.conf`. A user other than root cannot bind ports below 1024 on FreeBSD without `sudo sysctl net.inet.ip.portrange.reservedhigh=0`; or use a port such as 8080 behind a firewall rule. The rc.d script has not been run on a real FreeBSD host.

### macOS

`lotus service` does not support macOS. To try LOTUS, run it in a terminal: `lotus start --config ./main.conf` (use ports above 1024, for example `lotus listener add http 127.0.0.1:8080 --config ./main.conf`). To keep it running you would write a launchd plist yourself; none is provided or tested.

## 5. Check that it works

```sh
lotus status                          # asks the running server (as root or the lotus user)
curl -i http://127.0.0.1/             # 404 page until a site matches the Host
curl -i -H 'Host: example.com' http://127.0.0.1/
```

Open the admin through the tunnel at http://127.0.0.1:7080/ and sign in with the account from step 3.

## Day to day

| Task | Command |
|---|---|
| Check the configuration | `sudo -u lotus lotus config validate /etc/lotus/main.conf` |
| Apply a change without a restart | `sudo systemctl reload lotus` (or `lotus reload`) |
| Restart | `sudo systemctl restart lotus`, or the Restart button of the Server page |
| Add / list / remove a site | `lotus site add ...`, `lotus site list`, `lotus site remove NAME` |
| Choose the default site | `lotus site default auto\|none\|NAME` |
| Reopen the log files (after logrotate) | `lotus logs reopen` |

## Upgrade

Replace the program and restart. The configuration is never touched by the program:

```sh
sudo install -m 0755 lotus /usr/local/bin/lotus
sudo systemctl restart lotus
```

Check the new archive's SHA-256 first. Keep the old binary until the new one has answered a request.

## Uninstall

```sh
sudo systemctl disable --now lotus
sudo lotus service uninstall && sudo systemctl daemon-reload
sudo rm /usr/local/bin/lotus
```

The configuration (`/etc/lotus`), `/var/lib/lotus` (certificates), logs and web directories are left on purpose; remove them by hand if you want them gone. Remove the account with `sudo userdel lotus`.

## Troubleshooting

| Problem | Cause and fix |
|---|---|
| `bind: permission denied` on port 80 | Not run through the unit (no `CAP_NET_BIND_SERVICE`), or on FreeBSD; see above. |
| `bind: address already in use` | Apache or nginx holds the port: `sudo ss -ltnp \| grep ':80 '`. Stop it, or let `--if-busy` choose 8080. |
| The admin says it cannot save | `/etc/lotus` is not owned by `lotus` (`chown -R lotus:lotus /etc/lotus`) or the unit lacks `ReadWritePaths=/etc/lotus` (`lotus service install --force`). |
| A site answers 403 | The folder in `root` has no `index.html` (directory listings are not supported) or `lotus` cannot read it. |
| `lotus reload` says no running server answered | The control socket `/run/lotus/control.sock` is owned by `lotus`: run the command with `sudo`. |
| The Restart button is missing | LOTUS was not started by systemd (it was started by hand), so it cannot be brought back; start it as a service. |

What is built and what is open: `docs/architecture/packaging.md` and `docs/roadmap/1.0-checklist.md`.
