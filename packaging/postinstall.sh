#!/bin/sh
# Runs after the files are unpacked (deb: "configure", rpm: install or upgrade).
# It must be safe to run again: an upgrade keeps the configuration and only restarts the service.
set -e

CONF=/etc/lotus/main.conf
BIN=/usr/bin/lotus

# The service account (no login, no home).
getent group lotus >/dev/null || groupadd --system lotus
getent passwd lotus >/dev/null || useradd --system --gid lotus --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin lotus

# A first install has no managed server file yet: make the first listener (port 80, or 8080 when something
# holds 80) and the web admin on this computer only. A site is not made; until one exists every request gets the
# 404 page. The commands write files the web admin edits later.
fresh=no
if [ ! -e /etc/lotus/sites.d/00-lotus-server.conf ]; then
    fresh=yes
    "$BIN" listener add http 0.0.0.0:80 --if-busy 0.0.0.0:8080 --config "$CONF" >/dev/null 2>&1 || true
    "$BIN" admin enable --address 127.0.0.1:7080 --config "$CONF" >/dev/null 2>&1 || true
fi

# The service writes the settings it saves (web admin) into this folder.
chown -R lotus:lotus /etc/lotus

if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    if [ "$fresh" = yes ]; then
        systemctl enable lotus >/dev/null 2>&1 || true
        systemctl start lotus >/dev/null 2>&1 || true
    else
        # An upgrade: the program changed, so start it again (only when it was running).
        systemctl try-restart lotus >/dev/null 2>&1 || true
    fi
fi

if [ "$fresh" = yes ]; then
    cat <<'EOF'

LOTUS is installed. Next:
  1. make a web admin account:   sudo -u lotus lotus admin passwd admin     (then: sudo systemctl restart lotus)
  2. open the admin through an SSH tunnel:   ssh -L 7080:127.0.0.1:7080 YOUR-SERVER   then http://127.0.0.1:7080/
  3. add your first site on the Sites page, or: sudo -u lotus lotus site add example.com --root /var/www/example.com
No site exists yet, so every request gets the 404 page. Guide: /usr/share/doc/lotus/README.md

EOF
fi
exit 0
