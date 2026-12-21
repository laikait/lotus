# `client_allow_subjects`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_allow_subjects <names>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `names`: list of string |
| **How often** | at most once |
| **Default** | any certificate the authority signed |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Accept only client certificates whose subject is one of these distinguished names, written as in SSL_CLIENT_S_DN (RFC 2253, for example "CN=alice,O=Acme"). Applies on top of client_ca, and on top of the other client_allow_ lists.

### Security

The match is exact, attribute for attribute. A name does not say who signed the certificate: it is only as safe as the client_ca authorities, so use an authority that checks the names it signs.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
client_allow_subjects [ "CN=alice,O=Acme", "CN=bob,O=Acme" ]
```
