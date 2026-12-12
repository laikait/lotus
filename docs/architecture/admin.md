# Web admin

The web admin is a sign-in page and a dashboard, served by LOTUS on a listener of its own (the idea of LiteSpeed's WebAdmin). It is optional and off unless the configuration has an `admin` block. It never replaces the control channel: it uses the same operations (`control.Backend`) as the `lotus` command, through `internal/admin`.

**Status (2026-11-26):** the plan is built: the `admin` block, accounts, sign-in, sessions, the dashboard (status, health, listeners, sites, certificates), Reload, the Sites page (add, edit, delete), the Cache, PHP and Server pages, the Logs viewer and the Configuration editor. Certificates that LOTUS obtains itself (`tls automatic`) have a Renew button on the Dashboard (admin role): it asks the CA for a new certificate now and loads it, checked against Pebble. A certificate issued less than a day ago is not renewed again, because CAs limit duplicate certificates (Let's Encrypt: 5 a week); `acme.MinRenewAge` holds that limit.

## Layout and logo

A sidebar on the left (`#side` in `internal/admin/ui/index.html`): the logo mark and "LOTUS Admin" on top, the pages in four groups (Overview: Dashboard, Traffic; Websites: Sites, Listeners, Load Balancer, Cache; Server: PHP, Settings, Server; System: Configuration, Logs, Users), and the signed-in profile at the bottom (avatar with the first letter of the name, name, role, a Sign out button). The links keep their `data-view` and `data-admin` attributes, so the page code is unchanged: a viewer sees no System group and no Settings. Below 900 px wide the sidebar is a drawer opened by the button of a slim top bar (a link, the dimmed page or Esc closes it). The logo is `ui/favicon.svg` (a placeholder lotus mark), used as the tab icon, in the sidebar and on the sign-in card; `/favicon.ico` answers the same file. The page, script and style are sent with `Cache-Control: no-cache`, so a browser does not keep an old copy after an upgrade. The default error and welcome pages are in [default-pages.md](default-pages.md).

## Logs and Configuration (admin role only)

Both show raw data that can hold addresses, URLs and secrets, so every route needs the `admin` role, even to read.

- **Logs:** the end of a log file (the last 512 KiB; 100 to 1000 lines, newest last) with an optional text filter. The page picks a log by an id from the list the server gives (`service` for the Windows service's output file, `site.NAME.access` and `site.NAME.error` for site logs that are written to a file). It never sends a path, so no other file can be asked for. Lines are cut at 2,000 characters. On Linux the server's own output goes to the system journal, not to a file; use `journalctl -u lotus`.
- **Configuration:** edit `main.conf` or a `.conf` file directly in `sites.d` (no other path, drive or `..` is accepted). **Check** loads the whole configuration with the new text and shows the problems, without keeping anything. **Save and reload** does the same, then keeps the file (the old text stays next to it as `NAME.conf.bak`, which is not read as configuration), then reloads; if the server refuses the reload the old text is put back. A file with a mistake is never saved. Files are limited to 256 KiB of UTF-8 without NUL.
- A site file made by the Sites page shows a note: keep its first comment line and layout, or the Sites page lists it as written by hand.
- **Know what this allows:** someone who can save a configuration here can change what the server serves, reads and runs (for example a `php_backend` `command` runs a program as the service account). Admin accounts should be people who could already administer the machine. This is why the editor is for the `admin` role only, the sign-in is rate limited, and every save, refusal and undo is logged with the account and address.
- A change to the `admin { }` block itself is not applied by a reload; restart the service. Saving a mistake in it is still refused by the check.

## PHP versions (PHP page, Windows)

The panel can get PHP itself, so a machine needs no XAMPP: **Install** downloads an official build, **Settings** edits `php.ini`, **Make pool** creates the pool, **Remove** deletes a version (`internal/phpinstall`, `internal/admin/php_versions.go`).

- **Where it comes from.** The list is `releases.json` of windows.php.net (the newest version of each branch: 7.4 to the newest, NTS x64 builds, which php-cgi needs). Only `https://windows.php.net/` and, where it redirects its files, `https://downloads.php.net/` are contacted; a redirect anywhere else is refused. The version to install must be one the list offers.
- **How it installs.** Download (at most 150 MB) to a temporary file, check its SHA-256 against the list, unpack into `<version>.part` (every name is checked: no `..`, absolute path, drive letter, backslash or link; file count and size capped), check that `php-cgi.exe` is there and starts (`-v`), write `php.ini` from `php.ini-production` with an absolute `extension_dir` and the common extensions on, write `lotus-php.json`, rename to `<version>`. Any failure removes what was made. One install runs at a time; the page polls a job (`/v1/php-jobs/{id}`) while it runs, since a download takes a minute.
- **Where.** New installs go to `C:\php\<version>` (`%SystemDrive%\php`; `Installer.InstallDir`, `phpinstall.DefaultInstallDir`), the usual place on Windows. The service runs php-cgi as SYSTEM, so a folder it **makes** is locked with `icacls` (`/inheritance:r`, SYSTEM and Administrators full control, Users read and execute); if the install can't lock it, the folder is removed and the install fails. A `C:\php` that exists already is somebody else's: its permissions are not changed. Versions LOTUS installed earlier, in the `php` folder next to `main.conf` (`Installer.Home`, such as `C:\Program Files\Lotus\php\8.3.37\`), are still listed and keep working; nothing is moved. The folders are fixed; no request names a path. `Remove` deletes only a folder that holds `lotus-php.json`, and is refused while a pool's program is inside it.
- **A PHP that is already on the computer** (`internal/phpinstall/detect.go`; the "Already on this computer" list of the PHP page). `Installer.Detected` looks in `C:\php`, `C:\xampp\php`, `C:\wamp*`, `C:\laragon`, `Program Files\PHP` and PATH, runs each `php-cgi.exe -v` (one that does not start, or is not a cgi build, is left out) and skips versions LOTUS has. **Use** (`POST /v1/php-versions/use {token}`; the token is a hash of the program's path from that list, never a path) registers it where it is: a folder in `Home` with `lotus-php.json` (`php_dir` = the real folder) and a **php.ini copy** made from the one the PHP loads (or its `php.ini-production`) with an absolute `extension_dir`. The other tool's `php.ini`, `ext` folder and files are never changed; the Settings page edits the copy. **Forget** deletes only LOTUS's folder. The ionCube Loader is not offered for such a PHP (it would be written into the other tool's `ext` folder). If ordinary users can write in the PHP's folder (`icacls`: Users, Authenticated Users or Everyone with write), the list shows a warning and Use asks again, because anyone who can replace `php-cgi.exe` there could run code as SYSTEM; it is a warning, not a block. Linux has no such list: the system's php-cgi programs are offered with the versions (`/usr/bin`, `/usr/local/php*`, `/opt/php*`, Remi, Plesk and cPanel paths) and "Use" works the same way.
- **Visual C++ runtime.** PHP needs `vcruntime140.dll` and `vcruntime140_1.dll`. The panel looks for them first and, if they are missing, shows the message and the Microsoft download link instead of installing anything; the start check after unpacking catches other failures.
- **Settings and extensions.** Only a fixed list of `php.ini` settings is editable, shown in groups (limits, uploads, errors and logs, behaviour, sessions, opcode cache): sizes, numbers, On/Off switches, a few paths (error log, upload and session folders, CA files) and `disable_functions`; the page sends only the values that changed, and a path or list can be cleared with an empty value. Each value has its own pattern (a value with a newline or `;` is refused). Extensions are the `ext\php_*.dll` files the build has (opcache has its own setting). Editing rewrites only the line concerned (documentation lines in the file are left alone), keeps `php.ini.bak`, and then replaces the processes of the pools that use that version so they read it.
- **Pools and sites.** *Make pool* adds a pool named `php83` (`php83-37` if that name is taken) to the server settings file, 4 processes, `max_requests 500`, with the version's `php.ini`. The site form's PHP backend list shows `PHP 8.3.37 (php83)`, which is how a site picks its PHP version.
- **What this trusts.** The checksum comes from the same HTTPS site as the file: it protects against a damaged or swapped download, not against a compromised windows.php.net. The downloaded PHP then runs as the service account, like any pool. Everything needs the admin role; every install, removal and settings change is logged with the account and address.
- **PHP settings page** (`#phpsettings/<version>`, opened with the Settings button of a version): the settings form, the extensions and the ionCube Loader are on a page of their own, not under the version list.
- **ionCube Loader** (`internal/phpinstall/ioncube.go`; a card on the settings page; `GET|POST /v1/php-versions/{v}/ioncube`). The loader is a separate download from ionCube Ltd. **Download and enable** fetches the pack for the version from `downloads.ioncube.com` only (HTTPS, no redirect to another host, at most 40 MB) as a background job, takes the one loader file for this PHP out of it (Windows: `nonts_vc15` for PHP 7.2-7.4, `nonts_vc16` for 8.1-8.3, `nonts_vc17` for 8.4-8.5, nothing for 8.0 or 8.6; Linux: `ioncube_loader_lin_X.Y.so`, the `_ts` file for a thread-safe PHP, x86-64 or aarch64), and puts `zend_extension = "<path>"` at the top of `php.ini` (it must load before other Zend extensions). **PHP is then started with that php.ini** (`php-cgi -c ... -v`) and must report the loader; if it does not start or does not load it, `php.ini` is put back and the file removed. *Enable* and *Disable* switch the line; the pools that use the version restart. ionCube publishes no checksums, so unlike the PHP download the file is trusted on the strength of the HTTPS connection to their host, plus the start check. Checked for real on Windows (PHP 8.3.37, loader v15.5 loaded, then disabled) and in WSL Ubuntu (PHP 8.3.6).
- **Linux** (`phpinstall.LinuxManager`): PHP comes from the system's packages, not a zip.
  - *Found:* the `php-cgi` programs already installed (`/usr/bin/php-cgi*`, `/usr/lib/cgi-bin/php*`, `/usr/local/bin`, `/opt/remi/php*/root/usr/bin`) are listed with a **Use** button; each is asked for `-v` to get its version. Using one needs no root: the panel makes a folder `<config folder>/php/<version>/` with `lotus-php.json` (which names the program) and a **copy of the php.ini the system uses**, which is the file the settings editor changes, so the system's own file is never touched. The pool runs `php-cgi -c <that copy>`.
  - *Install:* the versions `apt-cache` (Debian, Ubuntu) or `dnf` (Fedora, RHEL family with Remi) offer, with **Install**. It works only when the LOTUS service runs as root; otherwise the button is off and the message gives the exact command. It runs `apt-get update` first (a stale index is the usual cause of "404 Not Found"), then `apt-get install -y --no-install-recommends` or `dnf install -y` with a fixed argument list (no shell): `phpX.Y-cgi` plus the extension packages the repository has (curl, mbstring, mysql, xml, zip, gd, intl, sqlite3, bcmath, opcache). Package names come from the package manager's own output and must match a plain-name pattern.
  - *Extensions* are packages on Linux, so they are shown (the modules PHP has loaded) but not switched here; install them with the package manager. *Remove* only stops using a version (its folder is deleted); the packages stay installed.
  - *Not covered:* repositories are never added (Ondrej's PPA, Remi): add them yourself, then the versions show up. Other package managers (yum, zypper, pacman) are not supported; a found php-cgi works everywhere.

## PHP pools and the HTTPS wizard

Both write one managed file, `sites.d/00-lotus-server.conf` (the `00` loads it first), made the same way as a site file: a marker line, a `# spec: {JSON}` line and text that must equal what the program renders from the JSON. A hand-edited server file is shown read-only and left alone. It is not listed on the Sites page; the Configuration editor can open it. Every save is checked as a whole configuration, written through a temporary file, loaded, and put back if refused, like a site change.

- **PHP pools (PHP page).** Add, edit and delete a `php_backend` that LOTUS starts php-cgi processes for: name, program (a full path such as `C:/xampp/php/php-cgi.exe`, or a bare name found in PATH), processes (1 to 64), replace a process after N requests (0 = never), timeout (1 to 600 s), optional php.ini path. A pool a site uses can't be deleted (the whole-configuration check says which site). Pools written in `main.conf` are listed with their live state but changed in the Configuration editor. **Restart** (`POST /v1/php/{name}/restart`) replaces every process of a running pool: an idle process is stopped and started again at once, a busy one finishes its request first (`phpproc.Pool.RecycleAll`); requests wait for a free process meanwhile, up to the pool timeout. A changed pool is replaced by the reload itself.
- **HTTPS wizard (Server page).** Contact e-mail, HTTPS address (default `0.0.0.0:443`), an optional plain-HTTP listener on `0.0.0.0:80` (for the HTTP-01 check) and "use the test certificate authority first". It writes the listeners `lotus-https` / `lotus-http` and `tls { acme { email, ca } }`. The listeners are applied by the reload itself (see Listeners below). **How certificates are obtained (the ACME block) cannot change while the server runs**, so the reload may say "need a restart": the wizard then keeps the file and tells the person to restart the service (the Restart button of the Server page does it). Any other refusal puts the file back. Remove undoes it the same way. Not offered when `main.conf` already has an ACME block.
- **A site with TLS off is attached to every listener by default**, and the configuration refuses a TLS-off site on an HTTPS listener. So before (or after) the wizard, limit such a site to the plain listener (Sites > Advanced > Listeners, for example `http`), or set its TLS to Automatic. The refusal names the site.
- The wizard cannot check DNS or the firewall; the page lists what is still needed (DNS pointing here, ports 80 and 443 open, TLS Automatic on the sites).

## Listeners (Listeners page)

A listener is a place where the server accepts connections: a name, an address (`host:port`), TLS on or off, and HTTP/3 (UDP on the same port number, TLS only). The page lists every listener of the configuration files with the sites that are on it, and adds, edits and deletes the ones made here, like LiteSpeed's Listeners page. The address is chosen as *this computer only* (`127.0.0.1`), *every IPv4 address* (`0.0.0.0`), *every IPv4 and IPv6 address* (`[::]`) or a specific address, plus a port. Ticking Secure moves the port from 80 to 443 while it is still one of the two, and shows the HTTP/3 box.

- **Applied at once, without a restart.** A change is written to the managed server file (`sites.d/00-lotus-server.conf`, the same file as the PHP pools; `ServerSpec.Listeners`) and loaded by a reload. `Server.Reload` binds a new listener before it publishes the new configuration, so a port that is in use fails the reload and the file is put back (the page shows the reason). A removed listener stops accepting at once and finishes the requests that are running (up to 30 s). A changed listener is a new one on the new address followed by the removal of the old one; when it needs the same port (for example HTTP turned into HTTPS on 443, or a rename) the old one is closed first, a gap of a moment, and if the new one can't be bound the old one is bound again. See `internal/server/listeners.go`.
- **Still needs a restart:** the `admin` and `metrics` addresses (changing the address you are using to read this page would cut the page off), server-wide limits and timeouts, `tls min_version`. These no longer make a reload fail: see the Settings section.
- **Who may change what.** Listeners made here (`source: managed`) are edited and deleted here. A listener written in `main.conf` or another file (`source: config`) is shown read-only; it is changed in that file on the server. The two the HTTPS wizard makes, `lotus-https` and `lotus-http` (`source: https`), are changed on the Server page. The last listener of the server can't be deleted.
- **Sites.** A site with no `listeners` chosen is on every listener, so a new listener picks it up; a TLS-off site on an HTTPS listener is refused by the whole-configuration check, and the page shows the message naming the site. The site-to-listener choice is made on the Sites form (Advanced > Listeners); the Listeners page shows the result.
- **Command line:** `lotus listener add [--https] [--http3] [--if-busy ADDRESS] NAME ADDRESS`, `lotus listener list`, `lotus listener remove NAME`; the same code and checks. `--if-busy` uses the second address when something else already holds the first (the installer's `127.0.0.1:80`, then `127.0.0.1:8080`).
- **The default port.** There is no built-in default: `address` is required. The Windows installer makes the first listener with port 80, or 8080 when another program holds 80 (XAMPP's Apache, IIS), and `127.0.0.1` unless the wizard's box "Let other computers on the network connect" is ticked. The examples and the README use `127.0.0.1:8080` because a port above 1023 needs no privilege on Unix and rarely clashes with another server.

## Load balancer (Load Balancer page; the code and API say "upstream")

A group is a set of backend servers that a proxy site sends requests to, like LiteSpeed's external apps or Nginx's `upstream`. The server side (balance methods, health checks, retries) is in `internal/proxy`; the page edits it.

- **What a group has.** A name; servers (`http://host:port`, `https://host:port` or `unix:/path`, each with a weight and a limit on requests at once); a balance method (`round_robin` by weight, `least_conn`, `random` = the less loaded of two, `ip_hash`, `uri_hash`); an optional health check (path, interval, timeout, probes in a row); retries, failures before a server is left out and for how long, requests at once for the whole group, connect/response/idle timeouts; `tls_verify` (turning it off asks for confirmation) and a CA file. Empty fields use the server's defaults. Client certificates stay file-only.
- **Where it lives.** `UpstreamSpec` in `ServerSpec.Upstreams` (`internal/sitefile/upstreams.go`), written to the managed server file `sites.d/00-lotus-server.conf` and applied by a reload; same save, check and undo as the other server settings. Names starting with `site-` are reserved for the group a proxy site with one URL makes for itself.
- **Sites.** The proxy site form (it lists the group's servers and balance method once a group is chosen) offers "One address" or a group (`proxy_group` in the site's spec; the site file then has no `upstream` block and `proxy "group"` in its route). A group that a site uses can't be deleted (the page and the API say which sites); a group written by hand or made by a proxy site is shown, not changed here.
- **Live state.** `GET /v1/upstreams` joins the configuration files with `Server.UpstreamStatus` (up or down, requests running, requests, failures per server, since the group was made). A group not applied yet shows "not applied yet"; a server shows "checking..." until its first health check has finished (or, with no health check, "no requests yet, not checked" until a request has been sent), and only then up or down. The page refreshes itself every 3 seconds. The first health probe decides at once (a server that does not answer is "down" as soon as it has been probed, not after the failure threshold), and a reload probes every server again, so "checking..." shows briefly after every change. A new group starts with "Check the servers regularly" ticked; without a check a server that is down is only noticed when a request to it fails. The page, script and style are sent with `Cache-Control: no-cache`, so a browser does not keep an old copy after an upgrade.
- **API.** `GET /v1/upstreams` (any account), `PUT /v1/upstreams/{name}` and `DELETE /v1/upstreams/{name}` (admin). 422 for a bad value or an invalid configuration (undone), 409 for a group not made here or in use.
- **Tested.** Unit tests (render and read back, validation, API incl. delete while used), and a real-binary and browser run: two backends, a proxy site on the group alternated between them, with one stopped every request went to the other and the page showed it down. Not tested: https backends with a private CA, `unix:` backends on the page, the health check taking a server out and back (only the proxy package tests cover it), `ip_hash`/`uri_hash` from the page.

## Settings (Settings page, admin role)

The server's own settings, as typed forms instead of a raw `main.conf` editor. The Configuration page no longer lists or opens `main.conf` or the managed server file (`GET/PUT /v1/config/file?name=main.conf` answers 404): anyone who can write the main file can write a `php_backend` `command`, a program run as the service account (SYSTEM on Windows). It still edits the hand-written files in `sites.d`.

- **Groups.** `default_site` (which site answers a host name that no site has: the first site, none, or a named site; applies at once), `limits` (connections, header and body sizes, timeouts), `runtime` (max procs, memory limit), `trusted_proxies`, `tls` (minimum version), `compression`, `admin` (address, session lifetime, allowed networks, certificate), `metrics` (address, path, bearer token). Each is written to the managed server file `sites.d/00-lotus-server.conf` (`SettingsSpec` in `internal/sitefile/settings.go`, merged with the PHP pools, listeners and HTTPS wizard; the `tls` block is rendered once, with the ACME block inside it). Every field is checked before it is written (ranges, durations 1 s to 24 h, sizes, CIDR lists, certificate and key together, token characters), then the whole configuration is checked, and the file is put back if refused.
- **Default site (2026-12-01).** `default_site` is a server-level directive: absent = the first site answers a host name that no site has (the old behaviour, so existing configurations do not change), `none` = nobody does and the request gets the plain 404 page, a name = that site. A named site that does not exist is refused by the whole-configuration check, so deleting the site that is the default is refused with that reason (choose another default first). With `none`, a TLS handshake for an unknown name fails (no certificate) instead of showing the first site's certificate. Set on the Settings page ("Default site"), with `lotus site default auto|none|NAME`, or by hand in a file. The Windows installer makes the sample site `localhost` answer `localhost` and `127.0.0.1` and sets `none` on a new install (an upgrade keeps its current behaviour). `[::1]` is not a valid host name for the configuration language, so the sample site does not answer it. `vhost.BuildWith` picks the default; `explain` says "no default site".
- **Three states per group.** *set here* (editable; Reset removes it), *in a configuration file* (a single-card directive can exist only once in the whole configuration, so a group written in `main.conf` or a hand-written file is shown read-only with its effective values; change it in that file), *default* (blank fields use the defaults shown in grey). The source is found by walking the loaded configuration, so it follows includes.
- **Restart notice.** `Server.Reload` applies what it can and keeps the running value of what it can't: limits and timeouts, `tls min_version`, the admin and metrics listeners, the control socket and ACME. `Server.PendingRestart(cfg)` lists those, the control protocol's `Status.restart_required` and `ReloadResult.restart_required` carry the list, and the panel shows a notice on every page until the service restarts (it survives a page reload and a new sign-in). The notice has a **Restart now** button when the panel can restart the service (see Restart below). `runtime`, `trusted_proxies` and `compression` apply live.
- **Secrets.** The metrics bearer token is never sent back by the API (`token_set` only); leaving it empty keeps it, `clear_token` removes it.
- **API.** `GET /v1/settings`; `PUT /v1/settings/{group}`; `DELETE /v1/settings/{group}` (the `admin` group can't be reset from the panel it serves). A group set in a file answers 409.
- **Residual risk.** A hand-written file in `sites.d` can still hold any block, including server-level ones, and the Configuration editor edits those. Turning that editor off is a possible follow-up.
- **Installer.** A new install's `main.conf` holds only the include line; `lotus setup` (first account, certificate, the admin on all addresses over HTTPS) makes the admin settings (no sample site any more) (see [the installer](../windows-installer.md)). Taking over an older `main.conf` automatically is not built.

## Earlier versions (Configuration page, admin role)

Every change made through the Sites page or the Configuration editor keeps the text the file had before it, in `history/<file>/YYYYMMDD-HHMMSS-<account>.conf` next to the main configuration file (a site file `sites.d/x.conf` is kept in `history/sites.d__x.conf/`). The folder is outside `sites.d`, so no include reads a version as configuration. The newest 20 per file are kept; an unchanged text is not kept twice; a change that is refused or undone keeps nothing. The page lists them (time, account, size) and **Load into editor** puts one in the editor; the normal Check and Save and reload then apply, so a restored version is checked as a whole like any edit. Names and ids are checked against fixed patterns, so no other path can be asked for. Changes made with the `lotus site` command or by hand are not recorded. History is a convenience for undoing mistakes, not an audit log: who changed what, and every sign-in, is in the security audit log ([audit.md](audit.md)) when `audit_log` is set.

## Users (admin role)

The Users page lists the accounts of the users file and adds, changes (role and/or password) and deletes them; the same file `lotus admin passwd` writes. Rules, all enforced on the server: a password has at least 10 characters; the last admin can't be deleted or demoted; you can't delete your own account or change your own role (another admin does that); changing your own password needs the current one; changing another account's password needs no old password. A changed or deleted account's sessions end at once (your own session stays when you change your own password), because a session keeps the role it was opened with. Every change is written to the server log with the account and address.

## Traffic (live statistics, any signed-in account)

Like the real-time statistics of other servers' admin panels. The page reads `GET /v1/traffic` every 3 seconds while it is open and the browser tab is visible (nothing is polled otherwise) and keeps the last 60 readings (3 minutes) in the browser. The server sends totals only, read from the atomic counters the metrics already keep (`Server.Traffic`, `internal/server/traffic.go`), so nothing is added to the request path; the page works out the rates from two readings. It shows requests per second, data sent per second, open connections against the limit, the share of errors, refused connections and dropped requests, three sparklines (requests, data, errors; drawn as inline SVG, no chart library) and a table by site (requests/s, data/s, 2xx, 3xx, 4xx, 5xx, average time, rate limited). Totals count from the start of the server; a reload does not reset them. Requests that no site answered are shown as "(no site matched)".

## New site: the web directory

For a new site the Web directory box is filled from the name as you type it: the default base plus the name, `C:/www/newsite.com` on Windows (`/var/www/newsite.com` on Linux). The box follows the name until you change it yourself; an existing site shows its own directory. "Create the web directory with a sample page" is on by default.

## Cache, PHP and Server pages

- **Cache zones (2026-12-01).** The Cache page makes zones: a name, memory (`max_size`, 1mib to 1tib, default 64mib) and the largest response kept (`max_entry_size`, not above the memory). They live in the managed server file (`ServerSpec.Caches`, `internal/sitefile/cache.go`) and are applied by a reload; `GET /v1/cache-zones`, `PUT|DELETE /v1/cache-zones/{name}` (`internal/admin/cache_zones.go`). A zone written by hand in a configuration file is listed, not changed; a zone a site uses can't be deleted. A PHP or proxy site picks a zone in its form (`cache_zone`, optional `cache_ttl` and `cache_stale` = `stale_if_error`); the site file gets a `cache` block inside the route that runs PHP (`route ~ '\.php(/|$)'`) or proxies (`route "/"`). Static sites have no such setting. Cookies, `Authorization` and private/no-store responses are never cached (server rules; `bypass_cookies` stays at its default `any`). The unknown zone name of a site is refused by the whole-config check. The running figures (below) are a separate table.
- **Cache:** a row per zone (entries, size against the budget, hits, misses, stale, evicted, purged) and a purge form: one path, everything under a path, or the whole zone, optionally for one host. Purging the whole zone asks for a confirmation. The work is done by the same functions as `lotus cache purge`.
- **PHP:** for each php-cgi pool that LOTUS starts itself (`php_backend` with `command`): the command, the wanted number of processes, how many run now, and how often one was restarted, with a Restart button; pools can be added, edited and deleted (see "PHP pools and the HTTPS wizard"). A `fastcgi_pass` backend is outside LOTUS and not listed.
- **Server:** Reload configuration, Reopen log files and **Restart LOTUS**. There is deliberately no Stop: a stop would end the page that asked for it and could not be undone from there. Stop the service from the operating system (Windows: the Start Menu entries or `Stop-Service LOTUS`; Linux: `systemctl`), or `lotus stop` from a shell.
- **Restart alert (2026-12-01).** A "Restart needed" box with the waiting items and a Restart button (or "restart by hand" when the panel cannot restart) sits in the sidebar, so it is in view on every page, and a dot marks the menu button on a narrow screen; the top notice stays. Saving a setting or the HTTPS wizard that needs a restart shows a longer warning toast. After every save the notice is read again from `/v1/status` (`refreshBanner`), so an earlier pending item is not hidden by a save that adds none.
- **Restart (2026-12-01).** The Server page has a **Restart LOTUS** button and the restart notice a **Restart now** button (admin role, after a confirmation). `POST /v1/server/restart` answers 202 and starts the restart half a second later (`internal/admin/server_pages.go`); `GET /v1/status` says `can_restart`. It is offered only when something will start LOTUS again: on Windows when it runs as a service, on Linux under systemd (`INVOCATION_ID` is set). Otherwise (a foreground `lotus start`, FreeBSD) the button is hidden, the API answers 409 and the page says to restart by hand. How: on Linux the server shuts down gracefully (running requests finish, up to 30 s) and exits with code 11 (`exitRestart`), a failure code, so the unit's `Restart=on-failure` starts it again; on Windows a detached `lotus service restart` stops the service through the service manager and starts it (a service can't start itself, and the recovery actions only run after a crash). The page then shows "Restarting LOTUS...", polls `/v1/health` and reloads when the new process answers 401 (it has no sessions, so you sign in again; 90 s without an answer shows a message). `lotus service restart` can also be run by hand in an Administrator shell on Windows.

## Sites

The Sites page works on the files of the `sites.d` folder next to the main configuration file (`internal/sitefile`, the same code as `lotus site add|list|remove`). A site has a name, aliases, a web directory, index files and TLS `off` or `automatic`, plus a **type** and the settings of the Advanced section.

**Types (templates).** The type decides the routes; they are made from fixed fields, never from typed text:

| Type | What it writes |
|---|---|
| Static files | the site only |
| PHP application | `.php` files run through the chosen `php_backend`; other URLs that are not files go to `/index.php` (front controller); PHP never runs in `/uploads/` |
| WordPress | as PHP, with `/wp-content/uploads/` never executed |
| Laravel | as PHP, serving the `public` folder inside the web directory |
| Symfony, LPHP | as Laravel: the site root is the project folder, the web directory is its `public` folder |
| Drupal | as WordPress, with `/sites/default/files/` never executed; the web directory holds Drupal's `index.php` (no sample page is written) |
| Joomla | as WordPress, with `/images/` never executed; the web directory holds Joomla's `index.php` (no sample page is written) |
| Reverse proxy | an `upstream "site-NAME"` with one backend (`http(s)://host:port`) and a route `/` that proxies to it; no web directory, no `root` line |

**Default PHP.** The first pool made is the default (`default_php` in the server file's spec); the PHP page can change it (`PUT /v1/php-default`), and the Add site form starts with it. Deleting the default pool makes the first remaining pool the default. A restart of a pool (PHP settings saved, ionCube changed, the Restart button) waits up to 10 seconds until every process runs again, so "restarted" is true when it is shown; a process busy with a longer request is replaced when that request ends.

**Advanced settings** (all optional): rate limit (requests per second, minute or hour per client, with burst), compression on/off (default: the server's), security headers (basic: nosniff, frame, referrer), symbolic links, dotfiles, `.htaccess`, error pages for 403, 404 and 500, access and error log files. Each is an enum or a strict pattern, and the whole configuration is checked before anything is kept.

**File format.** A file has the marker line, then `# spec: {JSON}` with everything the form holds, then the rendered text. It is editable only if its whole text equals what the program renders from that JSON; any hand edit (even of the JSON) makes it "written by hand" and read-only here. Files made before this format (marker and fixed lines, no spec line) are still read as static sites and upgraded on the next save. The PHP backend list in the form is the `php_backend` names of the current configuration.

- A file made here starts with a marker line and has a fixed layout. Only such a file can be edited or deleted in the admin. A file changed by hand (anything beyond that layout, or without the marker) is listed as "written by hand" and never rewritten. Sites in `main.conf` show on the Dashboard only.
- Every change is written to a temporary file, renamed into place, and the **whole configuration is checked**. If it is not valid, the old file is put back and the problems (file, line, message, hint) are shown in the form.
- A valid change is then loaded with a reload. If the server refuses the reload (for example a port it cannot bind), the file is put back too, so the files always match what runs.
- Values are checked strictly because they are written into a file: a host-name pattern for the name and aliases, an absolute web directory without quotes, backslashes, `$`, braces, control characters or `..`, plain file names for the index.
- This is a deliberate, narrow exception to "the admin API never writes source configuration files" (spec Â§9.2): only `sites.d/*.conf`, only through this package, never `main.conf`.

## Configuration

```text
server {
    admin {
        address "127.0.0.1:7080"
        # users_file "admin-users.txt"   # next to the main configuration file by default
        # session_ttl 8h
        # certificate "/etc/lotus/admin.pem"
        # certificate_key "/etc/lotus/admin.key"
        # allow [ "10.0.0.0/8" ]
    }
}
```

- A listener that is not on a loopback address is refused at validation unless `certificate` and `certificate_key` are set (the two go together).
- **`lotus setup` (2026-12-02)** is how every platform's install makes the first account and turns the admin on: it asks for a username and a password (no echo; `--tty` asks on `/dev/tty`; `--password-stdin` or `--password-file` for scripts), makes a self-signed ECDSA P-256 certificate (one year; SANs: `localhost`, the loopback addresses, the host name, the interface addresses and any `--cert-ip`) in `admin-tls/` next to `main.conf` (key mode 0600, folder 0700; Windows: an ACL for SYSTEM, Administrators and the invoking account), writes the admin block into the managed server file (`0.0.0.0:7080`, the certificate, an optional `--allow` list) and the account into the users file. The admin block is written last; a failure takes away the certificate and the account this run made. It refuses to run over an existing admin setup or accounts unless `--reconfigure` (the certificate is then kept), and never over an admin written by hand. `lotus admin cert rotate` makes a new certificate (only for one LOTUS made). Code: `cmd/lotus/setup.go`, `internal/admin/admincert.go`.
- **Known limits of `lotus setup` and the installers (2026-12-02).** The certificate and key are published by two renames, not one step: a crash between them leaves a pair that does not match, which `ReadCert` detects and `lotus setup` / `admin cert rotate` replace. The lock that stops two setups at once is an `O_EXCL` file (a leftover older than two hours is replaced), not an operating-system lock. A rollback restores the accounts file as it was read at the start, so a password changed by another process meanwhile is lost. The listener-collision check covers the managed listeners; a hand-written listener, the HTTPS wizard's or the metrics listener on the same socket is only found when the service starts. The installers decide "is the admin set up" from an admin block plus an accounts file in the default places (a custom `users_file` is not followed); a Windows install cannot return a failing exit code from the steps that start the service (it shows a message). The admin listener accepts at most 512 connections at once but has no per-address connection limit. A package install asks for the account only when standard input is a terminal.
- **Sign-in protection for a public address.** An attempt is counted before its password is checked, so parallel requests from one address cannot get past the five-failure lock-out; at most four argon2id checks (64 MiB each) run at once for all addresses together (503 with `Retry-After` otherwise, not counted as a wrong password); the table of failing addresses is bounded (10,000, oldest evicted, never wiped as a whole). The cookie is `Secure; HttpOnly; SameSite=Strict` over HTTPS. Cookies are not isolated by port, so every site on the admin's host name or IP address receives it: keep untrusted sites off that name (docs/linux-install.md).
- A change to the `admin` block is not applied by a reload; the rest of the change is, and the panel shows a restart notice until the service restarts.
- The directive pages are in `docs/configuration/directives/` (generated).

## Accounts

```text
lotus admin passwd NAME [--role admin|viewer] [--config FILE | --users FILE]
lotus admin users
```

The password is asked twice without echo; `--password-stdin` and `--password-file FILE` are for scripts and the installer. At least 10 characters. Passwords are stored as argon2id hashes in the users file (`name:role:hash`, one per line); the file is read at every sign-in, so a change works at once. `admin` may change things (Reload today), `viewer` only looks.

## API tokens (scripts and tools)

A script, a CI job or a deployment tool cannot sign in through a browser. It uses an **API token**:

```text
lotus admin token create --label "deploy script" [--role viewer|admin] [--expires 90d|2027-01-31T00:00:00Z] [--allow 203.0.113.0/24 ...] [--config FILE | --users FILE]
lotus admin token list
lotus admin token revoke ID
```

`create` prints the token once (the only time it exists in full; keep it in a secret manager) and the details on standard error. A token looks like `lotus_v1.<id>.<secret>`; the file `admin-tokens.json` next to the users file (for a users file with another name than `admin-users.txt`: the users file's name plus `.tokens.json`) keeps only the id and a SHA-256 of the secret, owner-only (mode 0600; on Windows SYSTEM, Administrators and the account running the command). The file is read at every token request, so `revoke` works at once, on open connections too, and nothing needs a reload. A role defaults to `viewer`; `--allow` limits the addresses the token may be used from (the address of the connection; `X-Forwarded-For` and the like are ignored). Rotate by making a new token, switching the client, then revoking the old id.

```sh
curl --cacert admin.crt -H "Authorization: Bearer $LOTUS_TOKEN" https://HOST:7080/v1/status
curl --cacert admin.crt -X POST -H "Authorization: Bearer $LOTUS_TOKEN" https://HOST:7080/v1/reload
```

Rules:

- **HTTPS only**, loopback included (a token sent in clear text is a token given away). Check the server with the admin certificate (`admin-tls/admin.crt`, see Security below).
- Routes: `GET /v1/status`, `/v1/health`, `/v1/sites`, `/v1/certs`, `/v1/cache` (any token) and `POST /v1/reload`, `/v1/cache/purge`, `/v1/certs/renew` (an `admin` token). Everything else behind the session check (accounts, logs, raw configuration, settings, site and listener changes) answers 403 to a token and stays for browser sessions; sign-in and the page ignore the header.
- No CSRF token is needed (a browser does not add an `Authorization` header by itself), and a request that carries both an `Authorization` header and a cookie, or two `Authorization` headers, is refused (400): there is no mixing of the two ways in.
- A wrong, unknown, revoked or expired token all get the same `401`. Five wrong tokens from one address lock that address's token use out (`429`, `Retry-After`) until ten minutes after the first of the five (so the lock can be shorter than ten minutes); this is separate from the sign-in lock-out. A token used from outside its `--allow` list gets `403`. A damaged or unsafe tokens file (readable by others on Linux, not a regular file, bad JSON) refuses every token (fail closed); a missing file means no tokens.
- Expiry uses the clock but never goes back (one mark shared by all tokens): while the server runs, a clock set back below a time that a token request already saw does not revive an expired token (one that is not asked about before the clock moves is judged by the new time). After a restart the clock is the host's; **revoke tokens before restarting with a clock corrected backwards**.
- Audit log (see audit.md): a change made with a token is recorded with the actor `token:<id>`; refusals as `admin.token_denied` (reason only, never what the client sent) and `admin.token_lockout`. The token itself is never written anywhere. Creating and revoking happen on the command line and are not recorded by the server.
- A tokens file whose folder other accounts can change is not trusted (keep it with the users file); a command that stops for over ten minutes while holding the file's lock file can lose a later change, and two commands that both find the same stale lock can both proceed. `HEAD` works wherever `GET` does. Not built: managing tokens from the panel or the API, a per-token rate limit, scopes finer than the role, mTLS for the admin listener.

## Security

- Sessions: a random 256-bit id in a cookie that is `HttpOnly`, `SameSite=Strict` (and `Secure` when the listener is HTTPS), kept in memory, ended by sign-out, expiry (`session_ttl`) or a restart. The cookie is `Secure` only with HTTPS so that the loopback `http://127.0.0.1:7080/` works.
- Every request that changes something needs the session's CSRF token in `X-CSRF-Token` (given at sign-in) and the `admin` role.
- Five wrong passwords from one address lock that address out for ten minutes. A wrong name costs as much time as a wrong password.
- The page and script are embedded in the program, with no inline script or style and no outside resources: `Content-Security-Policy: default-src 'self'`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`. Text from the server is put into the page with `textContent` only.
- `allow` is checked against the connection's address (not `X-Forwarded-For`).
- Sign-ins, failures, sign-outs and reloads are written to the log with the address and account name. Passwords are never logged.
- On Windows the users file is not protected by file mode; the installer restricts it to SYSTEM and Administrators with `icacls`. On Linux it is written with mode `0600`.

## API (`/v1`, JSON)

| Request | Role | Result |
|---|---|---|
| `POST /v1/login` `{name, password}` | none | `{user, role, csrf}` and the cookie |
| `POST /v1/logout` | any | `{ok}` |
| `GET /v1/session` | any | `{user, role, csrf}` |
| `GET /v1/status`, `/v1/health`, `/v1/sites`, `/v1/certs` | any | as `lotus.status`, `lotus.health`, `lotus.site.list`, `lotus.cert.list` |
| `POST /v1/reload` | admin | `{ok, generation, diagnostics}`; 422 with the diagnostics for an invalid configuration |
| `GET /v1/site-files` | any | `{entries: [{name, aliases, root, index, tls, template, php_backend, proxy_url, rate_requests, rate_per, rate_burst, compression, security_headers, symlinks, dotfiles, htaccess, error_pages, access_log, error_log, file, editable}], default_root, templates, php_backends, hint}` |
| `POST /v1/site-files` `{name, aliases, root, index, tls, template, â€¦settings, create_root}` | admin | `{ok, generation}`; 422 for a bad value or an invalid configuration (with `diagnostics`), 409 if the name exists |
| `PUT /v1/site-files/{name}` `{aliases, root, index, tls}` | admin | as above; 404 if missing, 409 if the file was changed by hand |
| `DELETE /v1/site-files/{name}` | admin | `{ok, generation}`; the web directory is not touched |
| `POST /v1/certs/renew` `{domain}` | admin | `{ok}` after the CA has issued the certificate (up to a minute); 404 for a name without an automatic certificate, 422 when the current one is under a day old |
| `GET /v1/traffic` | any | `{time_ms, uptime_seconds, connections, connection_limit, rejected, dropped, classes, sites: [{name, requests, class[], bytes, rate_limited, latency_seconds}], unrouted}`: running totals since the start |
| `GET /v1/php-versions` | any | `{supported, runtime_ok, runtime_message, feed_error, installed: [{version, dir, exe, ini, installed_at, pools}], available: [{branch, version, size, installed}], job}` |
| `POST /v1/php-versions` `{version}` | admin | `202 {job}`; 422 for a bad version, a missing runtime or a system without support; 409 while another install runs |
| `GET /v1/php-jobs/{id}` | any | `{id, version, state: running|done|failed, percent, message}` |
| `DELETE /v1/php-versions/{version}` | admin | `{ok}`; 409 while a pool uses it, 404 if not installed |
| `GET /v1/php-versions/{version}/ini` | any | `{settings, enabled, available, setting_info}` |
| `PUT /v1/php-versions/{version}/ini` `{settings, extensions}` | admin | `{ok, restarted}`; 422 for a refused value or unknown extension |
| `POST /v1/php-versions/{version}/pool` `{name?, processes?}` | admin | makes a pool for the version (as `PUT /v1/php-pools`); 409 if the name is taken |
| `GET /v1/php-versions/{version}/ioncube` | any | `{available, message, downloaded, enabled}` |
| `POST /v1/php-versions/{version}/ioncube` `{action: install|enable|disable}` | admin | `install`: `202 {job}`; the others `{ok, restarted}`; 422 with the reason when the loader can't be enabled |
| `GET /v1/php-pools` | any | `{pools: [{name, command, processes, max_requests, php_ini, timeout}], editable, can_restart}`: the pools of the server file |
| `PUT /v1/php-pools/{name}` `{command, processes, max_requests, php_ini, timeout}` | admin | add or replace; `{ok, generation}`; 422 for a bad value or an invalid configuration; 409 if the file was changed by hand |
| `DELETE /v1/php-pools/{name}` | admin | `{ok, generation}`; 404 if it is not in the server file; 422 if a site uses it |
| `POST /v1/php/{name}/restart` | admin | `{ok}`; 404 if no such pool runs |
| `GET /v1/listeners` | any | `{listeners: [{name, address, https, http3, source}], editable, files_valid}`; `source` is `managed`, `https` (the wizard's) or `config` (written by hand) |
| `PUT /v1/listeners/{name}` `{address, https, http3}` | admin | add, or change a managed one; `{ok, generation}`; 422 for a bad value, a port in use or an invalid configuration (the change is undone); 409 for a listener of the wizard or of a configuration file |
| `DELETE /v1/listeners/{name}` | admin | `{ok, generation}`; 409 for the last listener, a wizard's or a configuration file's |
| `GET /v1/https` | admin | `{spec, editable, listeners, acme, acme_email, files_valid, staging_ca}` |
| `PUT /v1/https` `{email, https, http, staging}` | admin | `{ok, generation}` or `{ok, restart_required, message}`; 422 as above |
| `DELETE /v1/https` | admin | as above; 404 if the wizard has not set it up |
| `GET /v1/users` | admin | `[{name, role, self}]` (never a hash) |
| `POST /v1/users` `{name, role, password}` | admin | `{ok}`; 422 for a bad name, role or short password, 409 if the name exists |
| `PUT /v1/users/{name}` `{role?, password?, current_password?}` | admin | `{ok, sessions_ended}`; 422 for the last-admin and own-role rules, 403 for a wrong current password |
| `DELETE /v1/users/{name}` | admin | `{ok}`; 422 for yourself or the last admin, 404 if missing |
| `GET /v1/config/history?name=` | admin | `{name, versions: [{id, time, who, size}], keep}` |
| `GET /v1/config/version?name=&id=` | admin | `{name, id, content}`; 404 for an id that was not made by the program |
| `GET /v1/cache` | any | the cache zones, as `lotus.cache.status` |
| `POST /v1/cache/purge` `{zone, host, path, prefix, all}` | admin | `{ok, purged}`; 422 unless exactly one of path, prefix, all; 404 for an unknown zone |
| `GET /v1/php` | any | `[{name, command, processes, alive, restarts}]` |
| `POST /v1/logs/reopen` | admin | `{ok, reopened}` |
| `GET /v1/logs` | admin | `[{id, name}]` |
| `GET /v1/logs/{id}?lines=200&filter=text` | admin | `{lines, size}` (404 for an id that is not listed) |
| `GET /v1/config/files` | admin | `{files: [{name, size, managed}], max_size}` |
| `GET /v1/upstreams` | any | `{upstreams: [{name, source, spec, balance, backends: [{address, live}], used_by}], editable, files_valid, balances}`; `source` is `managed`, `site` or `config` |
| `PUT /v1/upstreams/{name}` | admin | the group as `UpstreamSpec`; `{ok, generation}`; 422 or 409 as above |
| `DELETE /v1/upstreams/{name}` | admin | 409 if used by a site or not made here |
| `GET /v1/settings` | admin | `{valid, editable, groups, restart_groups, sources, managed, effective, defaults, token_set}` |
| `PUT /v1/settings/{group}` `{...}` | admin | `{ok, generation, restart_required, restart_items}`; 422 for a bad value or an invalid configuration (undone); 409 for a group written in a configuration file |
| `DELETE /v1/settings/{group}` | admin | back to the defaults; 404 if not set here; 409 for `admin` |
| `GET /v1/config/file?name=sites.d/x.conf` | admin | `{name, content}`; `main.conf` and the server file answer 404 |
| `POST /v1/config/validate` `{name, content}` | admin | `{ok, diagnostics}` or 422 with the problems; nothing is kept |
| `PUT /v1/config/file` `{name, content}` | admin | `{ok, generation}`, or 422 with the problems (nothing saved) |

## Not covered by tests

The unit tests and a run of the real program (sign in, status, reload, CSRF refusal, adding a site and seeing it served, a refused edit, deleting it) are done. Most pages were opened in a browser on 2026-12-01. The Listeners page was checked on a throwaway instance (add, a refused change, delete, all applied live); the installer's new wizard page and `lotus listener add` at install time were compiled and rehearsed from the command line but not run through the installer. HTTPS mode on the admin listener and a real certificate authority have no test run.
