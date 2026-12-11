# PROXY protocol on listeners

A load balancer that forwards TCP (HAProxy in `mode tcp`, an AWS Network Load Balancer, Cloudflare Spectrum) hides the
client: LOTUS sees the balancer's address. With the PROXY protocol the balancer sends one header at the start of each
connection naming the client, and LOTUS uses that address for everything. Versions 1 (text) and 2 (binary) are read,
as specified in HAProxy's
[proxy-protocol.txt](https://github.com/haproxy/haproxy/blob/master/doc/proxy-protocol.txt).

```
server {
    listen "edge" {
        address "0.0.0.0:443"
        protocol https
        proxy_protocol true
        proxy_protocol_from [ "10.0.2.15", "10.0.3.0/24" ]
    }
}
```

The setting is per listener, and it is the whole listener: every connection to it must start with the header. Keep a
second listener without it for anything that connects directly (a health check of your own, a person testing with
`curl`). It is on the Listeners page of the web admin too ("Behind a load balancer that sends the PROXY protocol").

## What happens to a connection

1. **The balancer's address is checked first.** A connection whose peer is not in `proxy_protocol_from` is closed
   before a byte is read (`reason="untrusted_peer"` in the metrics). This list is the only trust decision: a
   balancer in it can claim any client address, so list your balancers and nothing else. `0.0.0.0/0` and `::/0` are
   refused by the configuration check, and so is a list on a listener without `proxy_protocol true`.
2. **It takes a connection slot** (`max_connections`) and one of **128 pending-header slots** shared by all listeners.
   When those are all in use, the connection is closed at once (`pending_limit`).
3. **The header is read outside the accept loop**, before TLS, with a deadline of **3 seconds from the accept** (a
   client that sends a byte now and then does not extend it; `timeout`). A connection without a header, with a
   malformed one, or that ends before its header is complete is closed (`invalid_header`). Nothing is sent back: there
   is no protocol to answer in yet.
4. **The client address replaces the peer.** It is the connection's address from now on, so the access log,
   `match client_ip`, `{remote_ip}`, `rate_limit`, `.htaccess` `Require ip`, the `.htaccess` password lock-out,
   PHP's `REMOTE_ADDR` and `REMOTE_PORT`, the `X-Forwarded-For` sent to upstreams and `ip_hash` all use it.
   `max_connections_per_ip` is counted by this address (IPv6 by /64), with no exemption.
5. **`Forwarded` and `X-Forwarded-For` are not read** on such a listener, even when the address of the header or the
   balancer is in `trusted_proxies`: the header is the one source.

Headers that carry no client (version 1 `UNKNOWN`, version 2 `LOCAL`, as AWS health checks send, and version 2 with
an unspecified family) are accepted; the client is then the balancer itself. Version 2 TLVs (TLS details, AWS VPC
endpoint, Cloudflare data) are checked for sound framing and otherwise ignored, and so is the CRC32C TLV. A version 2
header with a UNIX-socket or UDP address is refused. Bytes that arrive together with the header (the TLS ClientHello,
the first request) are kept.

## Limits

- **Not with HTTP/3.** QUIC runs over UDP and carries no PROXY header; the configuration check refuses `http3 true`
  with `proxy_protocol true`. Serve HTTP/3 on another listener if the balancer passes UDP through.
- **All or nothing per listener**: there is no "header optional" mode (it would let a client that connects directly
  choose its own address).
- The admin and metrics listeners and the control socket do not take the header.
- Nothing is sent to backends: LOTUS does not speak the PROXY protocol to upstreams.
- The destination address in the header is not used (`SERVER_ADDR` is still the local socket's address).

## Changing it while running

The listener settings apply on a reload, like any listener change: a changed listener on the same port is closed
and opened again at once (a moment without accepting). Connections already accepted keep the address they came in
with, but every request that starts after the reload is checked against the new settings of a listener of the
same name: a connection that came with a header is cut unless that listener still reads headers from its
balancer, and a direct connection is cut once that listener expects headers. **Turn it on at the same time on the balancer and in LOTUS**: while they disagree every connection fails (a
balancer that sends a header to a listener without it gets a "400 Bad Request" or a failed TLS handshake; a listener
that expects one closes connections that have none). A gentle way is a second
listener with the header on another port, then moving the balancer's target.

Connections whose header is still being read when their listener goes away are handled by why it goes:

- **A reload that replaces or removes the listener** closes them at once. They were checked against the old
  `proxy_protocol_from`, which may no longer list their balancer. Connections that had sent their header already
  finish the request they are running (like any listener a reload removes) and are then closed; a new request on
  them (an HTTP/2 stream, or a first request that comes late) follows the rule above.
- **A stop** closes them at once; it does not wait for them.
- **A binary upgrade** lets them finish (at most 3 seconds, and never past the upgrade's own deadline) and serves
  them: the balancer gave them to the old process, and the new one never sees them. The new process reads the
  headers of the connections it accepts itself, with its own settings.

## Load balancer settings

- **HAProxy**: `server web1 10.0.1.5:443 send-proxy-v2` (or `send-proxy` for version 1) in a `mode tcp` backend.
- **AWS Network Load Balancer**: turn on "Proxy protocol v2" in the target group's attributes, and turn **client IP
  preservation off** (`preserve_client_ip.enabled = false`; it is on by default for instance and ECS targets). With
  it on, every connection whose client address AWS preserves arrives from that client's own address, which is not
  in `proxy_protocol_from`, and is refused, while the health checks (from the balancer's addresses) still pass.
  Some traffic keeps the balancer's address even then (an IPv6 client reaching IPv4 targets, an IPv4 client reaching
  IPv6 targets, traffic through PrivateLink), so only part of it may fail, which is easy to miss. List every private address the
  balancer's nodes connect from in `proxy_protocol_from` (one per zone, plus the secondary addresses if the
  balancer has any configured; they are shown on the balancer's network interfaces), not the whole subnets: anything else running in those subnets could connect directly and claim any client address. Also let
  only the balancer reach the port (a security group on the targets that allows the balancer's security group).
  Its health checks send a header too, which LOTUS accepts.
- **Cloudflare Spectrum**: choose PROXY protocol v1 or v2 for the application. **Do not list Cloudflare's public
  address ranges**: every Spectrum customer connects from them, so another customer's application pointed at your
  server could send a header claiming any client address. Use Cloudflare's dedicated egress IPs for Spectrum
  (addresses only your account uses) and list those. A Spectrum application with a private (virtual network) origin
  can't send the PROXY protocol, so it can't reach a listener with `proxy_protocol` on.

ACME HTTP-01 and TLS-ALPN-01 checks arrive through the balancer like any client, so they work when the balancer
forwards the port with the header.

## Metrics

| Name | Type | Labels | |
|---|---|---|---|
| `lotus_proxy_protocol_pending` | gauge | | connections whose header is being read |
| `lotus_proxy_protocol_rejected_total` | counter | `reason` | `untrusted_peer`, `invalid_header`, `timeout`, `pending_limit` |

A refused connection is logged (at most about five lines a second; the rest are counted in the next line as
`similar_events_not_logged`) with the listener and the peer's address. Logging never holds a connection up: when
the log output is slow or blocked the lines wait in a small queue and are dropped once it is full (the counter
above still counts every refusal).

## Code and tests

- `internal/proxyproto`: the parser (standard library only), with tests and `FuzzRead`.
- `internal/server/proxy_protocol.go`: `proxyListener` (the check of the peer, the pending slots, the reader
  goroutines, the hand-over on close) and `proxyConn` (the client's `RemoteAddr`, the bytes read past the header).
- Config: `proxy_protocol`, `proxy_protocol_from` in `internal/config/schema/default.go` (`validateProxyProtocol`),
  `model.Listener.ProxyProtocol/ProxyFrom`; the Listeners page in `internal/sitefile/server.go` and
  `internal/admin/listeners.go`.
- Tests: `internal/server/proxy_protocol_test.go` (versions 1 and 2, IPv6, HTTPS with HTTP/2, `match client_ip`,
  the access log, ignored forwarding headers, per-address limits, slow and silent clients, the pending limit, a
  close while a header is pending, reload on and off, requests on connections accepted before a reload, a blocked
  log output) and the `TestSecurityProxyProtocol*` tests in the security
  suite.
