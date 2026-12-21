# `revalidate`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
revalidate <duration>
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

How long past its lifetime an entry that has an ETag or Last-Modified is kept so the backend can be asked whether it changed. If it did not (a 304 answer) the stored copy is kept without the body being sent again. With 0s expired entries are fetched in full. Not used when the visitor's request has conditions of its own.

### Security

The backend gets a conditional request (If-None-Match, If-Modified-Since); a backend that ignores them just sends the full response.

### Example

```text
revalidate 1h
```
