#!/bin/sh
# Runs after the files are unpacked.
#   deb: $1 = configure, $2 = the previous version (empty on a first install)
#   rpm: $1 = the number of installed copies after this one (1 = first install, 2 = upgrade)
# An upgrade keeps the configuration, the accounts, the certificate and the firewall as they are; it only restarts the
# service (and gives /etc/lotus and /etc/lotus/sites.d back to the service account: an rpm sets their owner again on
# every upgrade).
set -e

CONF=/etc/lotus/main.conf
BIN=/usr/bin/lotus
ADMIN_ADDRESS="${LOTUS_ADMIN_ADDRESS:-0.0.0.0:7080}"
ADMIN_PORT="${ADMIN_ADDRESS##*:}"

# The service account (no login, no home).
getent group lotus >/dev/null || groupadd --system lotus
getent passwd lotus >/dev/null || useradd --system --gid lotus --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin lotus

# The log folder: the security audit log of main.conf is written there (systemd's LogsDirectory= makes it too, but the
# service may also be started without systemd).
install -d -m 0750 -o lotus -g lotus /var/log/lotus

# Is this the first install? The package manager says so (not a file of ours that an interrupted install may have left).
fresh=no
case "${1:-}" in
configure) [ -n "${2:-}" ] || fresh=yes ;;
1) fresh=yes ;;
esac

setup=pending
if [ "$fresh" = yes ]; then
    # The first listener (port 80, or 8080 when something holds 80). No site is made; until one exists every request
    # gets the 404 page. The command writes a file the web admin edits later; it refuses when the listener exists.
    "$BIN" listener add http 0.0.0.0:80 --if-busy 0.0.0.0:8080 --config "$CONF" >/dev/null 2>&1 || true

    # The first web admin account, and the web admin itself (HTTPS, reachable from other computers, with a certificate
    # that LOTUS makes). The admin is set up when it has BOTH an admin block and an accounts file; one without the
    # other is an interrupted earlier setup, completed here with --reconfigure. When standard input is a terminal
    # (somebody is installing at a keyboard) ask for the account here. With no terminal (an unattended install, ssh
    # without -t, CI, DEBIAN_FRONTEND=noninteractive, LOTUS_SKIP_SETUP=1) nothing is asked and nothing is made: the admin
    # stays off until `lotus setup` is run. A password is never taken from the environment (the address may be:
    # LOTUS_ADMIN_ADDRESS, when port 7080 is taken).
    has_admin=no
    has_users=no
    grep -qs "^[[:space:]]*admin[[:space:]]*{" /etc/lotus/sites.d/00-lotus-server.conf && has_admin=yes
    [ -e /etc/lotus/admin-users.txt ] && has_users=yes
    # The service writes the settings it saves (web admin) into this folder, and the certificate key is only for it: the
    # folder belongs to the service account before setup runs, and setup runs as that account (so it never follows a
    # link out of the folder with root's rights, and the loader accepts the files it reads).
    chown -R lotus:lotus /etc/lotus
    if [ "$has_admin" = yes ] && [ "$has_users" = yes ]; then
        setup=exists
    elif [ -t 0 ] && [ -z "${LOTUS_SKIP_SETUP:-}" ] && [ "${DEBIAN_FRONTEND:-}" != noninteractive ]; then
        # An admin that exists already (without accounts) keeps its address: the address is given only for a new one.
        if [ "$has_admin" = yes ] || [ "$has_users" = yes ]; then
            set -- --reconfigure
        else
            set --
        fi
        if [ "$has_admin" != yes ]; then
            set -- "$@" --address "$ADMIN_ADDRESS"
        fi
        # Setup runs as the service account on a terminal of its own (runuser --pty), so the account cannot reach the
        # installer's terminal. Where runuser (or its --pty option) is missing, nothing is asked: the account is made
        # later with `sudo -u lotus lotus setup` (a root run would be refused by the loader: the files belong to lotus).
        if command -v runuser >/dev/null 2>&1 && runuser --help 2>&1 | grep -q -- "--pty"; then
            runuser --pty -u lotus -- "$BIN" setup --config "$CONF" "$@" && setup=done || true
        fi
    fi
else
    # An upgrade: only the two folders the service writes in (not what is inside them, which is the owner's).
    # (-h: never follow a link; a link in their place is left alone)
    for d in /etc/lotus /etc/lotus/sites.d; do
        if [ -d "$d" ] && [ ! -L "$d" ]; then
            chown -h lotus:lotus "$d" 2>/dev/null || true
        fi
    done
fi

# The web admin makes the web directory of a new site (/var/www/<site>) as the service account. /var/www belongs to root
# on most systems, so give that one account the right to make folders there: an ACL entry for `lotus` only (the owner,
# the group and everybody else keep what they had; other folders in /var/www stay as they are). Without setfacl, or on
# a file system without ACLs, nothing changes and the admin explains how to make a folder by hand.
if command -v setfacl >/dev/null 2>&1; then
    [ -e /var/www ] || mkdir -p /var/www 2>/dev/null || true
    if [ -d /var/www ] && [ ! -L /var/www ]; then
        setfacl -m u:lotus:rwx /var/www >/dev/null 2>&1 || echo "LOTUS: could not allow the service account to make folders in /var/www; make a site's folder by hand: sudo mkdir -p /var/www/SITE && sudo chown lotus:lotus /var/www/SITE" >&2
    fi
fi

if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    # The root helper behind "Install" on the web admin's PHP page (on every install and upgrade: older versions had none).
    systemctl enable --now lotus-php-install.path >/dev/null 2>&1 || true
    if [ "$fresh" = yes ]; then
        systemctl enable lotus >/dev/null 2>&1 || true
        systemctl start lotus >/dev/null 2>&1 || true
    else
        # An upgrade: the program changed, so start it again (only when it was running).
        systemctl try-restart lotus >/dev/null 2>&1 || true
    fi
fi

if [ "$fresh" = yes ]; then
    case "$setup" in
    done)
        cat <<'EOF'

LOTUS is installed and the web admin is set up (see the address and the certificate fingerprint above).
No site exists yet, so every request gets the 404 page: add your first site in the admin, or with
  sudo -u lotus lotus site add example.com --root /var/www/example.com
EOF
        ;;
    exists)
        echo
        echo "LOTUS is installed. The web admin already has an account and settings; it was left as it is."
        ;;
    *)
        cat <<'EOF'

LOTUS is installed. The web admin is NOT set up yet: it needs a first account. Run:
  sudo -u lotus lotus setup
It asks for a username and password, then the admin is at https://YOUR-SERVER-IP:7080/ (HTTPS, self-signed
certificate) after:  sudo systemctl restart lotus
For a script, pipe the password in (do not put it on the command line, and keep "set -x" off around it):
  your-secret-command | sudo -u lotus lotus setup --username admin --password-stdin
No site exists yet, so every request gets the 404 page.
EOF
        ;;
    esac

    # The admin's port must be open for it to be reachable from other computers. When the admin was just set up at a
    # keyboard and a host firewall is on, ask whether to open that port (only "y", "yes" or just Enter say yes);
    # otherwise only say how. Nothing is changed without that answer.
    # The port is the one in the settings file (an existing admin may use another one than the default).
    admin_addr=$(awk -F'"' '/^admin[[:space:]]*\{/ {f=1} f && /address/ {print $2; exit}' /etc/lotus/sites.d/00-lotus-server.conf 2>/dev/null || true)
    if [ -n "$admin_addr" ]; then
        ADMIN_PORT="${admin_addr##*:}"
    fi
    fw=
    case "$admin_addr" in 127.* | "[::1]"* | localhost*) setup=exists ;; esac # loopback only: nothing to open
    if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
        fw=ufw
    elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
        fw=firewalld
    fi
    if [ -n "$fw" ] && [ "$setup" != exists ]; then
        if [ "$setup" = done ] && [ -t 0 ] && [ -z "${LOTUS_SKIP_FIREWALL:-}" ]; then
            printf 'The %s firewall is on. Allow TCP port %s (the web admin) now? [Y/n] ' "$fw" "$ADMIN_PORT"
            ans=
            IFS= read -r ans || ans=n
            case "$ans" in
            "" | y | Y | yes | YES | Yes)
                if [ "$fw" = ufw ]; then
                    ufw allow "$ADMIN_PORT/tcp" && echo "ufw: port $ADMIN_PORT/tcp allowed."
                else
                    firewall-cmd --permanent --add-port="$ADMIN_PORT/tcp" >/dev/null && firewall-cmd --reload >/dev/null && echo "firewalld: port $ADMIN_PORT/tcp allowed."
                fi || echo "The firewall rule could not be added; allow TCP $ADMIN_PORT yourself."
                ;;
            *)
                echo "Not changed. To reach the admin from other computers, allow TCP $ADMIN_PORT yourself."
                ;;
            esac
        elif [ "$fw" = ufw ]; then
            echo "ufw is active: to reach the admin from other computers run:  sudo ufw allow $ADMIN_PORT/tcp"
        else
            echo "firewalld is running: to reach the admin from other computers run:  sudo firewall-cmd --permanent --add-port=$ADMIN_PORT/tcp && sudo firewall-cmd --reload"
        fi
    fi
    echo
fi
exit 0
