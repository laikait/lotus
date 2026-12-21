# Application tests

`internal/apptest` runs real PHP applications behind the real LOTUS binary. Each site is made with `sitefile` (the web admin's own code), so the **site templates** of the admin are what is tested: the file the Sites page writes for a WordPress or Laravel site must run that application.

They are off by default (they download the applications, need PHP and a database, and take a minute or two). Turn them on with environment variables:

| Variable | Meaning |
|---|---|
| `LOTUS_APPTEST_CACHE` | a folder for downloads (the WordPress zip, the Laravel project, Composer's cache); setting it turns the tests on |
| `LOTUS_PHP_CGI`, `LOTUS_PHP` | the `php-cgi` and `php` programs (default: found in PATH). PHP 8.2 or newer for Laravel 12 |
| `LOTUS_APPTEST_DB` | `host:port` of a MySQL or MariaDB server that accepts user `root` without a password. The WordPress test makes its own database and drops it afterwards. Use a throw-away server, not one that holds data (`mysqld --skip-grant-tables --datadir=<new folder> --port=3399` works) |
| `LOTUS_PHP_FPM` | the `php-fpm` program, for the PHP-FPM test (default: `php-fpm` in PATH, or the newest `/usr/sbin/php-fpm*`). Not on Windows |
| `LOTUS_COMPOSER` | the Composer command (Laravel, Symfony, Drupal) |
| `LOTUS_JOOMLA_SERIES` | the Joomla series to download (default `5`; `6` needs PHP 8.3) |
| `LOTUS_DRUPAL_VERSION` | the Composer constraint for `drupal/recommended-project` (default `^10`; 11 needs PHP 8.3) |

```text
go test ./internal/apptest -run . -v -timeout 30m
```

## What is checked

**WordPress** (latest release; the 7.x line at the time of writing): the installer page and the install step; the front page, a post by id, and the REST API with plain permalinks; signing in and the dashboard; saving pretty permalinks (`/%postname%/`) and then serving `/hello-world/`, `/sample-page/`, the feed and `/wp-json/` through the template's front controller; a missing page is a real 404; a static script is served with a JavaScript content type; an upload through the media screen and the uploaded file's URL; a `.php` file placed in `wp-content/uploads` is never run (403); a text file there is served; `.htaccess` is not served.

**Laravel** (`laravel/laravel` from Composer; 12.x at the time of writing): the welcome page, `/up`, `/index.php/up` (PATH_INFO), Laravel's own 404 for an unknown URL, nothing outside `public/` reachable (`.env`, `artisan`, `composer.json`, `vendor/`, the log, `.git`), a static file of `public/`, and a POST that Laravel answers itself (419 or 405).

**Laravel over PHP-FPM** (`TestLaravelOverPHPFPM`, Unix only): the same Laravel checks, but the site's `php_backend` is `fastcgi_pass "unix:..."` to a `php-fpm` that the test starts itself (as the current user, with its own configuration and socket in a temporary folder), not a php-cgi pool that LOTUS starts.

**Symfony** (`symfony/skeleton`, with one small controller added by the test): a route, the request as Symfony sees it (path, base URL, query string), PATH_INFO (`/index.php/...`), Symfony's own 404, a POST, a static file of `public/`, nothing of the project outside `public/` reachable, a PHP file in `uploads/` refused, HEAD.

**Joomla** (newest stable of the series from GitHub, installed with its command line installer into a throw-away database): the front page, `index.php`, a component URL, URLs without `index.php` (search-engine friendly URLs with rewriting on), PATH_INFO, a real 404, signing in to the administrator and a settings page, a static stylesheet with the right type, a PHP file in `images/` refused, `configuration.php` not leaking, `.git` not served.

**Drupal** (`drupal/recommended-project` plus Drush, installed once into SQLite and kept in the cache): the front page, a linked stylesheet served from disk, clean URLs and PATH_INFO, Drupal's own 404, signing in and two administration pages, nothing outside `web/` reachable, `.htaccess` and the SQLite file refused, `settings.php` not leaking, a PHP file in `sites/default/files/` refused.

## Results (2026-11-26)

All five pass on Windows with XAMPP's PHP 8.2.12 (ZTS) and MariaDB 10.4: WordPress, Laravel, Symfony (7.x skeleton), Joomla (5.x) and Drupal (10.x). The newest Joomla 6 and Drupal 11 need PHP 8.3 and were not run. Nothing was run with PHP-FPM or in CI.

## In CI

The `apps` job of `.github/workflows/ci.yml` runs all five on `ubuntu-latest`: it installs `php-cgi`, the PHP extensions, MariaDB and Composer with apt, runs apt's MariaDB with `skip-grant-tables` on loopback port 3306 (the tests log in as root with no password, or a dummy one for Joomla's installer; the runner is thrown away after the job; a copy of `mariadbd` started by hand in a temp folder is blocked by Ubuntu's AppArmor profile), and runs `go test ./internal/apptest`. It runs nightly, on pushes to `main` and by hand, not on pull requests, because it downloads WordPress, Joomla and the Composer projects each time (there is no download cache yet) and a download that fails is not a LOTUS bug. The job was written on 2026-12-01 and passed in CI the same day, after two fixes (a MariaDB copy started by hand is blocked by AppArmor; Joomla's installer needs a non-empty database password, which only `skip-grant-tables` accepts). The first run took about 1.5 minutes, so a download cache is not needed yet.

## Results on Linux (2026-12-01)

All five pass on Ubuntu 24.04 (WSL 2) with PHP 8.3.6 (`php-cgi`, NTS), MariaDB 10.11 and Composer 2.7, run as a non-root user. WordPress, Laravel, Symfony and Joomla passed at once. The Linux run found three things, now fixed:

- **Drupal files route (a LOTUS bug).** Drupal makes aggregated CSS/JS and image styles under `sites/default/files/` on the first request for them. The Drupal site template answered 404 for a file that did not exist yet there. The template now falls back to `index.php` for that folder (PHP is still never run from it). The Windows run passed only because the files already existed in the cache; a fresh Drupal install exposes it.
- **Drush on Linux (a test bug).** `vendor/drush/drush/drush` is a shell script on Linux, so `php` printed it and exited 0 without installing. The test now runs `drush.php` and fails if no `settings.php` appears.
- **The SQLite path (a test bug).** `--db-url=sqlite://sites/default/files/.ht.sqlite` made Drush read `sites` as a host, so the database was created in `web/default/files/`, and the check that `/sites/default/files/.ht.sqlite` is refused tested a file that did not exist. The URL is now `sqlite://localhost/sites/default/files/.ht.sqlite`. A cache made before this change keeps the old install: delete `drupal-project/web/sites/default/settings.php`, `web/sites/default/files` and `web/default` to install again.

`TestLaravelOverPHPFPM` (PHP-FPM 8.3 on a Unix socket, `fastcgi_pass "unix:..."`) passed on the same machine on 2026-12-01 with no change to LOTUS needed. It also passes in the `apps` CI job (`php-fpm` from apt).

The Linux binaries were cross-compiled on Windows and run in WSL; Go was not installed there, so a stand-in `go` script handed the prebuilt server to the test.


## PHP-FPM in containers (2026-12-21)

`TestPHPFPMContainer` (`internal/server/php_fpm_container_test.go`) starts the official `php:X.Y-fpm-alpine` image with docker, mounts the site's folder at the same path, publishes php-fpm's port on loopback and runs LOTUS against it over TCP FastCGI: index, query string, a POST body, a status and header set by PHP, a 2 MB response, `PATH_INFO`, a missing script (404) and a cookie. Run it with `LOTUS_FPM_IMAGE=php:8.3-fpm-alpine go test -run TestPHPFPMContainer ./internal/server`; it skips without the variable or without docker. The CI job `php-fpm` runs it for 8.1, 8.2, 8.3 and 8.4 (nightly, on main, by hand). **It has not been run yet**: this machine has no docker, so the test is checked only for compiling and skipping.
