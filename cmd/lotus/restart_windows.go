//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// canRestart says whether LOTUS runs as a Windows service, which can be stopped and started again.
func canRestart() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// requestRestart starts `lotus service restart` as a separate process that outlives this one: a service can't start
// itself again after it has stopped. The helper stops the service (the normal graceful stop) and starts it.
func (a *app) requestRestart() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "service", "restart")
	const detachedProcess, newProcessGroup = 0x00000008, 0x00000200
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | newProcessGroup, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// serviceRestart is `lotus service restart`: stop the LOTUS service, wait until it has stopped, start it.
func serviceRestart(stdout, stderr io.Writer) int {
	m, err := mgr.Connect()
	if err != nil {
		fmt.Fprintf(stderr, "lotus: cannot reach the service manager: %v (run as an administrator)\n", err)
		return exitRuntime
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		fmt.Fprintf(stderr, "lotus: the %s service is not installed\n", serviceName)
		return exitNotFound
	}
	defer s.Close()
	if st, err := s.Query(); err == nil && st.State != svc.Stopped {
		if _, err := s.Control(svc.Stop); err != nil {
			fmt.Fprintf(stderr, "lotus: cannot stop the service: %v\n", err)
			return exitRuntime
		}
		deadline := time.Now().Add(shutdownTimeout + 20*time.Second)
		for {
			st, err := s.Query()
			if err != nil || st.State == svc.Stopped {
				break
			}
			if time.Now().After(deadline) {
				fmt.Fprintln(stderr, "lotus: the service did not stop in time")
				return exitRuntime
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	if err := s.Start(); err != nil {
		fmt.Fprintf(stderr, "lotus: cannot start the service: %v\n", err)
		return exitRuntime
	}
	fmt.Fprintf(stdout, "restarted the %s service\n", serviceName)
	return exitOK
}
