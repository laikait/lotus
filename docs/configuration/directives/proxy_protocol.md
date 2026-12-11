# `proxy_protocol`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
proxy_protocol <enabled>
```

| | |
|---|---|
| **Contexts** | `listen` |
| **Arguments** | `enabled`: bool |
| **How often** | at most once |
| **Default** | false |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Every connection must start with a PROXY protocol header (version 1 or 2), as HAProxy (send-proxy, send-proxy-v2), an AWS Network Load Balancer or Cloudflare Spectrum send it; the client address and port come from the header. Needs proxy_protocol_from. A connection without a valid header within 3 seconds is closed. Not with http3.

### Security

Only the load balancers in proxy_protocol_from may connect; anyone else is refused. With the header, Forwarded and X-Forwarded-For are not read on this listener, whatever trusted_proxies says.

### Example

```text
proxy_protocol true
proxy_protocol_from [ "10.0.2.15" ]
```
