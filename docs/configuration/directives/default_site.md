# `default_site`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
default_site <site>
```

| | |
|---|---|
| **Contexts** | `server` |
| **Arguments** | `site`: one of none|first or string |
| **How often** | at most once |
| **Default** | none (the 404 page) |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The site that answers requests whose host name matches no site (the server's IP address, or a name that points here but has no site): the name of a site, first for the first site, or none for no default site. Without this directive there is no default site and such requests get the 404 page. (Before 2026-12-23 the first site was the default; write first to keep that.)

### Security

The default site answers for every host name that is pointed at this server and has no site of its own, so its content can show up under names it does not own. none (the default) shows nobody's content for such names.

### Example

```text
default_site none
```
