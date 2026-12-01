# Quick start

From nothing to a website served by LOTUS, in about ten minutes. Install first:

- Windows: [windows-installer.md](windows-installer.md) (the setup program).
- Linux: [linux-install.md](linux-install.md) (a `.deb` or `.rpm`).
- FreeBSD and macOS: the same page, "Install by hand".

A new install has **no site**. Until you add one, every request gets the plain 404 page. That is normal.

## 1. Sign in to the web admin

The installer asks for the first admin username and password (Windows: a wizard page; Linux packages: at the terminal). The admin is then at `https://YOUR-SERVER-IP:7080/`: HTTPS on port 7080, reachable from other computers, with a self-signed certificate that LOTUS made. Your browser warns about it the first time; compare the SHA-256 fingerprint it shows with the one `lotus setup` printed (Linux: at the end of the install; Windows: it is in the certificate details of `C:\Program Files\Lotus\admin-tls\admin.crt`). Open TCP 7080 in your firewall (the Windows installer offers to; on Linux see [linux-install.md](linux-install.md#the-web-admin-on-a-public-address)) and, if you can, limit the networks that may reach it.

If nothing asked for an account (an unattended install), make it now: `sudo -u lotus lotus setup` (Windows: `lotus setup` in an Administrator terminal), then restart the service.

## 2. Add a static site

Sites → **Add site**. Give the host name (`example.com`), leave the type "Static files", keep the suggested web directory, save. LOTUS checks the whole configuration, applies it without a restart, and writes a welcome page into an empty web directory.

The same from the command line:

```sh
lotus site add example.com --root /var/www/example.com --aliases www.example.com
lotus reload
```

Point the domain's DNS record at the server, or test without DNS:

```sh
curl -i -H 'Host: example.com' http://127.0.0.1/
```

## 3. A PHP site (WordPress, Laravel, ...)

PHP page → install a PHP version (Windows and Linux) or use one already on the computer. Then Sites → Add site, type **PHP**, **WordPress** or **Laravel**, and pick the PHP version. LOTUS starts and watches the PHP processes itself. Details: [architecture/php.md](architecture/php.md).

## 4. A reverse proxy or a load balancer

Sites → Add site, type **Reverse proxy**. "Send requests to" is **Static IP** (one address, such as `127.0.0.1:3000`) or **Load Balancer** (a group made on the Load Balancer page: several servers, a balancing method, health checks). Details: [architecture/proxy.md](architecture/proxy.md).

## 5. HTTPS

Server page → **HTTPS wizard**: a contact e-mail and the address. LOTUS gets and renews free certificates (ACME) for every site on the listener. The server must be reachable from the internet on port 80 or 443, and the domain's DNS must already point to it. Try the "test certificate authority" first: it has no rate limits. Details: [architecture/acme.md](architecture/acme.md).

## 6. Where things are

| | |
|---|---|
| Change settings, listeners, sites | the web admin (Settings, Listeners, Sites pages) |
| Check a file you edited by hand | `lotus config validate /path/to/main.conf` |
| Apply it | `lotus reload` (no dropped connections) |
| Which site and route would answer a URL | `lotus config explain main.conf http://example.com/path` |
| What the server is doing | `lotus status`, the Dashboard and Traffic pages |

## Next

[operations.md](operations.md) (logs, backups, certificates, monitoring), [tuning.md](tuning.md), [troubleshooting.md](troubleshooting.md), [upgrade.md](upgrade.md), the [directive reference](configuration/directives/) and the [examples](../configs/examples/).
