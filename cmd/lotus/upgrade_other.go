//go:build !(linux || freebsd)

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/laikait/lotus/internal/control"
)

// upgradeSignal returns no channel: binary upgrade is for Linux and FreeBSD.
func upgradeSignal() (<-chan os.Signal, func()) { return nil, func() {} }

func (a *app) upgrade(control.UpgradeParams) (control.UpgradeResult, *control.Error) {
	return control.UpgradeResult{}, control.NewError(control.CodeNotSupported,
		"binary upgrade without a restart is available on Linux and FreeBSD; here, install the new version and restart the service (running requests get 30 seconds to finish)", nil)
}

// superviseBye does nothing here: there is no supervisor program (lotus supervise is for Linux and FreeBSD).
func superviseBye() {}

func cmdSupervise(args []string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "lotus: supervise is available on Linux and FreeBSD only")
	return exitNotSupported
}
