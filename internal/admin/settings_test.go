package admin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/control"
	"github.com/laikait/lotus/internal/sitefile"
)

type settingsAnswer struct {
	Valid    bool                       `json:"valid"`
	Editable bool                       `json:"editable"`
	Groups   []string                   `json:"groups"`
	Restart  []string                   `json:"restart_groups"`
	Sources  map[string]string          `json:"sources"`
	Managed  sitefile.SettingsSpec      `json:"managed"`
	Eff      sitefile.SettingsSpec      `json:"effective"`
	Defaults sitefile.SettingsSpec      `json:"defaults"`
	Token    bool                       `json:"token_set"`
	Extra    map[string]json.RawMessage `json:"-"`
}

func getSettings(t *testing.T, e *env, cookie *http.Cookie) (settingsAnswer, string) {
	t.Helper()
	rec := e.do("GET", "/v1/settings", "", "", cookie)
	if rec.Code != 200 {
		t.Fatalf("GET /v1/settings: %d %s", rec.Code, rec.Body)
	}
	var a settingsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a, rec.Body.String()
}

func serverFileText(e *env) string {
	b, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	return string(b)
}

func TestSettingsAreReadAndChangedGroupByGroup(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	a, raw := getSettings(t, e, cookie)
	if !a.Valid || !a.Editable || len(a.Groups) != 8 {
		t.Fatalf("settings: %s", raw)
	}
	for _, g := range a.Groups {
		if a.Sources[g] != "default" {
			t.Errorf("source of %s = %q", g, a.Sources[g])
		}
	}
	if a.Defaults.Limits == nil || a.Defaults.Limits.MaxConnections != 10000 || a.Eff.Limits == nil || a.Eff.Limits.ReadTimeout != "1m" {
		t.Errorf("defaults / effective: %s", raw)
	}
	if strings.Join(a.Restart, ",") != "limits,tls,admin,metrics" {
		t.Errorf("restart groups = %v (runtime, proxies and compression apply live)", a.Restart)
	}

	// Limits: written, loaded, and the server's answer about what waits for a restart is passed on.
	before := e.backend.reloads
	e.backend.pending = []string{"server-wide limits changed (max_connections, max_header_bytes or a timeout)"}
	rec := e.do("PUT", "/v1/settings/limits", `{"max_connections":5000,"read_timeout":"2M","max_header_bytes":"32kib"}`, csrf, cookie)
	if rec.Code != 200 || e.backend.reloads != before+1 || !strings.Contains(rec.Body.String(), `"restart_required":true`) || !strings.Contains(rec.Body.String(), "server-wide limits") {
		t.Fatalf("limits: %d %s", rec.Code, rec.Body)
	}
	e.backend.pending = nil
	if text := serverFileText(e); !strings.Contains(text, "max_connections 5000") || !strings.Contains(text, "read_timeout 2m") {
		t.Errorf("file:\n%s", text)
	}

	// The single-value groups and the live ones.
	for path, body := range map[string]string{
		"/v1/settings/proxies":     `{"networks":["10.0.0.0/8","192.168.1.5"]}`,
		"/v1/settings/tls":         `{"min_version":"1.3"}`,
		"/v1/settings/runtime":     `{"max_procs":2,"memory_limit":"256mib"}`,
		"/v1/settings/compression": `{"algorithms":["gzip"],"level":"fast"}`,
		"/v1/settings/admin":       `{"address":"127.0.0.1:7080","session_ttl":"2h"}`,
	} {
		if rec := e.do("PUT", path, body, csrf, cookie); rec.Code != 200 {
			t.Errorf("PUT %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	text := serverFileText(e)
	for _, want := range []string{`trusted_proxies [ "10.0.0.0/8", "192.168.1.5/32" ]`, `min_version "1.3"`, "memory_limit 256mib", `level "fast"`, "session_ttl 2h"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	a, _ = getSettings(t, e, cookie)
	for _, g := range []string{"limits", "proxies", "tls", "runtime", "compression", "admin"} {
		if a.Sources[g] != "managed" {
			t.Errorf("source of %s = %q", g, a.Sources[g])
		}
	}
	if a.Managed.Limits == nil || a.Managed.Limits.MaxConnections != 5000 || a.Managed.TLSMinVersion != "1.3" {
		t.Errorf("managed: %+v", a.Managed)
	}

	// Reset: back to the defaults; the admin can't be reset (the page would be gone).
	if rec := e.do("DELETE", "/v1/settings/limits", "", csrf, cookie); rec.Code != 200 || strings.Contains(serverFileText(e), "max_connections") {
		t.Errorf("reset limits: %d %s\n%s", rec.Code, rec.Body, serverFileText(e))
	}
	if rec := e.do("DELETE", "/v1/settings/limits", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("reset twice: %d", rec.Code)
	}
	if rec := e.do("DELETE", "/v1/settings/admin", "", csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "switch the web admin off") {
		t.Errorf("reset admin: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(serverFileText(e), "session_ttl 2h") {
		t.Error("the admin settings went away")
	}
	if rec := e.do("PUT", "/v1/settings/nonsense", `{}`, csrf, cookie); rec.Code != 404 {
		t.Errorf("unknown group: %d", rec.Code)
	}
}

func TestSettingValuesAreRefusedWithTheReason(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	for path, body := range map[string]string{
		"/v1/settings/limits":      `{"read_timeout":"soon"}`,
		"/v1/settings/limits ":     `{"max_connections":-3}`,
		"/v1/settings/proxies":     `{"networks":["nope"]}`,
		"/v1/settings/tls":         `{"min_version":"1.0"}`,
		"/v1/settings/compression": `{"algorithms":["deflate"]}`,
		"/v1/settings/admin":       `{"address":"7080"}`,
		"/v1/settings/metrics":     `{"address":"127.0.0.1:9100","bearer_token":"x\"y"}`,
	} {
		rec := e.do("PUT", strings.TrimSpace(path), body, csrf, cookie)
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `"message"`) {
			t.Errorf("%s %s: %d %s", path, body, rec.Code, rec.Body)
		}
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Errorf("a refused value left a file:\n%s", serverFileText(e))
	}
	// A body with a field that does not exist is refused too.
	if rec := e.do("PUT", "/v1/settings/limits", `{"max_connectionz":1}`, csrf, cookie); rec.Code != 400 && rec.Code != 422 {
		t.Errorf("unknown field: %d", rec.Code)
	}
	// The whole check judges what the fields can't: an admin on the network needs HTTPS.
	if rec := e.do("PUT", "/v1/settings/admin", `{"address":"0.0.0.0:7080"}`, csrf, cookie); rec.Code != 422 || !strings.Contains(rec.Body.String(), "HTTPS") {
		t.Errorf("admin on every address: %d %s", rec.Code, rec.Body)
	}
	// A reload the server refuses undoes the change.
	e.backend.reloadErr = control.NewError(control.CodeConfigInvalid, "boom", nil)
	if rec := e.do("PUT", "/v1/settings/compression", `{"level":"best"}`, csrf, cookie); rec.Code != 422 || !strings.Contains(rec.Body.String(), "undone") {
		t.Errorf("refused reload: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Errorf("the change stayed:\n%s", serverFileText(e))
	}
}

// The bearer token is written and replaced, never sent back; a save that sends none keeps it.
func TestTheMetricsTokenIsNeverSentBack(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)
	if rec := e.do("PUT", "/v1/settings/metrics", `{"address":"127.0.0.1:9100","path":"/m","bearer_token":"s3cret-token-1"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	a, raw := getSettings(t, e, cookie)
	if !a.Token || strings.Contains(raw, "s3cret-token-1") || a.Managed.Metrics == nil || a.Managed.Metrics.BearerToken != "" || a.Managed.Metrics.Path != "/m" {
		t.Errorf("token_set=%v managed=%+v\n%s", a.Token, a.Managed.Metrics, raw)
	}
	// A change that sends no token keeps the written one.
	if rec := e.do("PUT", "/v1/settings/metrics", `{"address":"127.0.0.1:9100","path":"/metrics2"}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	if text := serverFileText(e); !strings.Contains(text, `bearer_token "s3cret-token-1"`) || !strings.Contains(text, `path "/metrics2"`) {
		t.Errorf("file:\n%s", text)
	}
	// A new token replaces it; clear_token removes it.
	if rec := e.do("PUT", "/v1/settings/metrics", `{"address":"127.0.0.1:9100","bearer_token":"another-token-2"}`, csrf, cookie); rec.Code != 200 || !strings.Contains(serverFileText(e), "another-token-2") {
		t.Errorf("replace: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("PUT", "/v1/settings/metrics", `{"address":"127.0.0.1:9100","clear_token":true}`, csrf, cookie); rec.Code != 200 || strings.Contains(serverFileText(e), "bearer_token") {
		t.Errorf("clear: %d %s", rec.Code, serverFileText(e))
	}
	if a, _ = getSettings(t, e, cookie); a.Token {
		t.Error("token_set after clearing")
	}
}

// A group that a configuration file already writes is shown with its values in effect and not changed here.
func TestASettingWrittenInAConfigurationFileIsReadOnly(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "main.conf")
	text := "lotus_config_version 1\n\nserver {\n    listen \"http\" {\n        address \"127.0.0.1:8080\"\n    }\n\n    limits {\n        max_connections 123\n    }\n\n    include \"sites.d/*.conf\"\n}\n"
	if err := os.WriteFile(cfg, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.opts.Sites = &sitefile.Store{Config: cfg}
	e.h = e.srv.Handler()
	cookie, csrf := e.signIn("ada", "correct horse battery")

	a, _ := getSettings(t, e, cookie)
	if a.Sources["limits"] != "config" || a.Eff.Limits == nil || a.Eff.Limits.MaxConnections != 123 {
		t.Errorf("sources=%v effective=%+v", a.Sources, a.Eff.Limits)
	}
	if rec := e.do("PUT", "/v1/settings/limits", `{"max_connections":5}`, csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "configuration file on the server") {
		t.Errorf("change: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/v1/settings/limits", "", csrf, cookie); rec.Code != 404 {
		t.Errorf("reset: %d %s", rec.Code, rec.Body)
	}
	// The other groups can still be written here.
	if rec := e.do("PUT", "/v1/settings/compression", `{"level":"best"}`, csrf, cookie); rec.Code != 200 {
		t.Errorf("another group: %d %s", rec.Code, rec.Body)
	}
}

func TestSettingsAreForAdminsOnly(t *testing.T) {
	e, _, _, _ := siteEnv(t)
	vcookie, vcsrf := e.signIn("vic", "another long secret")
	for _, c := range [][3]string{
		{"GET", "/v1/settings", ""}, {"PUT", "/v1/settings/limits", `{"max_connections":5}`}, {"DELETE", "/v1/settings/limits", ""},
	} {
		if rec := e.do(c[0], c[1], c[2], vcsrf, vcookie); rec.Code != 403 {
			t.Errorf("viewer %s %s: %d", c[0], c[1], rec.Code)
		}
	}
}
