# `auth_basic_realm`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
auth_basic_realm <text>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `text`: string |
| **How often** | at most once |
| **Default** | Restricted |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The name the browser's password dialog shows. Needs auth_basic_users.

### Security

None.

### Example

```text
auth_basic_users "/etc/lotus/htpasswd"
auth_basic_realm "Staff only"
```
