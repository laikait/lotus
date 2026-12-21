# `client_refresh`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
client_refresh <duration>
```

| | |
|---|---|
| **Contexts** | `route_cache` |
| **Arguments** | `duration`: duration |
| **How often** | at most once |
| **Default** | 0s |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

A visitor's request with Cache-Control: no-cache, max-age=0 or Pragma: no-cache (a browser's hard refresh) makes LOTUS ask the backend again, but only when the stored copy is at least this old; a younger copy is served. With 0s such requests are served from the cache like any other. The backend is asked with a conditional request when the copy has an ETag or Last-Modified.

### Security

Anyone can send the header, so each URL can reach the backend once per this time at most; keep it at a few seconds or more. It only applies to plain GET requests without conditions of their own.

### Example

```text
client_refresh 10s
```
