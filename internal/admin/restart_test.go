package admin

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRestartIsForAdminsAndOnlyWhenOffered(t *testing.T) {
	e := newEnv(t)
	cookie, csrf := e.signIn("ada", "correct horse battery")
	vcookie, vcsrf := e.signIn("vic", "another long secret")

	// Nothing would start LOTUS again: not offered, and the page is told.
	if rec := e.do("GET", "/v1/status", "", "", cookie); !strings.Contains(rec.Body.String(), `"can_restart":false`) {
		t.Errorf("status: %s", rec.Body)
	}
	if rec := e.do("POST", "/v1/server/restart", "", csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "by hand") {
		t.Errorf("not offered: %d %s", rec.Code, rec.Body)
	}

	var calls atomic.Int32
	called := make(chan struct{}, 1)
	e.srv.opts.Restart = func() error { calls.Add(1); called <- struct{}{}; return nil }
	if rec := e.do("GET", "/v1/status", "", "", cookie); !strings.Contains(rec.Body.String(), `"can_restart":true`) || !strings.Contains(rec.Body.String(), `"version":"test"`) {
		t.Errorf("status: %s", rec.Body)
	}
	// A viewer, a missing token and a signed-out client can't restart it.
	if rec := e.do("POST", "/v1/server/restart", "", vcsrf, vcookie); rec.Code != 403 {
		t.Errorf("viewer: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/server/restart", "", "", cookie); rec.Code != 403 && rec.Code != 400 {
		t.Errorf("no CSRF token: %d", rec.Code)
	}
	if rec := e.do("POST", "/v1/server/restart", "", ""); rec.Code != 401 {
		t.Errorf("signed out: %d", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatal("a refused request restarted the server")
	}

	// The answer comes first (202), the restart a moment later, once.
	if rec := e.do("POST", "/v1/server/restart", "", csrf, cookie); rec.Code != 202 {
		t.Fatalf("restart: %d %s", rec.Code, rec.Body)
	}
	if calls.Load() != 0 {
		t.Error("the restart started before the answer was sent")
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never started")
	}
}
