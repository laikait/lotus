package admin

import (
	"bufio"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/audit"
)

// withAudit gives the env an audit log and returns a function that reads it.
func withAudit(t *testing.T, e *env) func() []audit.Record {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	f, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l := audit.New()
	l.SetFile(f)
	t.Cleanup(func() { l.Close(time.Second) })
	e.srv.opts.Audit = l
	return func() []audit.Record {
		l.Flush(2 * time.Second)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var out []audit.Record
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var r audit.Record
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatalf("not JSON: %q", sc.Text())
			}
			out = append(out, r)
		}
		return out
	}
}

func byEvent(rs []audit.Record) map[string][]audit.Record {
	m := map[string][]audit.Record{}
	for _, r := range rs {
		m[r.Event] = append(m[r.Event], r)
	}
	return m
}

// Sign-ins: failures (without the name or password tried), the lock-out, a success and the sign-out.
func TestSecurityAuditSignIns(t *testing.T) {
	e := newEnv(t)
	read := withAudit(t, e)
	for i := 0; i < maxFailures; i++ {
		e.do("POST", "/v1/login", `{"name":"ada","password":"Hunter2-Guess"}`, "")
	}
	e.do("POST", "/v1/login", `{"name":"ada","password":"correct horse battery"}`, "") // locked out: not recorded
	e.now = e.now.Add(failureWindow + time.Second)
	cookie, csrf := e.signIn("ada", "correct horse battery")
	e.do("POST", "/v1/logout", "", csrf, cookie)

	m := byEvent(read())
	if n := len(m["admin.login_failed"]); n < 1 || n > maxFailures {
		t.Errorf("%d failures recorded", n)
	}
	if len(m["admin.login_lockout"]) != 1 {
		t.Errorf("lock-out: %+v", m["admin.login_lockout"])
	}
	if s := m["admin.login_succeeded"]; len(s) != 1 || s[0].Actor != "ada" || s[0].SourceIP != "192.0.2.10" {
		t.Errorf("success: %+v", s)
	}
	if s := m["admin.logout"]; len(s) != 1 || s[0].Actor != "ada" || s[0].Outcome != audit.Success {
		t.Errorf("logout: %+v", s)
	}
	for _, r := range m["admin.login_failed"] {
		if r.Actor != "" || r.SourceIP != "192.0.2.10" {
			t.Errorf("failure: %+v", r)
		}
	}
	all, _ := json.Marshal(m)
	if strings.Contains(string(all), "Hunter2") || strings.Contains(string(all), "correct horse") {
		t.Error("a password was recorded")
	}
}

// Changes are recorded with the account, the outcome and the name changed; refusals for lack of a right too.
func TestSecurityAuditChangesAndRefusals(t *testing.T) {
	e := newEnv(t)
	read := withAudit(t, e)
	cookie, csrf := e.signIn("ada", "correct horse battery")
	if rec := e.do("POST", "/v1/reload", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("reload: %d", rec.Code)
	}
	e.do("POST", "/v1/reload", "", "wrong-token", cookie)
	e.do("POST", "/v1/reload", "", "") // no session
	e.do("GET", "/v1/status", "", "")  // a read without a session: not recorded
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	e.do("POST", "/v1/reload", "", vcsrf, vcookie)
	if rec := e.do("DELETE", "/v1/users/vic", "", csrf, cookie); rec.Code >= 300 {
		t.Fatalf("delete vic: %d %s", rec.Code, rec.Body)
	}
	e.do("DELETE", "/v1/users/nobody%0Ahere", "", csrf, cookie) // refused: no target recorded

	m := byEvent(read())
	if r := m["config.reload"]; len(r) != 1 || r[0].Actor != "ada" || r[0].Outcome != audit.Success || r[0].Channel != audit.ChannelAdmin {
		t.Errorf("reload: %+v", r)
	}
	reasons := map[string]string{}
	for _, r := range m["admin.access_denied"] {
		reasons[r.Reason] = r.Actor
	}
	if len(reasons) != 3 || reasons["csrf"] != "ada" || reasons["role"] != "vic" || reasons["no_session"] != "" {
		t.Errorf("refusals: %+v", m["admin.access_denied"])
	}
	del := m["account.delete"]
	if len(del) != 2 || del[0].Target != "vic" || del[0].Outcome != audit.Success || del[1].Target != "" || del[1].Outcome == audit.Success {
		t.Errorf("account.delete: %+v", del)
	}
}

// The allow list's refusals are recorded.
func TestSecurityAuditAllowListRefusal(t *testing.T) {
	e := newEnv(t, netip.MustParsePrefix("10.0.0.0/8"))
	read := withAudit(t, e)
	e.do("GET", "/", "", "")
	if r := byEvent(read())["admin.access_denied"]; len(r) != 1 || r[0].Reason != "allow_list" || r[0].SourceIP != "192.0.2.10" {
		t.Errorf("%+v", r)
	}
}

// Every admin route that can change something is recorded: a route added later without an event fails here.
func TestEveryChangeRouteIsAudited(t *testing.T) {
	src, err := os.ReadFile("handler.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`"((?:POST|PUT|DELETE|PATCH) /v1/[^"]*)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 30 {
		t.Fatalf("only %d routes found; did the registration change?", len(routes))
	}
	seen := map[string]bool{}
	for _, m := range routes {
		p := m[1]
		seen[p] = true
		if changeEvents[p] == "" && !notAudited[p] {
			t.Errorf("%s changes something but has no audit event (changeEvents) and is not in notAudited", p)
		}
	}
	for p := range changeEvents {
		if !seen[p] {
			t.Errorf("changeEvents names %s, which is not a route", p)
		}
	}
}
