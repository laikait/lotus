#!/bin/sh
# deb: "remove" | "upgrade" | "deconfigure"; rpm: 0 (the last version is removed) | 1 (an upgrade).
# Only a real removal stops the service; an upgrade is restarted by the postinstall script.
set -e
case "$1" in
    remove | 0)
        if [ -d /run/systemd/system ]; then
            systemctl disable --now lotus lotus-php-install.path >/dev/null 2>&1 || true
        fi
        ;;
esac
exit 0
