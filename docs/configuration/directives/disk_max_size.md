# `disk_max_size`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
disk_max_size <size>
```

| | |
|---|---|
| **Contexts** | `cache` |
| **Arguments** | `size`: size |
| **How often** | at most once |
| **Default** | none |
| **Request-time placeholders** | no |
| **Who can set it** | anyone who can edit the file |
| **Since** | LOTUS 0.1, config language 1 |

### Description

Most disk space the zone's files may use. When it is full the least recently used files are deleted. Needs path. Must not be smaller than max_entry_size.

### Security

The budget counts the files LOTUS knows about. Keep the folder on a disk that has room for it, and not on the disk that holds the system or the logs.

### Example

```text
path "/var/cache/lotus/pages"
disk_max_size 10gib
```
