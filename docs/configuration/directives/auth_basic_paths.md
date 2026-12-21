# `auth_basic_paths`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
auth_basic_paths <prefixes>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `prefixes`: list of string |
| **How often** | at most once |
| **Default** | [ "/" ] (the whole site) |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The URL path prefixes that need a password, such as [ "/admin/", "/wp-login.php" ]. A prefix ends at a path segment (`/admin` covers /admin and /admin/x, not /administrator). Paths are compared after `//`, `/./` and `/../` are resolved, without regard to case. /.well-known/acme-challenge/ is always open. Needs auth_basic_users.

### Security

A prefix protects that URL path only: an application that serves the same page under another path (a PHP front controller reached as /index.php/admin/, a second site name) is not covered. Protect the whole site when in doubt.

### Example

```text
auth_basic_users "/etc/lotus/htpasswd"
auth_basic_paths [ "/admin/", "/wp-login.php" ]
```
