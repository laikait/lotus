# `client_allow_sans`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_allow_sans <names>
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

Accept only client certificates that carry one of these subject alternative names: dns:NAME (a leading *. matches one label), email:ADDRESS, uri:URI or ip:ADDRESS. Applies on top of client_ca, and on top of the other client_allow_ lists.

### Security

A name does not say who signed the certificate: it is only as safe as the client_ca authorities. Names are compared exactly (dns and email without regard to case).

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
client_allow_sans [ "dns:*.agents.example.com", "email:ops@example.com" ]
```
