# `default_site`

<!-- Generated from the directive registry by `make docs`. Do not edit by hand. -->

```text
default_site <site>
```

| | |
|---|---|
| **Contexts** | `server` |
| **Arguments** | `site`: one of none or string |
| **How often** | at most once |
| **Default** | the first site |
| **Request-time placeholders** | no |
| **Who can set it** | administrators only: refused in files a site includes for its tenant |
| **Since** | LOTUS 0.1, config language 1 |

### Description

The site that answers requests whose host name matches no site: the name of a site, or none for no default site (such requests then get the 404 page). Without this directive the first site is the default.

### Security

The default site answers for every host name that is pointed at this server and has no site of its own, so its content can show up under names it does not own. none shows nobody's content for such names.

### Example

```text
default_site none
```
