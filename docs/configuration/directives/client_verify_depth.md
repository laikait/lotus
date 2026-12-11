# `client_verify_depth`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_verify_depth <count>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `count`: integer |
| **How often** | at most once |
| **Default** | no limit |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The most intermediate certificates allowed between a client certificate and a client_ca authority. 0 accepts only certificates the authority signed itself.

### Security

A deep chain is a longer path an attacker with a sub-authority can use; set the smallest number that fits your issuing setup.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
client_verify_depth 1
```
