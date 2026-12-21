// Command lotus is the LOTUS (Laika Optimized Transport & Unified Server) executable.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/pkg/version"
)

// Exit codes (spec §8, control protocol §5).
const (
	exitOK    = 0
	exitUsage = 1
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stderr)
		return exitUsage
	}

	switch args[0] {
	case "version", "--version", "-v":
		return cmdVersion(args[1:], stdout, stderr)
	case "config":
		return cmdConfig(args[1:], stdout, stderr)
	case "start":
		return cmdStart(args[1:], stdout, stderr)
	case "reload":
		return cmdReload(args[1:], stdout, stderr)
	case "upgrade":
		return cmdUpgrade(args[1:], stdout, stderr)
	case "php-helper":
		return cmdPHPHelper(args[1:], stdout, stderr)
	case "supervise":
		return cmdSupervise(args[1:], stdout, stderr)
	case "stop":
		return cmdStop(args[1:], stdout, stderr)
	case "status":
		return cmdStatus(args[1:], stdout, stderr)
	case "certs":
		return cmdCerts(args[1:], stdout, stderr)
	case "cache":
		return cmdCache(args[1:], stdout, stderr)
	case "logs":
		return cmdLogs(args[1:], stdout, stderr)
	case "service":
		return cmdService(args[1:], stdout, stderr)
	case "admin":
		return cmdAdmin(args[1:], stdout, stderr)
	case "setup":
		return cmdSetup(args[1:], stdout, stderr)
	case "site":
		return cmdSite(args[1:], stdout, stderr)
	case "listener":
		return cmdListener(args[1:], stdout, stderr)
	case "compat":
		return cmdCompat(args[1:], stdout, stderr)
	case "help", "--help", "-h":
		printHelp(stdout)
		return exitOK
	default:
		fmt.Fprintf(stderr, "lotus: unknown command %q\n\n", args[0])
		printHelp(stderr)
		return exitUsage
	}
}

func cmdVersion(args []string, stdout, stderr io.Writer) int {
	info := version.Get()
	switch {
	case len(args) == 0:
		fmt.Fprintln(stdout, info.String())
	case len(args) == 1 && args[0] == "--json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(info); err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitUsage
		}
	default:
		fmt.Fprintln(stderr, "usage: lotus version [--json]")
		return exitUsage
	}
	return exitOK
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `LOTUS — Laika Optimized Transport & Unified Server
A next-generation, cross-platform web server.

Usage:
  lotus <command> [options]

Commands:
  version [--json]            Print build information
  start [-config FILE]        Run the server in the foreground (stop with Ctrl+C or SIGTERM)
  config validate [--json] <file>
                              Check a configuration file and everything it includes
  config inspect [--site NAME] <file>
                              Print the effective configuration as JSON (secrets redacted)
  config explain [options] <file> <url>
                              Show which site, route and action a request would get
  config format [--check] [--write] <file>...
                              Print files in the canonical style (or rewrite them, or list the ones that differ)
  config migrate [--check] [--write] <file>
                              Bring a file up to the config language version this build understands
  reload [--control SOCKET] [--config FILE]
                              Make the running server load its configuration again
  upgrade [--binary FILE] [--control SOCKET]
                              Switch to a new lotus binary without dropping connections (Linux, FreeBSD; also SIGUSR2)
  stop [--now] [--timeout 30s]
                              Stop the running server, letting requests finish
  status [--json]             Show the running server's state
  certs [--json] [--warn-days N]
                              List the certificates in use and when they expire
  setup [--username NAME] [--password-stdin|--password-file F] [--address HOST:PORT]
                              Make the first web admin account and turn the admin on over HTTPS (default 0.0.0.0:7080)
  admin passwd [--role admin|viewer] <name>
                              Add a web admin account or change its password; also: admin users, admin enable [--address HOST:PORT], admin cert rotate
  site add [--root DIR] [--aliases A,B] [--security-headers basic] <name>
                              Add a site (a file in the sites.d folder); also: site list, site remove <name>, site default auto|none|NAME
  listener add [--https] [--http3] [--if-busy ADDRESS] <name> <address>
                              Add a listener (where the server accepts connections); also: listener list, listener remove <name>
  cache status [--zone NAME] [--json]
                              Show the response cache zones: size, entries, hit rate
  cache purge [--zone NAME] [--host HOST] (--path PATH | --prefix PREFIX | --all)
                              Remove stored responses from a cache zone
  logs reopen                 Reopen the log files (after log rotation)
  service unit|install|uninstall|restart [--config FILE] [--user NAME]
                              Print or install the systemd unit, rc.d script or Windows service; restart the Windows service
  compat htaccess check [--json] [--all] <file>
                              Report which directives of a .htaccess file LOTUS can apply
  compat nginx convert [--json] [--all] [-o file [--force]] <nginx.conf>
                              Translate an Nginx configuration to LOTUS and list what needs review
  help                        Show this help

The reload, upgrade, stop, status, certs, cache and logs commands talk to the running server through its control
socket (default %s; set another with --control or LOTUS_CONTROL).

Exit codes: 0 success, 1 usage error, 2 invalid configuration, 3 no running server,
4 permission denied, 5 reload or upgrade already running, 6 uses a feature not implemented yet,
7 not found, 8 a certificate is missing, expired or about to expire (lotus certs),
9 a file would change (lotus config format or migrate --check),
10 the server could not start or failed.
`, control.DefaultSocketPath())
}
