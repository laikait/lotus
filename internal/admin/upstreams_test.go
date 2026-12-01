package admin

import (
	"os"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/sitefile"
)

func TestUpstreamGroupsAddEditUseAndDelete(t *testing.T) {
	e, _, cookie, csrf := siteEnv(t)

	rec := e.do("GET", "/v1/upstreams", "", "", cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"balances":["round_robin"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	// Bad values are refused with the reason, and nothing is written.
	for name, body := range map[string]string{
		"no backend":       `{"backends":[]}`,
		"a path":           `{"backends":[{"address":"http://127.0.0.1:9001/app"}]}`,
		"a bad balance":    `{"balance":"fastest","backends":[{"address":"http://127.0.0.1:9001"}]}`,
		"a bad time":       `{"connect_timeout":"soon","backends":[{"address":"http://127.0.0.1:9001"}]}`,
		"the same backend": `{"backends":[{"address":"http://127.0.0.1:9001"},{"address":"http://127.0.0.1:9001"}]}`,
		"a bad weight":     `{"backends":[{"address":"http://127.0.0.1:9001","weight":5000}]}`,
		"a bad probe path": `{"backends":[{"address":"http://127.0.0.1:9001"}],"health_check":{"path":"healthz"}}`,
	} {
		if rec := e.do("PUT", "/v1/upstreams/api", body, csrf, cookie); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := e.do("PUT", "/v1/upstreams/site-x", `{"backends":[{"address":"http://127.0.0.1:9001"}]}`, csrf, cookie); rec.Code != 422 {
		t.Errorf("a name proxy sites use: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(e.srv.opts.Sites.File(sitefile.ServerFile)); err == nil {
		t.Error("the server file was written by refused requests")
	}

	// Add a group with weights and a health check.
	body := `{"balance":"least_conn","retries":2,"fail_timeout":"20s",
	  "backends":[{"address":"http://127.0.0.1:9001","weight":3},{"address":"http://127.0.0.1:9002","max_conns":50}],
	  "health_check":{"path":"/healthz","interval":"5s"}}`
	before := e.backend.reloads
	if rec := e.do("PUT", "/v1/upstreams/api", body, csrf, cookie); rec.Code != 200 || e.backend.reloads != before+1 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	text, _ := os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile))
	for _, want := range []string{
		"upstream \"api\" {\n", "    backend \"http://127.0.0.1:9001\" {\n        weight 3\n    }\n", "    backend \"http://127.0.0.1:9002\" {\n        max_conns 50\n    }\n",
		"    balance least_conn\n", "    retries 2\n", "    fail_timeout 20s\n", "    health_check {\n        path \"/healthz\"\n        interval 5s\n    }\n",
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("file lacks %q:\n%s", want, text)
		}
	}
	rec = e.do("GET", "/v1/upstreams", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"name":"api","source":"managed"`) || !strings.Contains(rec.Body.String(), `"balance":"least_conn"`) {
		t.Errorf("list: %s", rec.Body)
	}

	// A proxy site chooses the group: it makes no upstream of its own, and the group is then in use.
	site := `{"name":"app.example.com","template":"proxy","proxy_group":"api","tls":"off"}`
	if rec := e.do("POST", "/v1/site-files", site, csrf, cookie); rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("site: %d %s", rec.Code, rec.Body)
	}
	siteText, _ := os.ReadFile(e.srv.opts.Sites.File("app.example.com"))
	if strings.Contains(string(siteText), "upstream ") || !strings.Contains(string(siteText), "proxy \"api\"") {
		t.Errorf("site file:\n%s", siteText)
	}
	rec = e.do("GET", "/v1/site-files", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"upstream_info":{"api":{"balance":"least_conn","servers":["http://127.0.0.1:9001","http://127.0.0.1:9002"]}}`) {
		t.Errorf("the site form is not told what the group holds: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"upstreams":["api"]`) {
		t.Errorf("the site form is not offered the group: %s", rec.Body)
	}
	rec = e.do("GET", "/v1/upstreams", "", "", cookie)
	if !strings.Contains(rec.Body.String(), `"used_by":["app.example.com"]`) {
		t.Errorf("used_by: %s", rec.Body)
	}
	if rec := e.do("DELETE", "/v1/upstreams/api", "", csrf, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "app.example.com") {
		t.Errorf("deleting a group in use: %d %s", rec.Code, rec.Body)
	}

	// Change a backend, then free the group and delete it.
	if rec := e.do("PUT", "/v1/upstreams/api", `{"backends":[{"address":"http://127.0.0.1:9003"}]}`, csrf, cookie); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	if text, _ = os.ReadFile(e.srv.opts.Sites.File(sitefile.ServerFile)); !strings.Contains(string(text), "9003") || strings.Contains(string(text), "least_conn") {
		t.Errorf("after the edit:\n%s", text)
	}
	if rec := e.do("DELETE", "/v1/site-files/app.example.com", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete site: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/v1/upstreams/api", "", csrf, cookie); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("DELETE", "/v1/upstreams/api", "", csrf, cookie); rec.Code != 409 {
		t.Errorf("deleting what is not there: %d %s", rec.Code, rec.Body)
	}
}

func TestLiveStateIsFoundForTheAddressAsWritten(t *testing.T) {
	list := []BackendLive{{Address: "127.0.0.1:9001", Healthy: true}, {Address: "/run/app.sock"}, {Address: "b.internal:443"}}
	for addr, want := range map[string]string{
		"http://127.0.0.1:9001": "127.0.0.1:9001", "unix:/run/app.sock": "/run/app.sock", "https://b.internal:443": "b.internal:443",
	} {
		got, ok := liveFor(list, 99, addr) // a place that is not there: found by address
		if !ok || got.Address != want {
			t.Errorf("%s: %+v %v", addr, got, ok)
		}
	}
	if _, ok := liveFor(list, 0, "http://10.0.0.9:9001"); ok {
		t.Error("a different host matched")
	}
}
