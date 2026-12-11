# `audit_log`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
audit_log <path>
```

| | |
|---|---|
| **Contexts** | `server` |
| **Arguments** | `path`: path |
| **How often** | at most once |
| **Default** | none (no audit log) |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The security audit log: one JSON line for every failed sign-in, request refused by a password or address rule, refused PROXY protocol connection, and change made through the web admin, the control channel or a signal. A relative path is taken from the main configuration file's folder. Rotate it by renaming the file and running `lotus logs reopen`. It needs a file of its own: no site's `access` or `error` log may be the same file.

### Security

The file names accounts and client addresses. On Linux, FreeBSD and macOS LOTUS creates it readable by its own user only and refuses a link (as the last part of the path), a file with more than one name, a file owned by another user, or one others may write; protect the folders above it yourself. On Windows it takes the folder's permissions. A flood is rate limited and the file stops at 32 MiB until it is rotated, so the log can't fill the disk.

### Example

```text
audit_log "/var/log/lotus/security-audit.jsonl"
```
