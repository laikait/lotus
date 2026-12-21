# `disk_max_entry_size`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
disk_max_entry_size <size>
```

| | |
|---|---|
| **Contexts** | `cache` |
| **Arguments** | `size`: size |
| **How often** | at most once |
| **Default** | same as max_entry_size |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Largest response body that is kept on disk. A body above max_entry_size and up to this size is stored only on disk, never in memory, and is read from the file as it is sent to the visitor (ranges work). Needs path. Must lie between max_entry_size and disk_max_size. Only a response that says its Content-Length is stored this way.

### Security

Such a copy is not revalidated and is never served stale: when it expires the next request fetches it again. Its checksum is not checked while it is sent. Up to 4 such responses are copied at once, and each needs temporary room in the folder.

### Example

```text
path "/var/cache/lotus/pages"
disk_max_size 10gib
disk_max_entry_size 512mib
```
