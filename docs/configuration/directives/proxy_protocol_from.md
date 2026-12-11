# `proxy_protocol_from`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
proxy_protocol_from <networks>
```

| | |
|---|---|
| **Contexts** | `listen` |
| **Arguments** | `networks`: list of IP address or CIDR |
| **How often** | at most once |
| **Default** | none |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Addresses or networks of the load balancers that connect to this listener with a PROXY protocol header. Connections from anywhere else are closed before anything is read.

### Security

A load balancer in this list can claim any client address. List only addresses that your own load balancers alone use: never a network that clients can reach, nor a provider's shared ranges (other customers of the same service connect from them too). 0.0.0.0/0 and ::/0 are refused.

### Example

```text
proxy_protocol true
proxy_protocol_from [ "10.0.2.15", "2001:db8:10::/48" ]
```
