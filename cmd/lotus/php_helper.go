package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/laikait/lotus/internal/phpinstall"
)

const phpHelperUsage = `usage: lotus php-helper [--requests DIR] [--status DIR]

Root only. Handles the PHP install requests that the web admin left in /var/lib/lotus/php-requests (apt-get or dnf, for the
PHP packages of the system's repositories only) and reports progress in /run/lotus-php-install. systemd starts it
(lotus-php-install.service, triggered by lotus-php-install.path); you do not need to run it yourself.`

func cmdPHPHelper(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("php-helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, phpHelperUsage) }
	reqDir := fs.String("requests", "", "folder with the requests")
	statusDir := fs.String("status", "", "folder for the progress files")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if runtime.GOOS != "linux" {
		fmt.Fprintln(stderr, "lotus: php-helper works on Linux only")
		return exitNotSupported
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "lotus: php-helper must run as root (systemd starts it: lotus-php-install.service)")
		return exitRuntime
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := phpinstall.RunHelper(ctx, *reqDir, *statusDir, &phpinstall.LinuxManager{}); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitRuntime
	}
	return exitOK
}
