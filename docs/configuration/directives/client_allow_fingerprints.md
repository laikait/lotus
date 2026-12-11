# `client_allow_fingerprints`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_allow_fingerprints <sha256>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `sha256`: list of string |
| **How often** | at most once |
| **Default** | any certificate the authority signed |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Accept only these client certificates: the SHA-256 fingerprints (64 hex digits, colons allowed) of the DER certificate. Applies on top of client_ca.

### Security

A certificate that is replaced (renewed) has a new fingerprint and is refused until the list is updated.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
client_allow_fingerprints [ "3a:5b:c4:d1:77:0e:92:6f:aa:10:e3:58:b2:9d:41:7c:08:fe:23:6a:d5:19:c0:84:3b:e7:5d:2a:f6:91:0c:b8" ]
```
