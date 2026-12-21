package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const serviceUsage = `usage: lotus service unit [--config FILE] [--user NAME] [--binary PATH]
       lotus service install [--config FILE] [--user NAME] [--binary PATH] [--force]
       lotus service uninstall
       lotus service restart

unit      prints the service definition for this system (a systemd unit on Linux, an
          rc.d script on FreeBSD, a launchd property list on macOS)
install   Linux: writes /etc/systemd/system/lotus.service. FreeBSD: writes
          /usr/local/etc/rc.d/lotus. macOS: writes /Library/LaunchDaemons/dev.lotus.server.plist.
          Windows: registers the LOTUS service (starts at boot, restarts on failure)
uninstall removes what install made
restart stops the Windows service and starts it again (Administrator shell)

install and uninstall need root (Linux) or an administrator (Windows). Neither starts
the service: they print the command that does.`

// cmdService is `lotus service ...`.
func cmdService(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, serviceUsage)
		return exitUsage
	}
	sub := args[0]
	fs := flag.NewFlagSet("lotus service "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", "", "configuration file (default "+defaultConfigPath()+")")
	user := fs.String("user", "lotus", "the account the server runs as (Linux and FreeBSD)")
	bin := fs.String("binary", "", "path of the lotus program (default: this one)")
	force := fs.Bool("force", false, "overwrite an existing service definition")
	fs.Usage = func() { fmt.Fprintln(stderr, serviceUsage) }
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	p := serviceParams{Config: *cfg, User: *user, Binary: *bin}
	if p.Config == "" {
		p.Config = defaultConfigPath()
	}
	if p.Binary == "" {
		if exe, err := os.Executable(); err == nil {
			p.Binary = exe
		} else {
			p.Binary = "/usr/local/bin/lotus"
		}
	}
	if abs, err := filepath.Abs(p.Config); err == nil {
		p.Config = abs
	}
	switch sub {
	case "unit":
		text, err := serviceUnit(runtime.GOOS, p)
		if err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitNotSupported
		}
		fmt.Fprint(stdout, text)
		return exitOK
	case "install":
		return serviceInstall(p, *force, stdout, stderr)
	case "uninstall":
		return serviceUninstall(stdout, stderr)
	case "restart":
		return serviceRestart(stdout, stderr)
	}
	fmt.Fprintln(stderr, serviceUsage)
	return exitUsage
}

type serviceParams struct {
	Config, User, Binary string
}

// serviceUnit renders the service definition for an operating system.
func serviceUnit(goos string, p serviceParams) (string, error) {
	switch goos {
	case "linux":
		return systemdUnit(p), nil
	case "freebsd":
		return rcdScript(p), nil
	case "darwin":
		return launchdPlist(p), nil
	}
	return "", fmt.Errorf("there is no service definition to print on %s (on Windows use `lotus service install`)", goos)
}

// systemdUnit is a unit with the usual hardening. The server binds low ports
// through a capability, not by running as root; it can write only where it
// must (certificates, logs, the control socket).
func systemdUnit(p serviceParams) string {
	return fmt.Sprintf(`[Unit]
Description=LOTUS web server
Documentation=https://github.com/laikait/lotus
After=network-online.target
Wants=network-online.target

[Service]
# notify: LOTUS tells systemd when it is ready, and the new process ID after a binary upgrade (lotus upgrade).
Type=notify
NotifyAccess=main
User=%[1]s
Group=%[1]s
ExecStart=%[2]s start -config %[3]s
ExecReload=%[2]s reload
ExecStop=%[2]s stop
Restart=on-failure
RestartSec=2s
TimeoutStopSec=40s
LimitNOFILE=1048576

# Listen on ports below 1024 without being root.
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE

# The control socket is /run/lotus/control.sock (the default).
RuntimeDirectory=lotus
RuntimeDirectoryMode=0750
# lotus/php-requests: where the web admin leaves its PHP install requests for the root helper (lotus-php-install.path).
StateDirectory=lotus lotus/php-requests
StateDirectoryMode=0750
LogsDirectory=lotus

# Hardening. Everything is read-only except the paths above and the folder of the
# configuration (the web admin saves its settings and sites there). Add the document
# roots and log directories your sites write to with ReadWritePaths=. /var/www is
# included (the "-" means: ignore it when it does not exist), so the web admin can
# make the web directory of a new site; Unix permissions still decide where.
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=%[4]s -/var/www
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
RestrictRealtime=true
LockPersonality=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallArchitectures=native
UMask=0027

[Install]
WantedBy=multi-user.target
`, p.User, p.Binary, p.Config, path.Dir(filepath.ToSlash(p.Config)))
}

// phpHelperPathUnit is lotus-php-install.path: it starts the root helper when the web admin has left a request.
func phpHelperPathUnit() string {
	return `[Unit]
Description=Watches for PHP install requests from the LOTUS web admin
Documentation=https://github.com/laikait/lotus

[Path]
PathExistsGlob=/var/lib/lotus/php-requests/*.req
Unit=lotus-php-install.service

[Install]
WantedBy=multi-user.target
`
}

// phpHelperServiceUnit is lotus-php-install.service: `lotus php-helper` as root, once per batch of requests. It is not
// sandboxed like lotus.service because apt and dpkg write all over the system; what it may install is limited by the
// helper itself (internal/phpinstall/helper.go): the PHP packages of the system's repositories, nothing else.
func phpHelperServiceUnit(binary string) string {
	return fmt.Sprintf(`[Unit]
Description=LOTUS PHP install helper (runs as root for requests from the web admin)
Documentation=https://github.com/laikait/lotus

[Service]
Type=oneshot
ExecStart=%s php-helper
# Progress for the web admin: a folder only root can write, which the service account may read.
RuntimeDirectory=lotus-php-install
RuntimeDirectoryMode=0755
RuntimeDirectoryPreserve=yes
Environment=DEBIAN_FRONTEND=noninteractive
TimeoutStartSec=45min
PrivateTmp=true
`, binary)
}

func rcdScript(p serviceParams) string {
	return fmt.Sprintf(`#!/bin/sh
#
# PROVIDE: lotus
# REQUIRE: NETWORKING SERVERS
# KEYWORD: shutdown
#
# Add to /etc/rc.conf:   lotus_enable="YES"
# Optional:              lotus_config="%[3]s"   lotus_user="%[1]s"

. /etc/rc.subr

name=lotus
rcvar=lotus_enable
load_rc_config $name

: ${lotus_enable:=NO}
: ${lotus_user:=%[1]s}
: ${lotus_config:=%[3]s}

pidfile=/var/run/lotus.pid
# lotus supervise starts the server again when it crashes and follows it through a binary upgrade (lotus upgrade):
# daemon -r would start a second copy next to the upgraded process.
command=/usr/sbin/daemon
command_args="-f -P ${pidfile} -u ${lotus_user} %[2]s supervise -- %[2]s start -config ${lotus_config}"
extra_commands=reload
reload_cmd="%[2]s reload"
stop_cmd="%[2]s stop"

run_rc_command "$1"
`, p.User, p.Binary, p.Config)
}

// launchdLabel is the label of the macOS service.
const launchdLabel = "dev.lotus.server"

// launchdPlist is the property list of a system-wide launch daemon: started at boot, restarted when it exits, run as
// an unprivileged account (ports below 1024 are open to every program on macOS 10.14 and later). Not tested on a Mac.
func launchdPlist(p serviceParams) string {
	esc := func(s string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%[4]s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%[2]s</string>
        <string>start</string>
        <string>-config</string>
        <string>%[3]s</string>
    </array>
    <key>UserName</key>
    <string>%[1]s</string>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>ThrottleInterval</key>
    <integer>2</integer>
    <key>ExitTimeOut</key>
    <integer>40</integer>
    <key>SoftResourceLimits</key>
    <dict>
        <key>NumberOfFiles</key>
        <integer>65536</integer>
    </dict>
    <key>StandardOutPath</key>
    <string>/usr/local/var/log/lotus/lotus.log</string>
    <key>StandardErrorPath</key>
    <string>/usr/local/var/log/lotus/lotus.log</string>
</dict>
</plist>
`, esc(p.User), esc(p.Binary), esc(p.Config), launchdLabel)
}
