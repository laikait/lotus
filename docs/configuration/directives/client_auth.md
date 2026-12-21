# `client_auth`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_auth <mode>
```

| | |
|---|---|
| **Contexts** | `site` |
| **Arguments** | `mode`: one of off|optional|required |
| **How often** | at most once |
| **Default** | off |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Asks https clients for a certificate (mutual TLS). required refuses a connection without a certificate that a client_ca authority signed; optional lets clients without one in, anonymously, but refuses a wrong one. Proxy backends get X-SSL-Client-* headers. PHP scripts read the result in SSL_CLIENT_VERIFY (SUCCESS or NONE) and, for a verified client, SSL_CLIENT_S_DN, SSL_CLIENT_I_DN, SSL_CLIENT_M_SERIAL and SSL_CLIENT_FINGERPRINT.

### Security

The check is made when the connection opens and again for every request, against the configuration current at that moment. A site that uses it must be on https listeners only, without HTTP/3. Responses of PHP and proxy sites are not cached while it is on.

### Example

```text
listeners [ "secure" ]
tls manual
certificate "/etc/ssl/example.pem"
certificate_key "/etc/ssl/example.key"
client_ca [ "/etc/lotus/clients-ca.pem" ]
client_auth required
```
