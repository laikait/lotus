# `client_auth`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

## In `admin`

```text
client_auth <mode>
```

| | |
|---|---|
| **Arguments** | `mode`: one of off|required |
| **How often** | at most once |
| **Default** | off |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

required: a browser or script must show a client certificate signed by one of the client_ca authorities before it can even reach the sign-in page. The password is still asked for (two separate checks). Needs certificate and client_ca.

### Security

A client without a valid certificate is refused in the TLS handshake. Certificates are checked against client_ca only (no revocation lists: remove the authority or rotate it, then restart). Changing it needs a restart.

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
client_auth <mode>
```

| | |
|---|---|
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
