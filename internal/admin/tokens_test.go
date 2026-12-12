package admin

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/audit"
)

// tok makes a token in the env's tokens file.
func (e *env) tok(role string, expires *time.Time, allow ...string) (full string, rec APIToken) {
	e.t.Helper()
	full, rec, err := e.srv.opts.Tokens.Create("test "+role, role, expires, allow, e.now)
	if err != nil {
		e.t.Fatal(err)
	}
	return full, rec
}

// bearer sends a request with an Authorization header over "TLS" from addr (empty: the default test address).
func (e *env) bearer(method, path, token, addr string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(""))
	req.RemoteAddr = "192.0.2.10:5555"
	if addr != "" {
		req.RemoteAddr = addr
	}
	req.TLS = &tls.ConnectionState{}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestSecurityTokenReadsAndActionsNeedNoCSRF(t *testing.T) {
	e := newEnv(t)
	read := withAudit(t, e)
	viewer, _ := e.tok(RoleViewer, nil)
	admin, arec := e.tok(RoleAdmin, nil)

	if rec := e.bearer("GET", "/v1/status", viewer, ""); rec.Code != 200 {
		t.Errorf("viewer token reads status: %d %s", rec.Code, rec.Body)
	}
	if rec := e.bearer("POST", "/v1/reload", viewer, ""); rec.Code != 403 {
		t.Errorf("viewer token reloads: %d", rec.Code)
	}
	if rec := e.bearer("POST", "/v1/reload", admin, ""); rec.Code != 200 {
		t.Errorf("admin token reloads: %d %s", rec.Code, rec.Body)
	}
	if e.backend.reloads != 1 {
		t.Errorf("%d reloads ran", e.backend.reloads)
	}
	m := byEvent(read())
	if r := m["config.reload"]; len(r) != 1 || r[0].Actor != "token:"+arec.ID || r[0].Outcome != audit.Success {
		t.Errorf("reload record: %+v", r)
	}
}

func TestSecurityTokenIsHTTPSOnlyAndNotForEveryRoute(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.tok(RoleAdmin, nil)

	req := httptest.NewRequest("GET", "/v1/status", nil)
	req.RemoteAddr = "192.0.2.10:5555"
	req.Header.Set("Authorization", "Bearer "+admin)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("a token over plain HTTP: %d", rec.Code)
	}
	for _, p := range []struct{ m, path string }{
		{"GET", "/v1/users"}, {"POST", "/v1/users"}, {"GET", "/v1/session"}, {"POST", "/v1/logout"},
		{"GET", "/v1/logs"}, {"GET", "/v1/traffic"}, {"POST", "/v1/logs/reopen"},
		{"POST", "/v1/server/restart"},
	} {
		if rec := e.bearer(p.m, p.path, admin, ""); rec.Code != 403 {
			t.Errorf("%s %s with a token: %d, want 403", p.m, p.path, rec.Code)
		}
	}
}

func TestSecurityTokenAndCookieTogetherAreRefused(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.tok(RoleAdmin, nil)
	cookie, _ := e.signIn("ada", "correct horse battery")
	rec := e.bearer("POST", "/v1/reload", admin, "", "Cookie", cookie.String())
	if rec.Code != 400 {
		t.Errorf("token plus cookie: %d", rec.Code)
	}
	rec = e.bearer("POST", "/v1/reload", admin, "", "Authorization", "Bearer "+admin)
	if rec.Code != 400 {
		t.Errorf("two Authorization headers: %d", rec.Code)
	}
	if e.backend.reloads != 0 {
		t.Error("a refused request ran")
	}
	// A cookie session still needs its CSRF token: an Authorization header-free request is unchanged.
	if rec := e.do("POST", "/v1/reload", "", "", cookie); rec.Code != 403 {
		t.Errorf("cookie without CSRF: %d", rec.Code)
	}
}

func TestSecurityTokenWrongSecretsLockTheAddressOnly(t *testing.T) {
	e := newEnv(t)
	read := withAudit(t, e)
	good, rec := e.tok(RoleViewer, nil)
	bad := tokenPrefix + rec.ID + "." + strings.Repeat("A", tokenSecretLen)
	for i := 0; i < maxFailures; i++ {
		if r := e.bearer("GET", "/v1/status", bad, ""); r.Code != 401 {
			t.Fatalf("wrong token: %d", r.Code)
		}
	}
	if r := e.bearer("GET", "/v1/status", good, ""); r.Code != 429 || r.Header().Get("Retry-After") == "" {
		t.Errorf("a right token from a locked-out address: %d", r.Code)
	}
	if r := e.bearer("GET", "/v1/status", good, "198.51.100.7:4000"); r.Code != 200 {
		t.Errorf("another address: %d", r.Code)
	}
	// Browser sign-in from the locked address is a separate budget.
	if rr := e.do("POST", "/v1/login", `{"name":"ada","password":"correct horse battery"}`, ""); rr.Code != 200 {
		t.Errorf("sign-in from the address whose tokens failed: %d", rr.Code)
	}
	e.now = e.now.Add(failureWindow + time.Second)
	if r := e.bearer("GET", "/v1/status", good, ""); r.Code != 200 {
		t.Errorf("after the window: %d", r.Code)
	}
	m := byEvent(read())
	if len(m["admin.token_denied"]) < 3 { // the audit log rate limits one source
		t.Errorf("refusals recorded: %d", len(m["admin.token_denied"]))
	}
	if len(m["admin.token_lockout"]) != 1 {
		t.Errorf("lock-out records: %+v", m["admin.token_lockout"])
	}
	all, _ := json.Marshal(m["admin.token_denied"])
	if strings.Contains(string(all), rec.ID) || strings.Contains(string(all), strings.Repeat("A", tokenSecretLen)) {
		t.Errorf("a refusal records what the client sent: %s", all)
	}
}

func TestSecurityTokenRefusalsLookTheSame(t *testing.T) {
	e := newEnv(t)
	past := e.now.Add(time.Hour)
	exp, rec := e.tok(RoleViewer, &past)
	e.now = e.now.Add(2 * time.Hour)
	var bodies []string
	for _, tk := range []string{exp, "garbage", tokenPrefix + rec.ID + ".short", tokenPrefix + rec.ID + "." + strings.Repeat("B", 43), tokenPrefix + "AAAAAAAAAAAAAAAAAAAAAA." + strings.Repeat("B", 43)} {
		r := e.bearer("GET", "/v1/status", tk, "", "X-Probe", fmt.Sprint(len(bodies)))
		if r.Code != 401 {
			t.Errorf("%q: %d", tk, r.Code)
		}
		bodies = append(bodies, r.Body.String())
		e.now = e.now.Add(failureWindow + time.Second) // keep the lock-out out of this test
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("different answers tell a client what was wrong: %q vs %q", b, bodies[0])
		}
	}
}

func TestSecurityTokenRevocationExpiryAndClock(t *testing.T) {
	e := newEnv(t)
	soon := e.now.Add(time.Hour)
	short, _ := e.tok(RoleViewer, &soon)
	long, lrec := e.tok(RoleViewer, nil)

	if r := e.bearer("GET", "/v1/status", short, ""); r.Code != 200 {
		t.Fatalf("before expiry: %d", r.Code)
	}
	e.now = soon // expires_at itself is already expired
	if r := e.bearer("GET", "/v1/status", short, ""); r.Code != 401 {
		t.Errorf("at expiry: %d", r.Code)
	}
	e.now = soon.Add(-3 * time.Hour) // the clock is set back
	if r := e.bearer("GET", "/v1/status", short, ""); r.Code != 401 {
		t.Errorf("an expired token worked again after the clock went back: %d", r.Code)
	}
	if r := e.bearer("GET", "/v1/status", long, ""); r.Code != 200 {
		t.Errorf("a token without expiry: %d", r.Code)
	}
	if err := e.srv.opts.Tokens.Revoke(lrec.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.bearer("GET", "/v1/status", long, ""); r.Code != 401 {
		t.Errorf("a revoked token: %d", r.Code)
	}
	if err := e.srv.opts.Tokens.Revoke(lrec.ID); err != ErrNoToken {
		t.Errorf("second revoke: %v", err)
	}
}

func TestSecurityTokenSourceRestrictionIgnoresForwardingHeaders(t *testing.T) {
	e := newEnv(t)
	tk, _ := e.tok(RoleViewer, nil, "10.0.0.0/8", "2001:db8::1")
	if r := e.bearer("GET", "/v1/status", tk, "10.2.3.4:1000"); r.Code != 200 {
		t.Errorf("inside the range: %d", r.Code)
	}
	if r := e.bearer("GET", "/v1/status", tk, "[2001:db8::1]:1000"); r.Code != 200 {
		t.Errorf("the single address: %d", r.Code)
	}
	r := e.bearer("GET", "/v1/status", tk, "", "X-Forwarded-For", "10.9.9.9", "Forwarded", "for=10.9.9.9", "X-Real-IP", "10.9.9.9")
	if r.Code != 403 {
		t.Errorf("outside the range with forwarding headers: %d", r.Code)
	}
}

func TestSecurityTokenStoreFailsClosed(t *testing.T) {
	e := newEnv(t)
	tk, _ := e.tok(RoleAdmin, nil)
	path := e.srv.opts.Tokens.Path
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if r := e.bearer("GET", "/v1/status", tk, ""); r.Code != 401 {
			t.Errorf("a world-readable tokens file: %d", r.Code)
		}
		_ = os.Chmod(path, 0o600)
	}
	if r := e.bearer("GET", "/v1/status", tk, ""); r.Code != 200 {
		t.Fatalf("restored: %d", r.Code)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := e.bearer("GET", "/v1/status", tk, ""); r.Code != 401 {
		t.Errorf("a damaged file: %d", r.Code)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if r := e.bearer("GET", "/v1/status", tk, ""); r.Code != 401 {
		t.Errorf("no file: %d", r.Code)
	}
}

func TestSecurityTokenSecretIsStoredAsHashOnlyAndNeverRecorded(t *testing.T) {
	e := newEnv(t)
	read := withAudit(t, e)
	tk, rec := e.tok(RoleAdmin, nil)
	secret := tk[len(tokenPrefix)+tokenIDLen+1:]
	data, err := os.ReadFile(e.srv.opts.Tokens.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(secret)) || !bytes.Contains(data, []byte(rec.ID)) {
		t.Errorf("the tokens file holds the secret or lacks the id: %s", data)
	}
	e.bearer("POST", "/v1/reload", tk, "")
	e.bearer("GET", "/v1/status", tokenPrefix+rec.ID+"."+strings.Repeat("Z", 43), "")
	all, _ := json.Marshal(read())
	if strings.Contains(string(all), secret) || strings.Contains(string(all), "Bearer") {
		t.Errorf("the audit log holds a credential: %s", all)
	}
}

func TestTokensCreateIsSafeUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, err := e.srv.opts.Tokens.Create(fmt.Sprintf("t%d", i), RoleViewer, nil, nil, e.now); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	list, err := e.srv.opts.Tokens.List()
	if err != nil || len(list) != 5 {
		t.Errorf("%d tokens, err %v: concurrent commands lost each other's change", len(list), err)
	}
}

func TestTokenCreateChecks(t *testing.T) {
	e := newEnv(t)
	tk := e.srv.opts.Tokens
	past := e.now.Add(-time.Minute)
	for name, f := range map[string]func() error{
		"no label":     func() error { _, _, err := tk.Create("", RoleViewer, nil, nil, e.now); return err },
		"bad role":     func() error { _, _, err := tk.Create("x", "root", nil, nil, e.now); return err },
		"past expiry":  func() error { _, _, err := tk.Create("x", RoleViewer, &past, nil, e.now); return err },
		"bad cidr":     func() error { _, _, err := tk.Create("x", RoleViewer, nil, []string{"not-an-ip"}, e.now); return err },
		"control char": func() error { _, _, err := tk.Create("a\nb", RoleViewer, nil, nil, e.now); return err },
	} {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, s := range []string{"", "lotus_v1.", "lotus_v2." + strings.Repeat("a", 66), tokenPrefix + strings.Repeat("a", 66)} {
		if _, _, ok := parseToken(s); ok {
			t.Errorf("%q parsed", s)
		}
	}
}

// Every route a token may use exists, and every change route among them is audited.
func TestBearerRoutesAreRoutes(t *testing.T) {
	e := newEnv(t)
	tk, _ := e.tok(RoleAdmin, nil)
	for p := range bearerRoutes {
		method, path, _ := strings.Cut(p, " ")
		rec := e.bearer(method, path, tk, "")
		// The three actions need a body this test does not send (400 or 422); nothing may answer for a missing
		// route or a refused token.
		switch rec.Code {
		case 200, 400, 422:
		default:
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
		if method != "GET" && changeEvents[p] == "" {
			t.Errorf("%s has no audit event", p)
		}
	}
}
