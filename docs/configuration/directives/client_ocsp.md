# `client_ocsp`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_ocsp <mode>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `mode`: one of off|soft|hard |
| **How often** | at most once |
| **Default** | off |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Ask the OCSP responder named in the client certificate (its Authority Information Access) whether the certificate is revoked. soft: a certificate the responder reports revoked is refused, and one it can not answer for (no responder, no reply, a bad reply) is let in. hard: only a signed `good` answer lets a client in; no answer refuses it. Answers are cached until their nextUpdate (at most an hour); a failure is remembered for 30 seconds.

### Security

The responder's address comes from the certificate, which an authority you trust signed, but LOTUS then makes an outgoing HTTP request to it from the server: with a private authority that may be an internal address. At most 8 requests run at once, each ends after 3 seconds, redirects are not followed, and answers are checked against the issuer's key. soft fails open: use hard, or client_crl, when a revoked certificate must never get in. A pinned certificate (listed in client_ca without being an authority) has no issuer and is not checked.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_ocsp hard
client_auth required
```
