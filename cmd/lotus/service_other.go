//go:build !windows

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func serviceInstall(p serviceParams, force bool, stdout, stderr io.Writer) int {
	switch runtime.GOOS {
	case "linux":
		return serviceInstallLinux(p, force, stdout, stderr)
	case "freebsd":
		return serviceInstallFile(rcdPath, rcdScript(p), 0o755, force, stdout, stderr, func() {
			fmt.Fprintf(stdout, "create the account if it does not exist:  pw useradd %s -d /nonexistent -s /usr/sbin/nologin\n", p.User)
			fmt.Fprintln(stdout, "then:  sysrc lotus_enable=YES && service lotus start")
		})
	case "darwin":
		return serviceInstallFile(launchdPath, launchdPlist(p), 0o644, force, stdout, stderr, func() {
			fmt.Fprintf(stdout, "the account %q must exist (sysadminctl or dscl); create it first or pass --user root\n", p.User)
			fmt.Fprintf(stdout, "then:  launchctl bootstrap system %s\n", launchdPath)
		})
	}
	fmt.Fprintf(stderr, "lotus: service install is not available on %s; use `lotus service unit` and put its output where your system wants it\n", runtime.GOOS)
	return exitNotSupported
}

func serviceUninstall(stdout, stderr io.Writer) int {
	switch runtime.GOOS {
	case "linux":
		return serviceUninstallLinux(stdout, stderr)
	case "freebsd":
		return serviceUninstallFile(rcdPath, "stop it first: service lotus stop", stdout, stderr)
	case "darwin":
		return serviceUninstallFile(launchdPath, "stop it first: launchctl bootout system "+launchdPath, stdout, stderr)
	}
	fmt.Fprintf(stderr, "lotus: service uninstall is not available on %s\n", runtime.GOOS)
	return exitNotSupported
}

// runAsService reports false: only Windows has a service manager that starts
// programs in a special way.
func runAsService(args []string, stdout, stderr io.Writer) (int, bool) { return 0, false }

// serviceLogPath is where the Windows service writes its log; there is no such file elsewhere (the system's own
// logging, such as journald, keeps the server's output).
func serviceLogPath() string { return "" }

var (
	systemdPath = "/etc/systemd/system/lotus.service"
	rcdPath     = "/usr/local/etc/rc.d/lotus"
	launchdPath = "/Library/LaunchDaemons/" + launchdLabel + ".plist"
)

// serviceInstallFile writes a service definition (FreeBSD, macOS) and prints what to do next.
func serviceInstallFile(path, text string, mode os.FileMode, force bool, stdout, stderr io.Writer, next func()) int {
	if _, err := os.Stat(path); err == nil && !force {
		fmt.Fprintf(stderr, "lotus: %s exists; use --force to overwrite it\n", path)
		return exitUsage
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		fmt.Fprintf(stderr, "lotus: %v (installing a service needs root)\n", err)
		return exitRuntime
	}
	if err := os.Chmod(path, mode); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitRuntime
	}
	fmt.Fprintf(stdout, "wrote %s\n", path)
	next()
	return exitOK
}

func serviceUninstallFile(path, hint string, stdout, stderr io.Writer) int {
	if err := os.Remove(path); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitNotFound
	}
	fmt.Fprintf(stdout, "removed %s (%s)\n", path, hint)
	return exitOK
}

func serviceInstallLinux(p serviceParams, force bool, stdout, stderr io.Writer) int {
	if _, err := os.Stat(systemdPath); err == nil && !force {
		fmt.Fprintf(stderr, "lotus: %s exists; use --force to overwrite it\n", systemdPath)
		return exitUsage
	}
	if err := os.WriteFile(systemdPath, []byte(systemdUnit(p)), 0o644); err != nil {
		fmt.Fprintf(stderr, "lotus: %v (installing a service needs root)\n", err)
		return exitRuntime
	}
	fmt.Fprintf(stdout, "wrote %s\n", systemdPath)
	// The root helper that lets the web admin install PHP packages (the service itself never runs as root).
	for _, f := range []struct{ path, text string }{
		{filepath.Join(filepath.Dir(systemdPath), "lotus-php-install.path"), phpHelperPathUnit()},
		{filepath.Join(filepath.Dir(systemdPath), "lotus-php-install.service"), phpHelperServiceUnit(p.Binary)},
	} {
		if err := os.WriteFile(f.path, []byte(f.text), 0o644); err != nil {
			fmt.Fprintf(stderr, "lotus: %v\n", err)
			return exitRuntime
		}
		fmt.Fprintf(stdout, "wrote %s\n", f.path)
	}
	if !strings.HasPrefix(p.User, "root") {
		fmt.Fprintf(stdout, "create the account if it does not exist:  useradd --system --no-create-home --shell /usr/sbin/nologin %s\n", p.User)
	}
	fmt.Fprintln(stdout, "then:  systemctl daemon-reload && systemctl enable --now lotus lotus-php-install.path")
	return exitOK
}

func serviceUninstallLinux(stdout, stderr io.Writer) int {
	if err := os.Remove(systemdPath); err != nil {
		fmt.Fprintf(stderr, "lotus: %v\n", err)
		return exitNotFound
	}
	for _, extra := range []string{filepath.Join(filepath.Dir(systemdPath), "lotus-php-install.path"), filepath.Join(filepath.Dir(systemdPath), "lotus-php-install.service")} {
		_ = os.Remove(extra)
	}
	fmt.Fprintf(stdout, "removed %s\nthen:  systemctl daemon-reload   (stop the service first with: systemctl disable --now lotus lotus-php-install.path)\n", systemdPath)
	return exitOK
}
