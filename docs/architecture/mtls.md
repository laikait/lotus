# Mutual TLS (client certificates)

A site can ask https clients for a certificate and refuse the ones it does not trust. The check is per site, so a
public site and a protected one can share a listener, and visitors of the public site are never asked for a
certificate (no browser prompt).

```
site "api.example.com" {
    listeners [ "https" ]
    tls manual
    certificate "/etc/lotus/api.pem"
    certificate_key "/etc/lotus/api.key"

    client_auth required                      # off | optional | required
    client_ca [ "/etc/lotus/clients-ca.pem" ] # the authorities whose clients are accepted
    client_verify_depth 1                     # optional: intermediates allowed (0 = signed by the authority itself)
    client_allow_fingerprints [               # optional: only these certificates
        "3a:5b:...:9c"
    ]
}
```

| Directive | Meaning |
|---|---|
| `client_auth` | `off` (default); `required`: a connection without a certificate that a `client_ca` authority signed is refused; `optional`: a client without a certificate gets in, anonymously, a client with a wrong one is refused. |
| `client_ca` | PEM files (several certificates each; at most 1 MiB a file and 256 certificates in all). Only these are trusted; the system's authorities are not. Needed when `client_auth` is not `off`. A certificate that is not a CA can be listed too: that trusts exactly that certificate (pinning; it is trusted as itself, never as an authority for other certificates, and the depth rule counts it as a chain of its own). With a pinned certificate in the list the authorities' names are not sent as a hint, so a client with several certificates has to choose the right one itself. A file that can't be read, or that holds no certificate, stops the start or fails the reload. |
| `client_verify_depth` | The most intermediates between the client certificate and the authority (0 to 10). Not set: no limit of its own, but a client can send at most 12 certificates in all. |
| `client_allow_fingerprints` | SHA-256 fingerprints of the client's certificate (`openssl x509 -in client.pem -noout -fingerprint -sha256`). A renewed certificate has a new fingerprint. |

The directives belong to the site and are not for tenants to set (`TenantForbidden`). `lotus config validate` refuses
a site that sets `client_auth` without `client_ca`, one with `client_ca`/depth/fingerprints but no `client_auth`, a
bad fingerprint, `tls off`, and a site attached to a plain-HTTP listener or to a listener with `http3 true`.

## What is checked, and when

1. **At the handshake.** The server picks the site by SNI, the same way as for the certificate. For a protected
   site it asks for a client certificate and verifies the chain against that site's `client_ca` pool (client
   authentication key usage, validity at this moment), then the depth and the fingerprint list. A refusal ends the
   TLS handshake: no HTTP is exchanged. The key usage of the certificate must allow signing (a certificate whose
   key usage lacks `digitalSignature` is refused). Session tickets are off for these connections, so every
   connection shows its certificate. The server certificate and the policy come from the same site, chosen once
   by SNI. The authorities' names are sent to the client as a hint of which certificate to offer, unless they
   are too long for the protocol (about 16 KiB together); then the client offers whatever it has, and the
   verification is the same.
2. **On every request.** The same check runs again on the certificates of the connection, against the policy of
   the configuration the request uses, and the request must belong to the site that the handshake was made for.
   Otherwise the answer is **421 Misdirected Request**. This closes three holes: an HTTP/2 (or HTTP/1.1) connection
   opened for a public site and used with another site's `Host` (including a connection without SNI, which gets the
   default site); a reload that tightened a policy, changed the authority file or turned an optional site into a
   required one, while connections were open; a certificate that expired while its connection stayed open. The
   client reconnects and is checked by the new policy. A successful verification is reused for the same
   certificates for at most 10 seconds (and never past the expiry of any certificate in the chain), so the check
   costs about one hash of the certificates per request; a reload starts it over. A change that matters (a new
   authority, a tightened mode) takes effect at once because a reload builds a new policy; only an expiry or a
   revoked-by-removal certificate can take up to 10 seconds more.
   The handshake's site is found by looking the SNI name up in the *current* table, so a reload that moves a
   name (an alias) from one site to another lets an open connection use the new site if its certificate
   satisfies the new site's policy: the policy is always checked, only the "was made for this site" rule follows
   the table.

TLS 1.2 renegotiation and TLS 1.3 post-handshake authentication are not used: the certificate is asked for in the
first handshake only.

## What a PHP script sees

On a protected site, PHP gets (as FastCGI parameters, set by the server from the verified certificate):

| Variable | Value |
|---|---|
| `SSL_CLIENT_VERIFY` | `SUCCESS` with a verified certificate, `NONE` for an anonymous client (`optional`) |
| `SSL_CLIENT_S_DN`, `SSL_CLIENT_I_DN` | subject and issuer, RFC 2253 form (`CN=alice,O=Example`; attributes of one relative name are joined with `+`) |
| `SSL_CLIENT_M_SERIAL` | serial number, hexadecimal |
| `SSL_CLIENT_FINGERPRINT` | SHA-256 of the certificate, lowercase hexadecimal |

Control characters in a name are replaced by `?`. A script on an `optional` site must test `SSL_CLIENT_VERIFY` itself. A request header cannot forge these: they are
not read from the request, `.htaccess` `SetEnv` can not set a name starting with `SSL_CLIENT_`, and on a protected
site the request headers `X-SSL-Client-*` and `SSL-Client-*` (any case, `-` or `_`) are removed before the request
goes anywhere. Proxy sites do not get the identity (see the limits); only a site with `client_auth` strips those
headers, so on other sites they pass as ordinary headers.

## Cache

A site with `client_auth` is never cached by LOTUS (PHP and proxy routes bypass the cache zones): the cache key has
no client in it.

## Audit log and metrics

- `tls.client_auth_denied`: a handshake refused. `reason`: `no_certificate`, `untrusted` (wrong authority, expired,
  wrong key usage, too many certificates), `depth`, `fingerprint`. Go reports no finer cause for a certificate that
  fails earlier; those count as `untrusted`.
- `http.client_auth_misdirected`: a request answered 421. `reason`: `site_mismatch` (the handshake was for another
  site), `no_certificate`, `untrusted`, `depth`, `fingerprint` (the policy changed or the certificate expired
  since the handshake), `no_tls`.

Both are request-lane records (rate limited, see [audit.md](audit.md)) with the site, the listener and the client
address. The certificate's name is never written. Metric: `lotus_client_auth_total{site,outcome}` with `verified`,
`anonymous` and `refused` (handshakes the policy refused and 421 answers) ([metrics.md](metrics.md)).

## Limits (version 1)

- **HTTP/3 is not supported for these sites:** a site with `client_auth` can not be attached to a listener with
  `http3 true` (the configuration is refused), and a request that arrives over HTTP/3 anyway (a QUIC connection
  that outlived a reload) is answered 421.
- **No revocation:** there is no CRL or OCSP check. To stop trusting a client, replace its authority in `client_ca`,
  or list fingerprints with `client_allow_fingerprints` and remove the entry; both take effect on a reload and for
  open connections at their next request (within 10 seconds for a change that is not a new configuration). The
  fingerprint list can't be empty: to revoke the only entry, replace it with a fingerprint that matches nothing
  (64 zeros) instead of removing the directive, which would let every certificate of the authority in.
- **No allow-list by subject or SAN**, only by fingerprint.
- **No identity for proxy sites:** `forward_identity` (sending the verified identity to a backend) is not built.
  A proxy site can still require a certificate; the backend sees an ordinary request.
- **`GODEBUG=http2server=0`** (HTTP/2 turned off in Go) is not supported together with `client_auth`: protected sites offer `h2` in the handshake regardless.
- **A reload that happens during a handshake** can make a site that was public protected between two steps of the
  handshake: the server presents the certificate without asking for a client certificate, and the first request is
  answered 421 (the client then connects again and is asked). Nothing is served without the check.
- **Go's FIPS mode** (`GODEBUG=fips140=on`) is not supported with `client_auth`: LOTUS checks client chains itself
  (crypto/tls does not for this mode of asking), without the extra key-size rules of that mode.
- **A certificate is not bound to a session:** tickets are off, so every new connection is a full handshake.
- **The admin listener and the metrics listener** do not support client certificates.
- **The panel (Sites page) does not edit these directives.** A site that has them is hand-written configuration and
  shows as read-only there.
- The `lotus compat nginx convert` translator still lists `ssl_verify_client` as unsupported.
- An expired intermediate or authority file is read at start and on reload only; replace the file, then reload.
- `required` with only an optional-hinting client: a client that does not send a certificate when asked (some
  tools do not) is refused; that is the purpose of `required`.
