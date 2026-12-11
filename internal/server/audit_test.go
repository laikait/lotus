package server

import (
	"bufio"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/laikait/lotus/internal/audit"
	"github.com/laikait/lotus/internal/config/model"
)

// auditRecords waits for the queued records and reads the audit log.
func auditRecords(t *testing.T, h *harness, path string) []audit.Record {
	t.Helper()
	h.srv.Audit().Flush(2 * time.Second)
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

func eventsOf(rs []audit.Record, event string) []audit.Record {
	var out []audit.Record
	for _, r := range rs {
		if r.Event == event {
			out = append(out, r)
		}
	}
	return out
}

func auditPath(t *testing.T) string { return filepath.Join(t.TempDir(), "security-audit.jsonl") }

// Basic auth: a wrong password and the lock-out it causes are recorded once each, with the address and the site,
// and neither the name tried nor the password is written.
func TestSecurityAuditBasicAuthFailuresAndLockout(t *testing.T) {
	path := auditPath(t)
	ht := htConfig()
	ht.AuthFailures, ht.AuthLockout = 3, model.Duration(time.Minute)
	cfg := routedConfig(t, func(s *model.Site) {
		s.HTAccess = ht
		writeFiles(t, s.Root, map[string]string{
			"private/.htaccess": "AuthType Basic\nAuthName x\nAuthUserFile .htpasswd\nRequire valid-user\n",
			"private/.htpasswd": htpasswdFile,
			"private/a.txt":     "private text",
			"deny/.htaccess":    "Require all denied\n",
			"deny/a.txt":        "x",
		})
	}, nil)
	cfg.AuditLog = path
	h := start(t, cfg)
	base := "http://" + h.addr("http")

	if resp, _ := do(t, "GET", base+"/private/a.txt", nil, ""); resp.StatusCode != 401 {
		t.Fatalf("no credentials: %d", resp.StatusCode)
	}
	for i := 0; i < 3; i++ {
		do(t, "GET", base+"/private/a.txt", basic("alice", "TopSecretGuess"+string(rune('a'+i))), "")
	}
	if resp, _ := do(t, "GET", base+"/private/a.txt", basic("alice", "secret"), ""); resp.StatusCode != 429 {
		t.Errorf("after the lock-out: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", base+"/deny/a.txt", nil, ""); resp.StatusCode != 403 {
		t.Errorf("denied directory: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", base+"/private/.htpasswd", nil, ""); resp.StatusCode != 403 {
		t.Errorf(".htpasswd: %d", resp.StatusCode)
	}
	rs := auditRecords(t, h, path)
	failed, locked, denied := eventsOf(rs, "http.basic_auth_failed"), eventsOf(rs, "http.basic_auth_lockout"), eventsOf(rs, "http.htaccess_denied")
	// The request without credentials is a challenge, not a failure; the third wrong password is the lock-out.
	if len(failed) != 2 || len(locked) != 1 {
		t.Errorf("failed %d, lockout %d: %+v", len(failed), len(locked), rs)
	}
	if len(denied) != 2 {
		t.Errorf("htaccess denials %d: %+v", len(denied), rs)
	}
	for _, r := range append(failed, locked...) {
		if r.SourceIP != "127.0.0.1" || r.Site != "a.test" || r.Outcome != audit.Denied || r.Channel != audit.ChannelHTTP {
			t.Errorf("%+v", r)
		}
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "TopSecret") || strings.Contains(string(raw), "alice") {
		t.Errorf("a tried name or password was written:\n%s", raw)
	}
}

// The address in a record is the one the decision used: the forwarded client behind a trusted proxy, the
// connection's address otherwise (a header an untrusted client sends is not believed).
func TestSecurityAuditUsesTrustedClientIdentity(t *testing.T) {
	path := auditPath(t)
	s := siteConf("a.test", docroot(t, "x"), "http")
	s.Limits.MaxRequestBody = model.DefaultMaxRequestBody
	s.Routes = []model.Route{{
		Kind: model.RoutePrefix, Path: "/", Root: s.Root, Index: s.Index, MaxRequestBody: s.Limits.MaxRequestBody,
		Actions: ret(200, "ok"),
		Matches: []model.Match{{
			ClientIP: &model.ClientIPCond{Networks: []netipPrefix{mustPrefix("198.51.100.0/24"), mustPrefix("127.0.0.0/8")}},
			Actions:  ret(403, "blocked"),
		}},
	}}
	cfg := baseConfig(s)
	cfg.AuditLog = path
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	// Untrusted peer: the header is ignored, the loopback address is refused and recorded.
	if resp, _ := do(t, "GET", base+"/", map[string]string{"X-Forwarded-For": "203.0.113.50"}, ""); resp.StatusCode != 403 {
		t.Fatalf("%d", resp.StatusCode)
	}
	// Trusted proxy: the forwarded client is the one recorded.
	next := baseConfig(s)
	next.AuditLog = path
	next.TrustedProxies = []netip.Prefix{mustPrefix("127.0.0.0/8")}
	next.Listeners = cfg.Listeners
	must(t, h.srv.Reload(next))
	if resp, _ := do(t, "GET", base+"/", map[string]string{"X-Forwarded-For": "198.51.100.9"}, ""); resp.StatusCode != 403 {
		t.Fatalf("%d", resp.StatusCode)
	}
	rs := eventsOf(auditRecords(t, h, path), "http.client_ip_denied")
	if len(rs) != 2 || rs[0].SourceIP != "127.0.0.1" || rs[1].SourceIP != "198.51.100.9" || rs[0].Status != 403 {
		t.Errorf("%+v", rs)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "203.0.113.50") {
		t.Error("an address from an untrusted header was written")
	}
}

// A PROXY protocol listener's refusals are recorded with the connection's own address.
func TestSecurityAuditProxyProtocolRefusals(t *testing.T) {
	path := auditPath(t)
	cfg := listenersConfig(docroot(t, "x"), "http")
	cfg.Listeners[0].ProxyProtocol = true
	cfg.Listeners[0].ProxyFrom = []netip.Prefix{mustPrefix("192.0.2.1/32")} // not the test client
	cfg.AuditLog = path
	h := start(t, cfg)
	c, err := net.Dial("tcp", h.addr("http"))
	must(t, err)
	c.Write(v1Header("203.0.113.1", 1))
	expectClosed(t, c, 2*time.Second)
	c.Close()
	if !eventually(func() bool { return h.srv.proxy.untrusted.Load() == 1 }) {
		t.Fatal("not refused")
	}
	rs := eventsOf(auditRecords(t, h, path), "http.proxy_protocol_denied")
	if len(rs) != 1 || rs[0].SourceIP != "127.0.0.1" || rs[0].Reason != "untrusted_peer" || rs[0].Listener != "http" {
		t.Errorf("%+v", rs)
	}
}

// The audit log follows the configuration: a reload turns it off and on, and reopening after a rename (rotation)
// writes to the new file.
func TestAuditLogReloadAndReopen(t *testing.T) {
	path := auditPath(t)
	cfg := routedConfig(t, func(s *model.Site) {
		s.HTAccess = htConfig()
		writeFiles(t, s.Root, map[string]string{"deny/.htaccess": "Require all denied\n", "deny/a.txt": "x"})
	}, nil)
	cfg.AuditLog = path
	h := start(t, cfg)
	base := "http://" + h.addr("http")
	hit := func() { do(t, "GET", base+"/deny/a.txt", nil, "") }
	hit()
	if n := len(auditRecords(t, h, path)); n != 1 {
		t.Fatalf("%d records", n)
	}

	must(t, os.Rename(path, path+".1"))
	if _, err := h.srv.ReopenLogs(); err != nil {
		t.Fatal(err)
	}
	hit()
	if n := len(auditRecords(t, h, path)); n != 1 {
		t.Errorf("new file after reopen: %d records", n)
	}

	off := *cfg
	off.AuditLog = ""
	must(t, h.srv.Reload(&off))
	if h.srv.Audit().Enabled() {
		t.Error("still on after a reload without audit_log")
	}
	hit()
	if n := len(auditRecords(t, h, path)); n != 1 {
		t.Errorf("written while off: %d records", n)
	}

	must(t, h.srv.Reload(cfg))
	hit()
	if n := len(auditRecords(t, h, path)); n != 2 {
		t.Errorf("after turning it on again: %d records", n)
	}
}

// A file the audit log may not use makes the start (or the reload) fail, and the running one is kept.
func TestAuditLogThatCannotBeOpenedFails(t *testing.T) {
	cfg := listenersConfig(docroot(t, "x"), "http")
	blocker := filepath.Join(t.TempDir(), "a-file")
	must(t, os.WriteFile(blocker, nil, 0o600))
	cfg.AuditLog = filepath.Join(blocker, "audit.jsonl") // its folder can't be made: a file is in the way
	if _, err := New(cfg, Options{Logger: discardLogger()}); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("start: %v", err)
	}
	good := auditPath(t)
	cfg.AuditLog = good
	h := start(t, cfg)
	bad := *cfg
	bad.AuditLog = t.TempDir() // a folder
	if err := h.srv.Reload(&bad); err == nil {
		t.Error("reload with a folder as the audit log succeeded")
	}
	if !h.srv.Audit().Enabled() {
		t.Error("the running audit log was lost")
	}
}

// A site log that is the audit file under another spelling of its path is refused: its lines would go into the audit
// log unlimited and uncounted.
func TestSecurityAuditFileIsNoSiteLog(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "sub"), 0o750))
	cfg := listenersConfig(docroot(t, "x"), "http")
	cfg.AuditLog = filepath.Join(dir, "security-audit.jsonl")
	cfg.Sites[0].Logs.Access = model.LogTarget{Path: dir + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "security-audit.jsonl"}
	if _, err := New(cfg, Options{Logger: discardLogger()}); err == nil || !strings.Contains(err.Error(), "audit_log file") {
		t.Errorf("start with a site log in the audit file: %v", err)
	}
	cfg.Sites[0].Logs.Access = model.LogTarget{Path: filepath.Join(dir, "access.log")}
	start(t, cfg)
}

// The audit file is shared with no other log across reloads either: not with LOTUS's own output, not with a site log
// of the running configuration, and a site log may not take the file of an audit log that was just turned off.
func TestSecurityAuditFileIsNotSharedAcrossReloads(t *testing.T) {
	dir := t.TempDir()
	auditFile, siteLog := filepath.Join(dir, "audit.jsonl"), filepath.Join(dir, "access.log")

	out, err := os.OpenFile(auditFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	must(t, err)
	cfg := listenersConfig(docroot(t, "x"), "http")
	cfg.AuditLog = auditFile
	if _, err := New(cfg, Options{Logger: discardLogger(), Stdout: out}); err == nil || !strings.Contains(err.Error(), "own output") {
		t.Errorf("audit log in LOTUS's own output: %v", err)
	}
	out.Close()

	cfg.Sites[0].Logs.Access = model.LogTarget{Path: siteLog}
	h := start(t, cfg)

	off := *cfg
	off.AuditLog = ""
	off.Sites = append([]model.Site(nil), cfg.Sites...)
	off.Sites[0].Logs.Access = model.LogTarget{Path: auditFile}
	if err := h.srv.Reload(&off); err == nil || !strings.Contains(err.Error(), "audit file still in use") {
		t.Errorf("a site log took the file of the audit log being turned off: %v", err)
	}

	swap := *cfg
	swap.AuditLog = siteLog
	swap.Sites = append([]model.Site(nil), cfg.Sites...)
	swap.Sites[0].Logs.Access = model.LogTarget{Path: filepath.Join(dir, "other.log")}
	if err := h.srv.Reload(&swap); err == nil || !strings.Contains(err.Error(), "still open as a site log") {
		t.Errorf("the audit log took the file of a running site log: %v", err)
	}
	if err := h.srv.Reload(cfg); err != nil {
		t.Errorf("the same configuration again: %v", err)
	}
}
