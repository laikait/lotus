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
- on a **first install**, makes the first listener (port 80, or 8080 when something holds 80), **asks for the first web admin username and password** when you are at a terminal, turns the web admin on at `https://YOUR-SERVER-IP:7080/` (all addresses, HTTPS with a self-signed certificate that LOTUS makes), then enables and starts the service. **No site is made**: every request gets the 404 page until you add one;
- with **no terminal on standard input** (a script, CI, `ssh` without `-t`, `DEBIAN_FRONTEND=noninteractive`, or `LOTUS_SKIP_SETUP=1`) nothing is asked and the admin stays off: run `sudo -u lotus lotus setup` afterwards (see below). `apt -y` alone does not stop the question when you are at a terminal. A password is never read from the environment or the package;
- when a host firewall (ufw or firewalld) is on and you are at a terminal, **asks whether to open TCP 7080** (default yes; `LOTUS_SKIP_FIREWALL=1` skips the question). Without a terminal it only prints the command. An **upgrade** changes none of this: not the admin address, the accounts, the certificate, nor the firewall;
- on an **upgrade**, keeps all your files and restarts the service;
- on removal, stops the service and leaves your configuration, certificates, logs, web directories and the account alone (a purge too).

If the install asked for the account, the admin is ready: open `https://YOUR-SERVER-IP:7080/` after allowing TCP 7080 in the firewall (see "The web admin on a public address" below). If it did not ask (no terminal, or you pressed Ctrl+C):

```sh
sudo -u lotus lotus setup                      # asks for a username and password, makes the certificate, turns the admin on
sudo systemctl restart lotus                   # the admin starts with the service
```

Run it as the `lotus` account (`sudo -u lotus`): the configuration files belong to `lotus`, and LOTUS refuses to read them as another account. For a script, pipe the password in from wherever you keep it (never put it on the command line, and keep `set -x` off around it):

```sh
your-secret-command | sudo -u lotus lotus setup --username admin --password-stdin
```

Then add your first site:

```sh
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
| Logs | `/var/log/lotus` (the security audit log `security-audit.jsonl`; the server log is in the journal under systemd) | set by you |
| Control socket | `/run/lotus/control.sock` | `/run/lotus/control.sock` |
| Service account | `lotus` | `lotus` |

## 1. Get the program

On FreeBSD and macOS the release has a `.pkg` installer (`lotus-VERSION.pkg` for FreeBSD, `lotus-VERSION-arm64.pkg` for macOS; neither has been run on a real system yet, and the macOS one is not signed). Check it against `SHA256SUMS` first (`sha256sum -c SHA256SUMS --ignore-missing`; macOS: `shasum -a 256 -c`). To install by hand instead, build the program from the source: `go build -trimpath -o lotus ./cmd/lotus` (Go version in `go.mod`), then `./lotus version`. Keep the licence files (`LICENSE`, `LICENSE-APACHE-2.0`, `THIRD_PARTY_NOTICES.md`) with it.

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

## 3. Make the first listener and the first web admin account

These write the managed file `sites.d/00-lotus-server.conf`, which the web admin edits later. Run them as root with `--config /etc/lotus/main.conf` (FreeBSD: `/usr/local/etc/lotus/main.conf`; on macOS use a config file of your own); `--config` can be left out where that is the default.

```sh
sudo lotus listener add http 0.0.0.0:80 --if-busy 0.0.0.0:8080       # 80, or 8080 when something holds 80
sudo chown -R lotus:lotus /etc/lotus
sudo -u lotus lotus setup                                              # username and password, certificate, the admin on 0.0.0.0:7080
```

`lotus setup` asks for the first account (the password is not shown and not kept anywhere in clear), makes a self-signed certificate for the admin in `/etc/lotus/admin-tls/`, and turns the admin on at `https://YOUR-SERVER-IP:7080/` over HTTPS. Like on Windows, **no site is made**: until you add one, every request gets the 404 page. Read "The web admin on a public address" below before you open port 7080.

Add the first site (or use the Sites page of the admin):

```sh
sudo mkdir -p /var/www/example.com && sudo chown lotus:lotus /var/www/example.com
sudo -u lotus lotus site add example.com --root /var/www/example.com --aliases www.example.com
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

`lotus service unit` prints the unit without writing it (`--user NAME`, `--binary PATH`, `--config FILE` change what it contains). The unit runs LOTUS as `lotus`, not root; ports 80 and 443 work through `CAP_NET_BIND_SERVICE`. It restarts after a crash (`Restart=on-failure`), and `systemctl reload lotus` runs `lotus reload`. It is `Type=notify`: LOTUS tells systemd when it is ready, and gives it the new process ID when `lotus upgrade` switches to a new program without a restart ([upgrade.md](upgrade.md)). The control socket is `/run/lotus/control.sock` (the unit's `RuntimeDirectory`), so `sudo -u lotus lotus reload` and `lotus upgrade` find it. The PHP page's **Install** button works without root through a small helper: the packages (and `lotus service install`) also install `lotus-php-install.path` and `lotus-php-install.service`; systemd starts `lotus php-helper` as root for a request from the panel, and it installs only the distribution's PHP packages (see [architecture/packaging.md](architecture/packaging.md), "Installing PHP from the web admin", for what it checks and its limits). The file system is read-only to the service except `/var/lib/lotus`, `/var/log/lotus` and `/run/lotus`: **a site that writes files (uploads, a cache folder, PHP sessions) needs its folder added** with `sudo systemctl edit lotus`:

```
[Service]
ReadWritePaths=/var/www/example.com/uploads
```

The unit also lets the service write `/etc/lotus`, so the web admin can save. It also lets the service write under `/var/www` (the `-` in front means "ignore it when the folder is missing"), and the package gives the `lotus` account the right to make folders there with an ACL entry (`setfacl -m u:lotus:rwx /var/www`; the `acl` package is recommended): that is what lets **Add a site** make `/var/www/<site>` with its sample page. Without setfacl, or when the panel says the web directory could not be made, make the folder yourself: `sudo mkdir -p /var/www/SITE && sudo chown lotus:lotus /var/www/SITE`. (A unit made by an older LOTUS lacks that line: run `sudo lotus service install --force`.)

The **Restart** button of the web admin works under systemd (the process exits with code 11 and systemd starts it again).

### FreeBSD (rc.d)

```sh
sudo lotus service install --config /usr/local/etc/lotus/main.conf     # writes /usr/local/etc/rc.d/lotus (mode 0755)
sudo sysrc lotus_enable=YES
sudo service lotus start
```

(`lotus service install` since 2026-12-21; before that: `lotus service unit | sudo tee /usr/local/etc/rc.d/lotus` and `chmod +x`.) Create the account first: `sudo pw useradd lotus -d /nonexistent -s /usr/sbin/nologin`.

A **FreeBSD package** can be built on a FreeBSD host with `scripts/build-freebsd-pkg.sh` (uses `pkg create`; the plist, the account and the first `main.conf` are in `packaging/freebsd/`). It has **never been built or installed**: written without a FreeBSD machine.

`lotus_user` and `lotus_config` can be set in `/etc/rc.conf`. The script runs the server under `lotus supervise`, which starts it again after a crash and follows it through `lotus upgrade`. A user other than root cannot bind ports below 1024 on FreeBSD without `sudo sysctl net.inet.ip.portrange.reservedhigh=0`; or use a port such as 8080 behind a firewall rule. The rc.d script has not been run on a real FreeBSD host.

### macOS

To try LOTUS, run it in a terminal: `lotus start --config ./main.conf` (use ports above 1024, for example `lotus listener add http 127.0.0.1:8080 --config ./main.conf`).

To keep it running, since 2026-12-21: `sudo lotus service install --user _lotus --config /usr/local/etc/lotus/main.conf` writes `/Library/LaunchDaemons/dev.lotus.server.plist` (started at boot, restarted when it exits, run as the account), then `sudo launchctl bootstrap system /Library/LaunchDaemons/dev.lotus.server.plist`. The account must exist (`scripts/build-macos-pkg.sh` makes `_lotus` in its post-install step). `scripts/build-macos-pkg.sh` builds an installer package with `pkgbuild` on a Mac; it is **not signed or notarized**. The plist, the package scripts and the launchd run have **never been run on a Mac**; only the plist text is checked (it parses as XML). The web admin's Restart button and `lotus upgrade` are not available under launchd.

## 5. Check that it works

```sh
lotus status                          # asks the running server (as root or the lotus user)
curl -i http://127.0.0.1/             # 404 page until a site matches the Host
curl -i -H 'Host: example.com' http://127.0.0.1/
```

Open the admin at `https://YOUR-SERVER-IP:7080/` (from this server: `https://127.0.0.1:7080/`) and sign in with the account from step 3.

## The web admin on a public address

**What you get.** After setup the admin listens on `0.0.0.0:7080` over HTTPS. LOTUS refuses plain HTTP on an address that other computers can reach, because the password would cross the network in clear, and a new server has no domain name to get a certificate for, so LOTUS makes its own: an ECDSA P-256 certificate valid for one year, for `localhost`, the loopback addresses, the host name and the addresses of the network interfaces (add a public NAT address with `--cert-ip`). The key is readable only by the `lotus` account.

**The browser warns the first time.** That is correct: nobody vouches for a self-signed certificate. `lotus setup` prints its SHA-256 fingerprint; compare it with the one the browser shows (View certificate) before you type the password. Get the fingerprint over a channel you trust (the console of the server, or SSH), not from the page itself. When the server has a domain name, put a real certificate on the Settings page (Admin).

**The session cookie is shared by every port of the same host name.** A browser sends the admin's cookie (`lotus_admin`, `HttpOnly`, `Secure`) to every site on the same host name or IP address, whatever the port, so a site served on port 443 at the same address as the admin can see it. Do not host untrusted sites (other people's code) under the host name or IP address you use for the admin, or give the admin its own host name. Changes still need the CSRF token, which only the admin page holds.

**Open the port.** The panel is reachable from outside only when the host firewall, and your cloud provider's security group or router, allow TCP 7080:

```sh
sudo ufw allow 7080/tcp                                                      # Ubuntu with ufw
sudo firewall-cmd --permanent --add-port=7080/tcp && sudo firewall-cmd --reload   # Fedora, RHEL, Rocky, Alma
```

The package changes the firewall only when you say so: at a terminal, with ufw or firewalld on and the admin just set up, it asks "Allow TCP port 7080 now? [Y/n]" (Enter or `y` opens the port; anything else leaves the firewall as it is). Without a terminal it only prints the command. `LOTUS_SKIP_FIREWALL=1` skips the question, and `LOTUS_ADMIN_ADDRESS=0.0.0.0:PORT` (an address, never a password) moves the admin to another port when 7080 is taken.

**Limit who can reach it** (recommended). Anyone who can reach port 7080 can try to sign in; five wrong passwords from one address within ten minutes lock that address out until ten minutes after its first wrong one, and only a few password checks run at once, but a public sign-in page is still a target, and the admin can change what the server serves. Restrict it to your own networks: `sudo -u lotus lotus setup --reconfigure --allow 203.0.113.0/24` (repeat `--allow`; a reconfigure changes only the options you give), or the `allow` list on the Settings page. The check uses the address of the TCP connection, so behind a proxy it sees the proxy. Users behind one shared address (a company NAT) share the lock-out.

**The address changed, or the certificate runs out** (after a year): `sudo -u lotus lotus admin cert rotate --cert-ip NEW-IP` makes a new certificate (a new fingerprint), then restart the service.

**Locked out?** Use the console: `sudo -u lotus lotus admin passwd NAME` sets a password, `sudo -u lotus lotus admin users` lists accounts, `sudo -u lotus lotus setup --reconfigure --address 127.0.0.1:7080 --no-tls --allow any` puts the admin back on this computer only, with no network limit (a limit that lists only remote networks would also refuse the tunnel, which arrives from this computer), then use an SSH tunnel: `ssh -L 7080:127.0.0.1:7080 YOUR-SERVER` and open `http://127.0.0.1:7080/` on your own computer.

## Day to day

| Task | Command |
|---|---|
| Check the configuration | `sudo -u lotus lotus config validate /etc/lotus/main.conf` |
| Apply a change without a restart | `sudo systemctl reload lotus` (or `lotus reload`) |
| Restart | `sudo systemctl restart lotus`, or the Restart button of the Server page |
| Add / list / remove a site | `lotus site add ...`, `lotus site list`, `lotus site remove NAME` |
| Choose the default site (default: none, the 404 page) | `lotus site default auto\|none\|first\|NAME` |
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
