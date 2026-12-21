#!/bin/sh
# Runs before the files are unpacked (pkg: PRE-INSTALL): the service account, no login, no home.
if [ "$2" = "PRE-INSTALL" ]; then
    pw groupshow lotus >/dev/null 2>&1 || pw groupadd lotus
    pw usershow lotus >/dev/null 2>&1 || pw useradd lotus -g lotus -d /nonexistent -s /usr/sbin/nologin -c "LOTUS web server"
fi
