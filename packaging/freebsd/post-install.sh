#!/bin/sh
# pkg: POST-INSTALL. A first install gets main.conf from the sample; nothing is started.
if [ "$2" = "POST-INSTALL" ]; then
    conf=/usr/local/etc/lotus/main.conf
    if [ ! -e "$conf" ]; then
        cp "$conf.sample" "$conf"
        chown lotus:lotus "$conf"
        /usr/local/bin/lotus listener add http 0.0.0.0:80 --if-busy 0.0.0.0:8080 --config "$conf" >/dev/null 2>&1 || true
    fi
    chown lotus:lotus /usr/local/etc/lotus /usr/local/etc/lotus/sites.d
    echo "LOTUS is installed. To start it:  sysrc lotus_enable=YES && service lotus start"
    echo "First web admin account:  su -m lotus -c '/usr/local/bin/lotus setup --config $conf'"
fi
