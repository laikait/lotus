# `stale_while_revalidate`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
stale_while_revalidate <duration>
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

How long past its lifetime an entry is served at once while LOTUS refreshes it in the background (one refresh per URL, at most eight at a time in a zone). With 0s an expired entry is fetched again while the visitor waits. Responses with must-revalidate or s-maxage are never served this way.

### Security

The first visitor after an entry expires sees the old copy instead of waiting; changes show up one request later.

### Example

```text
stale_while_revalidate 30s
```
