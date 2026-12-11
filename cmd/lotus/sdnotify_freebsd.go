package main

import "errors"

// sdNotifyMainPID does nothing: systemd runs only on Linux. The upgrade code (Linux and FreeBSD) calls it.
func sdNotifyMainPID(int) (bool, error) { return false, nil }

// systemdMainPID is never needed here: sdNotifyMainPID publishes nothing.
func systemdMainPID() (int, error) { return 0, errNoSystemd }

var errNoSystemd = errors.New("no systemd on this system")
