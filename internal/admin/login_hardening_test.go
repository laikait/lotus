package admin

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func (e *env) doFrom(addr, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v1/login", strings.NewReader(body))
	req.RemoteAddr = addr
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// Many wrong passwords sent at the same moment from one address must not all get a check: the attempts are counted
// before they are checked, so at most maxFailures reach the password check and the rest are refused with 429.
func TestParallelWrongPasswordsAreCappedPerAddress(t *testing.T) {
	e := newEnv(t)
	var wrong, locked, busy, other atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch e.doFrom("198.51.100.9:4000", `{"name":"ada","password":"nope nope nope"}`).Code {
			case 401:
				wrong.Add(1)
			case 429:
				locked.Add(1)
			case 503:
				busy.Add(1) // turned away by the limit on parallel checks: not a check
			default:
				other.Add(1)
			}
		}()
	}
	wg.Wait()
	if other.Load() != 0 {
		t.Errorf("%d responses were neither 401, 429 nor 503", other.Load())
	}
	if wrong.Load() > maxFailures {
		t.Errorf("%d wrong passwords were checked from one address (limit %d)", wrong.Load(), maxFailures)
	}
	if wrong.Load()+locked.Load()+busy.Load() != 60 {
		t.Errorf("lost responses: %d %d %d", wrong.Load(), locked.Load(), busy.Load())
	}
	// Some of the burst was turned away as "busy" and did not count, so finish the job one by one: after the burst
	// and these, the address has had exactly maxFailures wrong checks, and is locked out, right password or not.
	for wrong.Load() < maxFailures {
		if rec := e.doFrom("198.51.100.9:4001", `{"name":"ada","password":"nope nope nope"}`); rec.Code == 401 {
			wrong.Add(1)
		} else {
			t.Fatalf("a sequential wrong password got %d", rec.Code)
		}
	}
	if rec := e.doFrom("198.51.100.9:4001", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 429 {
		t.Errorf("after the burst: %d", rec.Code)
	}
	// another address is not affected
	if rec := e.doFrom("198.51.100.10:4001", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Errorf("another address: %d", rec.Code)
	}
}

// A request that never reaches a check (bad JSON) must not use up the attempts of the address, and a right password
// resets them.
func TestAttemptsThatAreNotChecksDoNotCountAndSuccessResets(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3*maxFailures; i++ {
		if rec := e.doFrom("203.0.113.5:1", `not json`); rec.Code != 400 {
			t.Fatalf("bad json %d: %d", i, rec.Code)
		}
	}
	for i := 0; i < maxFailures-1; i++ {
		e.doFrom("203.0.113.5:1", `{"name":"ada","password":"nope nope nope"}`)
	}
	if rec := e.doFrom("203.0.113.5:1", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Fatalf("a right password after %d wrong ones: %d", maxFailures-1, rec.Code)
	}
	for i := 0; i < maxFailures; i++ { // the counter was reset by the success
		if rec := e.doFrom("203.0.113.5:1", `{"name":"ada","password":"nope nope nope"}`); rec.Code != 401 {
			t.Fatalf("after the reset, attempt %d: %d", i, rec.Code)
		}
	}
}

// The table of failing addresses stays bounded, and filling it does not make everybody's failures forgotten.
func TestFailureTableIsBoundedAndEvictsTheOldest(t *testing.T) {
	e := newEnv(t)
	name := func(i int) string { return fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255) }
	total := maxFailTable + 500
	e.srv.mu.Lock()
	for i := 0; i < total; i++ {
		e.now = e.now.Add(time.Millisecond) // entry i is older than entry i+1
		e.srv.makeRoomLocked(e.now)
		e.srv.fails[name(i)] = &failures{count: 1, first: e.now}
	}
	size := len(e.srv.fails)
	// exactly the oldest 500 are gone, the newest maxFailTable remain
	var wrongGone, wrongKept int
	for i := 0; i < total; i++ {
		_, present := e.srv.fails[name(i)]
		if i < total-maxFailTable && present {
			wrongKept++ // an old entry survived
		}
		if i >= total-maxFailTable && !present {
			wrongGone++ // a recent entry was evicted
		}
	}
	e.srv.mu.Unlock()
	if size != maxFailTable {
		t.Errorf("table has %d entries, want %d", size, maxFailTable)
	}
	if wrongKept != 0 || wrongGone != 0 {
		t.Errorf("the wrong entries were evicted: %d old ones kept, %d recent ones lost", wrongKept, wrongGone)
	}
}

// At most maxVerifies password checks run at once, for all addresses together; the others are told to come back
// (503), they are not queued without end.
func TestOnlyAFewPasswordChecksRunAtOnce(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxVerifies; i++ { // occupy every slot, as if that many checks were running
		e.srv.verifySlots <- struct{}{}
	}
	// Turned away as busy more than maxFailures times: not one of them may count against the address or touch the table.
	for i := 0; i < 2*maxFailures; i++ {
		rec := e.doFrom("192.0.2.77:1", `{"name":"ada","password":"correct horse battery"}`)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("request %d with every slot busy: %d %v", i, rec.Code, rec.Header())
		}
	}
	e.srv.mu.Lock()
	left := len(e.srv.fails)
	e.srv.mu.Unlock()
	if left != 0 {
		t.Errorf("busy refusals left %d entries in the table of addresses", left)
	}
	for i := 0; i < maxVerifies; i++ {
		<-e.srv.verifySlots
	}
	if rec := e.doFrom("192.0.2.77:1", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Errorf("after the slots were free again: %d", rec.Code)
	}
}

// A busy refusal must not push another address's lock-out out of a full table.
func TestBusyRefusalDoesNotEvictAnotherAddressesLockout(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxFailures; i++ {
		e.doFrom("192.0.2.1:1", `{"name":"ada","password":"nope nope nope"}`)
	}
	e.srv.mu.Lock()
	for i := 0; len(e.srv.fails) < maxFailTable; i++ {
		e.srv.fails[fmt.Sprintf("10.8.%d.%d", i>>8, i&255)] = &failures{count: 1, first: e.now.Add(time.Minute)} // newer than 192.0.2.1
	}
	e.srv.mu.Unlock()
	for i := 0; i < maxVerifies; i++ {
		e.srv.verifySlots <- struct{}{}
	}
	if rec := e.doFrom("203.0.113.99:1", `{"name":"ada","password":"correct horse battery"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", rec.Code)
	}
	for i := 0; i < maxVerifies; i++ {
		<-e.srv.verifySlots
	}
	if rec := e.doFrom("192.0.2.1:1", `{"name":"ada","password":"correct horse battery"}`); rec.Code != http.StatusTooManyRequests {
		t.Errorf("the lock-out of 192.0.2.1 was lost: %d", rec.Code)
	}
}

// The admin over HTTPS with a generated certificate: the client that trusts the certificate signs in, and the
// cookie is Secure, HttpOnly and SameSite=Strict; plain HTTP to the same port does not work.
func TestPublicAdminOverHTTPSSignsInWithASecureCookie(t *testing.T) {
	e := newEnv(t)
	e.srv.opts.Secure = true
	cf, err := GenerateCert(filepath.Join(t.TempDir(), "tls"), false, CertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(cf.Cert, cf.Key)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(e.srv.Handler())
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	ts.StartTLS()
	defer ts.Close()

	pemBytes, _ := os.ReadFile(cf.Cert)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	// the test server listens on 127.0.0.1, which is in the certificate
	resp, err := client.Post(ts.URL+"/v1/login", "application/json", strings.NewReader(`{"name":"ada","password":"correct horse battery"}`))
	if err != nil {
		t.Fatalf("sign-in over HTTPS: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var found bool
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			found = true
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
				t.Errorf("cookie attributes: Secure=%v HttpOnly=%v SameSite=%v", c.Secure, c.HttpOnly, c.SameSite)
			}
		}
	}
	if !found {
		t.Error("no session cookie")
	}
	// plain HTTP to the TLS port is not an admin
	plain, err := http.Post(strings.Replace(ts.URL, "https://", "http://", 1)+"/v1/login", "application/json", strings.NewReader(`{}`))
	if err == nil {
		plain.Body.Close()
		if plain.StatusCode == 200 {
			t.Error("plain HTTP worked on the TLS port")
		}
	}
	// a client that does not trust the generated certificate refuses it
	if r, err := (&http.Client{}).Get(ts.URL + "/v1/session"); err == nil {
		r.Body.Close()
		t.Error("an untrusting client reached the admin")
	}
}

type panicWriter struct{ header http.Header }

func (p *panicWriter) Header() http.Header        { return p.header }
func (p *panicWriter) Write([]byte) (int, error)  { panic("write failed") }
func (p *panicWriter) WriteHeader(statusCode int) { panic("write failed") }

// A panic inside the sign-in must not leave its reservation or its check slot behind: later requests would be stuck.
func TestAPanicDuringSignInLeavesNoReservationOrSlot(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 2*maxFailures; i++ {
		req := httptest.NewRequest("POST", "/v1/login", strings.NewReader(`not json`))
		req.RemoteAddr = "192.0.2.50:1"
		func() {
			defer func() { _ = recover() }()
			e.srv.login(&panicWriter{header: http.Header{}}, req)
		}()
	}
	e.srv.mu.Lock()
	left := len(e.srv.fails)
	e.srv.mu.Unlock()
	if left != 0 {
		t.Errorf("%d addresses are still reserved after the panics", left)
	}
	if len(e.srv.verifySlots) != 0 {
		t.Errorf("%d check slots are still taken", len(e.srv.verifySlots))
	}
	if rec := e.doFrom("192.0.2.50:2", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Errorf("the address is stuck after the panics: %d", rec.Code)
	}
}

// A success clears the wrong passwords counted so far, and does not erase the reservation of an attempt of the same
// address that is still being checked.
func TestSuccessClearsFailuresButKeepsOtherReservations(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.doFrom("192.0.2.60:1", `{"name":"ada","password":"nope nope nope"}`)
	}
	e.srv.admit("192.0.2.60") // an attempt of the same address, still being checked
	if rec := e.doFrom("192.0.2.60:1", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Fatalf("sign-in: %d", rec.Code)
	}
	e.srv.mu.Lock()
	f := e.srv.fails["192.0.2.60"]
	e.srv.mu.Unlock()
	if f == nil || f.pending != 1 || f.count != 0 {
		t.Fatalf("after the success: %+v (want pending 1, count 0)", f)
	}
	e.srv.release("192.0.2.60", false, false)
	e.srv.mu.Lock()
	_, still := e.srv.fails["192.0.2.60"]
	e.srv.mu.Unlock()
	if still {
		t.Error("the address is remembered although nothing is left to remember")
	}
}

// When every remembered address is being checked, a new address is refused instead of growing the table.
func TestFullTableOfPendingAttemptsRefusesNewAddresses(t *testing.T) {
	e := newEnv(t)
	e.srv.mu.Lock()
	for i := 0; i < maxFailTable; i++ {
		e.srv.fails[fmt.Sprintf("10.9.%d.%d", i>>8, i&255)] = &failures{pending: 1, first: e.now}
	}
	e.srv.mu.Unlock()
	if e.srv.admit("203.0.113.200") {
		t.Error("a new address was admitted into a table that is full of attempts in progress")
	}
	e.srv.mu.Lock()
	n := len(e.srv.fails)
	e.srv.mu.Unlock()
	if n > maxFailTable {
		t.Errorf("table grew to %d", n)
	}
}

// A panic AFTER the slot and the address are reserved (here: while the session is made, after a right password) must
// give both back. The clock is made to panic on its second reading, which is the one that makes the session.
func TestAPanicAfterTheReservationsGivesBothBack(t *testing.T) {
	e := newEnv(t)
	calls := 0
	e.srv.opts.Now = func() time.Time {
		calls++
		if calls == 2 {
			panic("boom while making the session")
		}
		return e.now
	}
	req := httptest.NewRequest("POST", "/v1/login", strings.NewReader(`{"name":"ada","password":"correct horse battery"}`))
	req.RemoteAddr = "192.0.2.90:1"
	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		e.srv.login(httptest.NewRecorder(), req)
	}()
	if !panicked {
		t.Fatal("the test did not reach the panic: it proves nothing")
	}
	e.srv.mu.Lock()
	pending := 0
	for _, f := range e.srv.fails {
		pending += f.pending
	}
	e.srv.mu.Unlock()
	if pending != 0 {
		t.Errorf("%d reservations stayed after the panic", pending)
	}
	if len(e.srv.verifySlots) != 0 {
		t.Errorf("%d check slots stayed after the panic", len(e.srv.verifySlots))
	}
	calls = 100 // the clock works again
	if rec := e.doFrom("192.0.2.90:2", `{"name":"ada","password":"correct horse battery"}`); rec.Code != 200 {
		t.Errorf("the server is stuck after the panic: %d", rec.Code)
	}
}
