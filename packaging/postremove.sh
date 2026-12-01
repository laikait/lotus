#!/bin/sh
# The configuration (/etc/lotus), the certificates (/var/lib/lotus), the logs, the web directories and the
# "lotus" account are left on purpose, also on a purge: they are the owner's data. See docs/linux-install.md.
set -e
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || true
fi
exit 0
