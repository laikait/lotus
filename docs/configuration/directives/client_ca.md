# `client_ca`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

## In `admin`

```text
client_ca <paths>
```

| | |
|---|---|
| **Arguments** | `paths`: list of string |
| **How often** | at most once |
| **Default** | none |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

PEM files with the authorities whose client certificates may reach the admin (with client_auth required). Only these are trusted, not the system's authorities.

### Security

Use an authority made only for this: anyone it signs a client certificate for can reach the sign-in page.

### Example

```text
address "0.0.0.0:7443"
certificate "/etc/lotus/admin.pem"
certificate_key "/etc/lotus/admin.key"
client_ca [ "/etc/lotus/admin-clients-ca.pem" ]
client_auth required
```

## In `site`

```text
client_ca <paths>
```

| | |
|---|---|
| **Arguments** | `paths`: list of string |
| **How often** | at most once |
| **Default** | none |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

PEM files with the certificate authorities whose client certificates are accepted (needed when client_auth is optional or required). Only these are trusted; the system's authorities are not.

### Security

Whoever holds a key of one of these authorities can sign a certificate that this site accepts. Keep to the authority that issues your clients' certificates. Read at start and on reload.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
```
