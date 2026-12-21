# `client_crl`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_crl <paths>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `paths`: list of string |
| **How often** | at most once |
| **Default** | none (revocation is not checked) |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Certificate revocation lists (PEM or DER files) of the client_ca authorities. With it, a client certificate whose serial number is on its issuer's list is refused, and so is one whose issuer has no current list: a missing or expired list refuses clients instead of letting a revoked certificate in.

### Security

Read at start and on reload only: replace the file and run `lotus reload` whenever the authority publishes a new list, and before the old one expires (its nextUpdate). Delta and indirect lists are not supported; a list must be signed by the issuer of the certificates it covers. Certificates listed in client_ca that are not authorities (pinned) are not checked against a list: remove them from client_ca instead.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_crl [ "/etc/lotus/clients-ca.crl" ]
client_auth required
```
