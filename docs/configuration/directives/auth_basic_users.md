# `auth_basic_users`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
auth_basic_users <path>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `path`: string |
| **How often** | at most once |
| **Default** | none (no password) |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

A password file (htpasswd format: one `user:hash` per line; bcrypt `$2y$`, Apache `$apr1$` and `{SHA}` hashes) that protects the site, or the paths in auth_basic_paths, with HTTP Basic authentication. The file is read when the configuration loads (a missing or unreadable file stops the start or fails the reload) and again, within seconds, when it changes. Make entries with `htpasswd -B` (bcrypt).

### Security

Basic authentication sends the password with every request: use it only on a site served over https. Wrong attempts are counted per client address: 10 within 5 minutes lock that address out for 5 minutes (429). Keep the file outside the document root and readable only by the user LOTUS runs as. The Authorization header is passed on to PHP and proxied backends.

### Example

```text
auth_basic_users "/etc/lotus/htpasswd"
```
