//go:build !windows

package main

import (
	"runtime"
	"testing"
	"time"
)

func TestRestartIsOfferedOnlyUnderSystemd(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	if canRestart() {
		t.Error("a foreground run can't be restarted: nothing would start it again")
	}
	t.Setenv("INVOCATION_ID", "0123456789abcdef")
	if want := runtime.GOOS == "linux"; canRestart() != want {
		t.Errorf("under systemd on %s: canRestart = %v", runtime.GOOS, canRestart())
	}
}

func TestARestartRequestIsAGracefulStopThatExitsWithTheRestartCode(t *testing.T) {
	a := &app{stop: make(chan stopRequest, 1)}
	if err := a.requestRestart(); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-a.stop:
		if !req.restart || !req.graceful || req.timeout != shutdownTimeout {
			t.Errorf("request = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("no stop request")
	}
	if exitRestart == exitOK {
		t.Error("systemd restarts only after a failure code")
	}
}
