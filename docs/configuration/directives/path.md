# `path`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

## In `cache`

```text
path <folder>
```

| | |
|---|---|
| **Arguments** | `folder`: path |
| **How often** | at most once |
| **Default** | none (memory only) |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Turns on the disk tier: every stored response is also written to a file in this folder, and a response that memory dropped or that was stored before a restart is read back from it. Needs disk_max_size. A relative path is taken from the main configuration file's folder. Give each zone a folder of its own.

### Security

Files hold the responses as they were stored, including headers, so the folder is as sensitive as the cache. LOTUS creates it readable by its own user only and refuses a folder that others can write (on Windows it takes the folder's permissions). A checksum finds damaged files but can't tell a rewritten one from the original: keep other accounts out of the folder.

### Example

```text
path "/var/cache/lotus/pages"
disk_max_size 10gib
```

## In `health_check`

```text
path <path>
```

| | |
|---|---|
| **Arguments** | `path`: string |
| **How often** | at most once |
| **Default** | none (connect only) |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

URL path requested with GET. A status from 200 to 399 is healthy.

### Security

None.

### Example

```text
path "/healthz"
```

## In `metrics`

```text
path <path>
```

| | |
|---|---|
| **Arguments** | `path`: string |
| **How often** | at most once |
| **Default** | /metrics |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

URL path that serves the metrics. Any other path is 404.

### Security

None.

### Example

```text
address "127.0.0.1:9100"
path "/internal/metrics"
```
