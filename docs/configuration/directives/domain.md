# `domain`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
domain <name>
```

| | |
|---|---|
| **Contexts** | `admin` |
| **Arguments** | `name`: string |
| **How often** | at most once |
| **Default** | none |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

A public host name that points to this server (for example panel.example.com). LOTUS gets and renews a certificate for it from the ACME authority, and the admin shows it to browsers that use this name. Needs an acme block, a plain-HTTP listener on port 80 (or a port 443 listener), and certificate and certificate_key as the fallback for visits by IP address.

### Security

Only this one name is ever requested. Until the certificate is obtained, and for visits by IP address or another name, the certificate file is shown. Changing it needs a restart.

### Example

```text
address "0.0.0.0:7080"
certificate "/etc/lotus/admin.pem"
certificate_key "/etc/lotus/admin.key"
domain "panel.example.com"
```
